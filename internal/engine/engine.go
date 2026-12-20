// Package engine — исполнительная роль процесса сеанса (QR07): слушает
// локальный порт и перенаправляет запросы к адресу узла с маркером цепочки
// клиент → исполнитель → тестовая точка. Готовность подтверждается кадром
// Ready в stdout (LF-JSON, как у worker-протокола); процесс завершается
// по отмене контекста и освобождает созданные им ресурсы.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const (
	// ProtocolVersion — версия кадра готовности исполнителя.
	ProtocolVersion = 1
	// TypeReady — тип кадра готовности.
	TypeReady = "ready"
	// MarkerHeader — заголовок маркера цепочки: тестовая точка отличает
	// запрос через исполнителя от прямого.
	MarkerHeader = "X-Bypass-Engine"
)

// Options — параметры запуска роли исполнителя.
type Options struct {
	StatsKey string
	// ListenAddr адрес прослушивания исполнителя (порт 0 — свободный).
	ListenAddr string
	// UpstreamAddr адрес узла (тестовая точка контрольного сценария).
	UpstreamAddr string
	// Generation поколение сеанса (маркер цепочки и кадр Ready).
	Generation int64
	// Token токен сеанса (часть маркера цепочки).
	Token string
	// Version версия бинарника (сверяется родителем).
	Version string
	// OwnedFile путь маркера владельца (QR08): {generation, pid, listen};
	// пишется после прослушивания до кадра Ready, демон сверяет его при
	// согласовании после аварии. Пустой путь — маркер не пишется.
	OwnedFile string
}

// OwnedMarker — маркер владельца исполнителя (QR08): позволяет демону
// после аварии проверить, что процесс на порту — его собственный, и только
// тогда вернуть ресурс. Чужой процесс (другой generation/pid) не затрагивается.
// R06: StartedAt — время создания процесса-владельца (unix-нс): независимая
// идентичность для сверки при повторном использовании PID; маркеры без
// идентичности (StartedAt=0) не доказывают владение — сигнал не посылается.
type OwnedMarker struct {
	Generation int64  `json:"generation"`
	PID        int    `json:"pid"`
	Listen     string `json:"listen"`
	StartedAt  int64  `json:"started_at,omitempty"`
}

// Ready — кадр готовности исполнителя.
type Ready struct {
	Type    string `json:"type"`
	V       int    `json:"v"`
	Gen     int64  `json:"gen"`
	Listen  string `json:"listen"`
	Version string `json:"version"`
}

// Run выполняет роль исполнителя до отмены контекста: слушает ListenAddr,
// подтверждает Ready кадром в stdout и перенаправляет HTTP-запросы к
// UpstreamAddr с маркером цепочки. Возвращает выбранный адрес прослушивания.
func Run(ctx context.Context, opts Options, stdout io.Writer) (string, error) {
	ln, err := net.Listen("tcp", opts.ListenAddr)
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	// QR08: маркер владельца — до кадра Ready, атомарно (временный файл +
	// rename). Демон сверяет его при согласовании после аварии.
	// R06: маркер содержит идентичность процесса (время создания).
	if opts.OwnedFile != "" {
		marker, merr := json.Marshal(OwnedMarker{Generation: opts.Generation, PID: os.Getpid(), Listen: addr, StartedAt: ProcessCreationNanos(os.Getpid())})
		if merr != nil {
			ln.Close()
			return "", merr
		}
		if merr := writeAtomic(opts.OwnedFile, marker); merr != nil {
			ln.Close()
			return "", merr
		}
	}
	frame, err := json.Marshal(Ready{
		Type: TypeReady, V: ProtocolVersion, Gen: opts.Generation,
		Listen: addr, Version: opts.Version,
	})
	if err != nil {
		ln.Close()
		return "", err
	}
	if _, err := stdout.Write(append(frame, '\n')); err != nil {
		ln.Close()
		return "", err
	}
	// Do not inherit system proxy settings for the selected upstream.
	transport := &http.Transport{ResponseHeaderTimeout: 10 * time.Second}
	defer transport.CloseIdleConnections()
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Director: func(r *http.Request) {
			r.URL.Scheme = "http"
			r.URL.Host = opts.UpstreamAddr
			r.Host = opts.UpstreamAddr
			r.Header.Set(MarkerHeader, fmt.Sprintf("%d:%s", opts.Generation, opts.Token))
		},
	}
	var handler http.Handler = proxy
	if opts.StatsKey != "" {
		meter := &meteredTransport{base: transport}
		proxy.Transport = meter
		handler = meter.handler(proxy, opts.StatsKey, opts.Generation)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && ctx.Err() == nil {
			// Ошибка прослушивания после Ready — родитель увидит обрыв.
			os.Exit(1)
		}
	}()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		srv.Close()
	}
	return addr, nil
}

// RunSignal — обёртка Run с отменой по SIGINT/SIGTERM (роль процесса).
func RunSignal(opts Options, stdout io.Writer) (string, error) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return Run(ctx, opts, stdout)
}

// writeAtomic атомарно пишет данные: временный файл + rename (QR08 маркер
// владельца не должен оставаться частичным при аварии).
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

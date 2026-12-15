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
	proxy := &httputil.ReverseProxy{
		Director: func(r *http.Request) {
			r.URL.Scheme = "http"
			r.URL.Host = opts.UpstreamAddr
			r.Header.Set(MarkerHeader, fmt.Sprintf("%d:%s", opts.Generation, opts.Token))
		},
	}
	srv := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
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

// Package helper — изолированный повышенный процесс (W2): выполняет фиксированные
// elevated-операции (TUN-адаптер, служба) по запросу непривилегированного демона.
//
// Хэлпер — доверенный бинарник комплекта с фиксированной ролью (запускается
// повышенным через UAC "runas"); путь и аргументы не принимаются от GUI-клиента.
// Протокол — LF-JSON кадры (как worker): запрос операции → результат. Операции
// фиксированы (tun_create/tun_remove/service_start/service_stop); произвольные
// команды не выполняются. Сам процесс хэлпера уже повышен (UAC), поэтому
// операции выполняются напрямую через бэкенд.
package helper

import (
	"bufio"
	"encoding/json"
	"io"
)

// ProtocolVersion — версия внутреннего протокола хэлпера.
const ProtocolVersion = 1

// Фиксированные операции хэлпера (без произвольных команд).
const (
	OpTUNCreate    = "tun_create"
	OpTUNRemove    = "tun_remove"
	OpServiceStart = "service_start"
	OpServiceStop  = "service_stop"
)

// Backend — elevated-операции хэлпера (TUN/служба). Продакшн — Windows-бэкенд;
// тесты — фейк. Процесс хэлпера уже повышен, операции выполняются напрямую.
type Backend interface {
	TUNCreate(name string) error
	TUNRemove(name string) error
	ServiceControl(name, cmd string) error
}

// Request — запрос операции (кадр stdin хэлпера).
type Request struct {
	Routes []string `json:"routes,omitempty"`
	Target string   `json:"target,omitempty"`
	Port   int      `json:"port,omitempty"`
	Type   string   `json:"type"`
	Name   string   `json:"name,omitempty"`
	V      int      `json:"v,omitempty"`
}

// Result — результат операции (кадр stdout хэлпера).
type Result struct {
	OK      bool   `json:"ok"`
	Type    string `json:"type,omitempty"`
	Error   string `json:"error,omitempty"`
	V       int    `json:"v,omitempty"`
	Message string `json:"message,omitempty"`
}

// Execute — диспетч фиксированных операций. Неизвестный тип — отказ
// (произвольные команды не выполняются).
func Execute(b Backend, req Request) Result {
	res := Result{Type: req.Type, V: ProtocolVersion}
	switch req.Type {
	case OpTUNCreate:
		res.OK = true
		var err error
		if req.Target != "" || req.Port != 0 || len(req.Routes) > 0 {
			bridge, ok := b.(interface {
				StartBridge(string, string, int, []string) error
			})
			if !ok {
				res.OK = false
				res.Error = "TUN bridge unavailable"
				return res
			}
			err = bridge.StartBridge(req.Name, req.Target, req.Port, req.Routes)
		} else {
			err = b.TUNCreate(req.Name)
		}
		if err != nil {
			res.OK, res.Error = false, err.Error()
		}
	case OpTUNRemove:
		res.OK = true
		if err := b.TUNRemove(req.Name); err != nil {
			res.OK, res.Error = false, err.Error()
		}
	case OpServiceStart:
		res.OK = true
		if err := b.ServiceControl(req.Name, "start"); err != nil {
			res.OK, res.Error = false, err.Error()
		}
	case OpServiceStop:
		res.OK = true
		if err := b.ServiceControl(req.Name, "stop"); err != nil {
			res.OK, res.Error = false, err.Error()
		}
	default:
		res.Error = "неизвестная операция: " + req.Type
	}
	return res
}

// Serve читает кадры-запросы из reader и пишет результаты в writer до EOF/ошибки.
// Возвращает число обработанных кадров.
func Serve(b Backend, r io.Reader, w io.Writer) (int, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	enc := json.NewEncoder(w)
	n := 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		n++ // каждый непустой кадр обработан (валидный или отказ)
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			res := Result{OK: false, Error: "битый кадр запроса", V: ProtocolVersion}
			if eerr := enc.Encode(res); eerr != nil {
				return n, eerr
			}
			continue
		}
		res := Execute(b, req)
		if err := enc.Encode(res); err != nil {
			return n, err
		}
	}
	return n, sc.Err()
}

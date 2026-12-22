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
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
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

// Request — запрос операции (кадр stdin хэлпера). Full/Exclude — полный
// туннель (P1.4.2): TUN ловит весь трафик кроме Exclude, финальный
// outbound — локальный SOCKS-прокси на Port.
type Request struct {
	Routes  []string `json:"routes,omitempty"`
	Target  string   `json:"target,omitempty"`
	Port    int      `json:"port,omitempty"`
	Type    string   `json:"type"`
	Name    string   `json:"name,omitempty"`
	V       int      `json:"v,omitempty"`
	Split   bool     `json:"split,omitempty"`
	Full    bool     `json:"full,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

// Result — результат операции (кадр stdout хэлпера).
type Result struct {
	OK      bool   `json:"ok"`
	Type    string `json:"type,omitempty"`
	Error   string `json:"error,omitempty"`
	V       int    `json:"v,omitempty"`
	Message string `json:"message,omitempty"`
}

// ValidTUNName — имя TUN-адаптера продукта (маркер bypass-tun, ≤40 символов).
func ValidTUNName(name string) bool {
	if name == "" || len(name) > 40 || !strings.HasPrefix(name, "bypass-tun") {
		return false
	}
	return strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}

// ServiceBypassManager — единственная служба Windows, которой управляет
// elevated-хелпер (продуктовая служба демона). Прочие службы ОС (mpssvc,
// Dnscache и т.п.) через system.elevated недоступны.
const ServiceBypassManager = "bypass-manager"

// AllowedService — фиксированный белый список имён служб продукта.
func AllowedService(name string) bool {
	return name == ServiceBypassManager
}

// validateRequest — схема запроса хэлпера: только фиксированные поля и
// сочетания. Лишние поля для операции — отказ до любого вызова бэкенда.
func validateRequest(req Request) error {
	switch req.Type {
	case OpTUNCreate:
		if !ValidTUNName(req.Name) {
			return errors.New("invalid TUN adapter name")
		}
		if req.Split {
			if req.Full || req.Target != "" || len(req.Routes) != 0 || len(req.Exclude) != 0 {
				return errors.New("split accepts only name and port")
			}
			if req.Port < 1 || req.Port > 65535 {
				return errors.New("invalid split bridge port")
			}
			return nil
		}
		if req.Full {
			if req.Target != "" || len(req.Routes) != 0 {
				return errors.New("full accepts only name, port and exclude")
			}
			if req.Port < 1 || req.Port > 65535 {
				return errors.New("invalid full bridge port")
			}
			return nil
		}
		if len(req.Exclude) != 0 {
			return errors.New("exclude requires full tunnel")
		}
		if req.Target != "" || req.Port != 0 || len(req.Routes) != 0 {
			if req.Target == "" || req.Port < 1024 || req.Port > 65535 {
				return errors.New("invalid bridge target or port")
			}
			if len(req.Routes) > 63 {
				return errors.New("too many routes")
			}
		}
		return nil
	case OpTUNRemove:
		if !ValidTUNName(req.Name) {
			return errors.New("invalid TUN adapter name")
		}
		if req.Port != 0 || req.Split || req.Full || req.Target != "" || len(req.Routes) != 0 || len(req.Exclude) != 0 {
			return errors.New("tun_remove accepts only name")
		}
		return nil
	case OpServiceStart, OpServiceStop:
		if !AllowedService(req.Name) {
			return errors.New("service is not in the product allowlist")
		}
		if req.Port != 0 || req.Split || req.Full || req.Target != "" || len(req.Routes) != 0 || len(req.Exclude) != 0 {
			return errors.New("service operation accepts only name")
		}
		return nil
	default:
		return errors.New("неизвестная операция: " + req.Type)
	}
}

// Execute — диспетч фиксированных операций. Неизвестный тип — отказ
// (произвольные команды не выполняются).
func Execute(b Backend, req Request) Result {
	res := Result{Type: req.Type, V: ProtocolVersion}
	if err := validateRequest(req); err != nil {
		res.Error = err.Error()
		return res
	}
	switch req.Type {
	case OpTUNCreate:
		res.OK = true
		var err error
		if req.Split {
			split, ok := b.(interface{ StartSplitBridge(string, int) error })
			if !ok {
				res.OK, res.Error = false, "invalid or unsupported split bridge"
				return res
			}
			err = split.StartSplitBridge(req.Name, req.Port)
		} else if req.Full {
			full, ok := b.(interface {
				StartFullBridge(string, int, []string) error
			})
			if !ok {
				res.OK = false
				res.Error = "TUN bridge unavailable"
				return res
			}
			err = full.StartFullBridge(req.Name, req.Port, req.Exclude)
		} else if req.Target != "" || req.Port != 0 || len(req.Routes) > 0 {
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

// decodeRequest разбирает кадр строго: неизвестные поля и хвост — отказ.
func decodeRequest(line []byte, req *Request) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("лишние данные в кадре")
	}
	return nil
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
		if err := decodeRequest(line, &req); err != nil {
			res := Result{OK: false, Error: "битый кадр запроса: " + err.Error(), V: ProtocolVersion}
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

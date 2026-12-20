package component

import (
	"errors"
	"net/netip"
	"strings"
)

// FullTunnel — параметры моста полного туннеля (P1.4.1): TUN-интерфейс
// ловит весь трафик (auto_route), кроме списка Exclude; финальный
// outbound — локальный SOCKS-прокси (ProxyPort).
type FullTunnel struct {
	Name      string
	ProxyPort int
	Exclude   []string
}

// FullBridgeConfig — конфигурация моста полного туннеля: копия структуры
// BridgeConfig, но route_exclude_address вместо route_address (туннель
// полный, кроме списка). Валидация: имя как в BridgeConfig, ProxyPort
// 1..65535, Exclude — валидные CIDR/IP (маскированные префиксы или адрес).
func FullBridgeConfig(f FullTunnel) (map[string]any, error) {
	if !strings.HasPrefix(f.Name, "bypass-tun-") || len(f.Name) > 40 || strings.Trim(f.Name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return nil, errors.New("invalid TUN parameters")
	}
	if f.ProxyPort < 1 || f.ProxyPort > 65535 {
		return nil, errors.New("invalid proxy port")
	}
	exclude, err := normaliseExclude(f.Exclude)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"inbounds": []any{map[string]any{
			"type": "tun", "interface_name": f.Name, "address": []string{TunnelIP + "/30"},
			"mtu": 1400, "stack": "gvisor", "auto_route": true,
			"route_exclude_address": exclude,
		}},
		"outbounds": []any{map[string]any{"type": "socks", "tag": "local", "server": "127.0.0.1", "server_port": f.ProxyPort, "version": "5"}},
		"route":     map[string]any{"final": "local"},
	}, nil
}

// normaliseExclude — валидные CIDR/IP → список нормализованных префиксов
// (голый адрес → /32 или /128), дедуп с сохранением порядка.
func normaliseExclude(list []string) ([]string, error) {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, raw := range list {
		prefix, err := normalisePrefix(raw)
		if err != nil {
			return nil, err
		}
		if seen[prefix] {
			continue
		}
		seen[prefix] = true
		out = append(out, prefix)
	}
	return out, nil
}

func normalisePrefix(raw string) (string, error) {
	if prefix, err := netip.ParsePrefix(raw); err == nil {
		if prefix != prefix.Masked() {
			return "", errors.New("non-masked CIDR in exclude")
		}
		return prefix.String(), nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", errors.New("invalid exclude address")
	}
	bits := 32
	if addr.Is6() {
		bits = 128
	}
	return netip.PrefixFrom(addr, bits).String(), nil
}

package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Remembered — выученное решение для сети (стратегия zapret и узел).
type Remembered struct {
	Strategy string
	Server   string
	AtMS     int64
}

// NetworkKey — ключ сети: MAC шлюза → шлюз → SSID (первое непустое);
// префикс "net-" и хэш для стабильной длины. Пустые компоненты
// пропускаются; все пустые — пустой ключ.
func NetworkKey(ssid, gateway, mac string) string {
	ssid = strings.TrimSpace(ssid)
	gateway = strings.TrimSpace(gateway)
	mac = strings.TrimSpace(mac)
	source := mac
	if source == "" {
		source = gateway
	}
	if source == "" {
		source = ssid
	}
	if source == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(source))
	return "net-" + hex.EncodeToString(sum[:8])
}

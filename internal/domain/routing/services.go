package routing

import (
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// ServiceDomains — домены сервиса в простой форме (без префиксов правил
// «domain:»/«geosite:»): youtube/discord — из списков config, telegram —
// список telegram из config.serviceDomains (экспортного аналога нет).
func ServiceDomains(service string) []string {
	switch service {
	case "youtube":
		return plainDomains(config.YoutubeStreamDomains)
	case "discord":
		return plainDomains(config.DiscordStreamDomains)
	case "telegram":
		return []string{"telegram.org", "telegram.me", "telegram.dog", "t.me",
			"tdesktop.com", "telesco.pe", "api.telegram.org", "web.telegram.org"}
	}
	return nil
}

// plainDomains — отобрать «domain:X» из списка правил, оставив X.
func plainDomains(rules []string) []string {
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		if name, ok := strings.CutPrefix(rule, "domain:"); ok {
			out = append(out, name)
		}
	}
	return out
}

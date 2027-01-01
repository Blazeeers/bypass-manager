package main

import (
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Never execute a subscription's Xray configuration. Reconstruct only fields
// supported by the ordinary VLESS parser; skip multi-hop profiles.
type vlessAccount struct{ ID, Flow, Encryption string }
type vlessEndpoint struct {
	Address string
	Port    int
	Users   []vlessAccount
}

type xrayProfile struct {
	Outbounds []struct {
		Protocol      string
		ProxySettings json.RawMessage
		Settings      struct {
			Vnext                []vlessEndpoint
			Address              string
			Port                 int
			ID, Flow, Encryption string
		}
		StreamSettings struct {
			Network, Security string
			Sockopt           struct{ DialerProxy string }
			RealitySettings   struct{ ServerName, Fingerprint, PublicKey, Password, ShortID string }
			TLSSettings       struct {
				ServerName, Fingerprint string
				Alpn                    []string
				AllowInsecure           bool
			}
			GRPCSettings struct {
				ServiceName string
				MultiMode   bool
			}
			WSSettings struct {
				Path, Host string
				Headers    map[string]string
			}
		}
	}
}

func (p xrayProfile) link() string {
	idx := -1
	for i, o := range p.Outbounds {
		switch o.Protocol {
		case "freedom", "blackhole", "dns":
			continue
		case "vless":
			if idx >= 0 {
				return ""
			}
			idx = i
		default:
			return ""
		}
	}
	if idx < 0 {
		return ""
	}
	o := p.Outbounds[idx]
	st := o.StreamSettings
	if o.Settings.Address != "" {
		s := o.Settings
		if s.Vnext != nil {
			return ""
		}
		o.Settings.Vnext = []vlessEndpoint{{Address: s.Address, Port: s.Port, Users: []vlessAccount{{ID: s.ID, Flow: s.Flow, Encryption: s.Encryption}}}}
	}
	if len(o.ProxySettings) != 0 || st.Sockopt.DialerProxy != "" || len(o.Settings.Vnext) != 1 {
		return ""
	}
	v := o.Settings.Vnext[0]
	if len(v.Users) != 1 || v.Port < 1 || v.Port > 65535 || v.Address == "" || strings.ContainsAny(v.Address, " /?#@[]%\\\r\n\t") {
		return ""
	}
	if strings.Contains(v.Address, ":") && net.ParseIP(v.Address) == nil {
		return ""
	}
	u := v.Users[0]
	if u.ID == "" || (u.Encryption != "" && u.Encryption != "none") {
		return ""
	}
	q := url.Values{"type": {st.Network}, "security": {st.Security}, "flow": {u.Flow}}
	switch st.Network {
	case "", "tcp", "raw":
		q.Set("type", "tcp")
	case "ws":
		ws := st.WSSettings
		host := ws.Host
		if host == "" {
			host = ws.Headers["Host"]
		}
		q.Set("host", host)
		q.Set("path", ws.Path)
	case "grpc":
		q.Set("serviceName", st.GRPCSettings.ServiceName)
		if st.GRPCSettings.MultiMode {
			q.Set("mode", "multi")
		}
	default:
		return ""
	}
	switch st.Security {
	case "tls":
		t := st.TLSSettings
		if t.AllowInsecure {
			return ""
		}
		q.Set("sni", t.ServerName)
		q.Set("fp", t.Fingerprint)
		q.Set("alpn", strings.Join(t.Alpn, ","))
	case "reality":
		t := st.RealitySettings
		if t.PublicKey == "" {
			t.PublicKey = t.Password
		}
		if t.PublicKey == "" || t.ServerName == "" {
			return ""
		}
		q.Set("sni", t.ServerName)
		q.Set("fp", t.Fingerprint)
		q.Set("pbk", t.PublicKey)
		q.Set("sid", t.ShortID)
	default:
		return ""
	}
	return (&url.URL{Scheme: "vless", User: url.User(u.ID), Host: net.JoinHostPort(v.Address, strconv.Itoa(v.Port)), RawQuery: q.Encode()}).String()
}
func profileLinks(raw []byte) string {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil {
		rows = []json.RawMessage{raw}
	}
	result := []string{}
	seen := map[string]bool{}
	for _, row := range rows {
		var p xrayProfile
		if json.Unmarshal(row, &p) != nil {
			continue
		}
		link := p.link()
		if link == "" {
			continue
		}
		u, err := url.Parse(link)
		if err != nil {
			continue
		}
		key := strings.ToLower(u.Host)
		if !seen[key] {
			seen[key] = true
			result = append(result, link)
		}
	}
	return strings.Join(result, "\n")
}

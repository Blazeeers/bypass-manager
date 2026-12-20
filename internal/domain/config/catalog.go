package config

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed catalog.json
var catalogJSON []byte

var catalog = func() map[string][]string {
	var entries map[string][]string
	if err := json.Unmarshal(catalogJSON, &entries); err != nil {
		panic(err)
	}
	return entries
}()

// CatalogDomains returns a copy without Xray-specific match prefixes.
func CatalogDomains(id string) []string {
	var out []string
	for _, domain := range catalog[id] {
		if strings.HasPrefix(domain, "geosite:") {
			continue
		}
		out = append(out, strings.TrimPrefix(domain, "domain:"))
	}
	return out
}

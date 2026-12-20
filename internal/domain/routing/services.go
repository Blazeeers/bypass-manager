package routing

import "github.com/Blazeeers/bypass-manager/internal/domain/config"

func ServiceDomains(service string) []string { return config.CatalogDomains(service) }

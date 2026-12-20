package main

import (
	"encoding/binary"
	"errors"
	"net/netip"
)

// A filter always excludes loopback. Multiple block filters implement OR:
// for non-local IPv4 the executable, destination, port and protocol must
// ALL match the connector. The IPv6 filter has no external exception.
type field uint8

const (
	appEquals field = iota
	appDiffers
	addressDiffers
	portDiffers
	protocolDiffers
	allExternal
)

type rule struct {
	family   int
	field    field
	expected uint32
}
type policy struct {
	scope, confirmation string
	rules               []rule
}

func appPolicy() policy {
	return policy{"application-local-proxy", "local-proxy-only", []rule{{0, appEquals, 0}, {1, appEquals, 0}}}
}
func systemPolicy(endpoint string) (policy, error) {
	ep, err := netip.ParseAddrPort(endpoint)
	if err != nil || !ep.Addr().Is4() || !ep.Addr().IsGlobalUnicast() || ep.Addr().IsPrivate() || ep.Port() == 0 {
		return policy{}, errors.New("one public IPv4 TCP endpoint required")
	}
	addr := ep.Addr().As4()
	return policy{"system-local-proxy", "system-local-proxy-only", []rule{
		{0, appDiffers, 0}, {0, addressDiffers, binary.BigEndian.Uint32(addr[:])}, {0, portDiffers, uint32(ep.Port())}, {0, protocolDiffers, 6}, {1, allExternal, 0},
	}}, nil
}

// No command-line switch, environment variable or IPC parameter grants this.
// A system-wide policy requires independent platform qualification.
const qualifiedSystemGuard = false

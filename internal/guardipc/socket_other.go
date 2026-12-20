//go:build !linux

package guardipc

import "net"

func Call(Request) (Report, error)    { return Report{}, ErrUnavailable }
func Peer(*net.UnixConn, uint32) bool { return false }

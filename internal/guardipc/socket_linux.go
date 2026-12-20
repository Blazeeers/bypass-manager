package guardipc

import (
	"encoding/json"
	"io"
	"net"
	"syscall"
	"time"
)

// Abstract sockets are isolated by the kernel's network namespace. A name
// alone is not proof of identity. Check the kernel credentials at both ends.
func Peer(c *net.UnixConn, uid uint32) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		ok = err == nil && cred.Uid == uid
	})
	return err == nil && ok
}
func Call(q Request) (Report, error) {
	limit := time.Second
	if q.Action == "arm" {
		limit = 10 * time.Second
	}
	c, err := net.DialTimeout("unix", Address, limit)
	if err != nil {
		return Report{}, ErrUnavailable
	}
	defer c.Close()
	if !Peer(c.(*net.UnixConn), 0) || c.SetDeadline(time.Now().Add(limit)) != nil {
		return Report{}, ErrUnavailable
	}
	if json.NewEncoder(c).Encode(q) != nil {
		return Report{}, ErrUnavailable
	}
	var r Report
	d := json.NewDecoder(io.LimitReader(c, 2048))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil || !r.Valid(time.Now()) {
		return Report{}, ErrUnavailable
	}
	return r, nil
}

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/guardipc"
)

type service struct {
	g     guard
	id    string
	allow bool
	stats bool
}

// Unarmed requires a successful listing. A failed or foreign table inspection
// must never be treated as evidence that protection is off.
func (g guard) absent() bool {
	b, err := g.nft("", "-j", "list", "tables")
	var doc struct {
		Entries []map[string]json.RawMessage `json:"nftables"`
	}
	if err != nil || json.Unmarshal(b, &doc) != nil || doc.Entries == nil {
		return false
	}
	for _, v := range doc.Entries {
		if len(v) != 1 {
			return false
		}
		if _, ok := v["metainfo"]; ok {
			continue
		}
		var row struct{ Family, Name string }
		if json.Unmarshal(v["table"], &row) != nil || row.Family == "" || row.Name == "" || (row.Family == "ip" || row.Family == "inet") && row.Name == table {
			return false
		}
	}
	return true
}
func (s *service) read() guardipc.Report {
	r := guardipc.Report{Scope: s.g.scope(), Instance: s.id, State: "unknown"}
	h, err := s.g.inspect()
	if err == nil {
		s.allow = false
		r.State = "armed"
		r.Handle = h
		if s.stats {
			if c, e := snapshot(s.g, h); e == nil {
				r.Counters = &guardipc.Reading{Index: c.Index, RX: c.RX, TX: c.TX}
			} else if current, e := s.g.inspect(); e != nil || current != h {
				r.State = "unknown"
				r.Handle = 0
			}
		}
	} else if s.g.absent() {
		r.State = "unarmed"
		r.CanArm = s.allow
	}
	r.Measured = time.Now().UnixMilli()
	return r
}
func (s *service) execute(q guardipc.Request) (guardipc.Report, error) {
	switch q.Action {
	case "status":
		return s.read(), nil
	case "arm":
		if q.Scope != s.g.scope() && !(q.Scope == "" && !s.g.strict) || !s.allow || q.Instance != s.id || !s.read().CanArm {
			return guardipc.Report{}, guardipc.ErrUnavailable
		}
		if err := checkIdle(); err != nil {
			return guardipc.Report{}, err
		}
		s.allow = false
		if err := s.g.arm(); err != nil {
			return guardipc.Report{}, err
		}
		return s.read(), nil
	}
	return guardipc.Report{}, guardipc.ErrUnavailable
}
func checkIdle() error {
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, i := range ifaces {
		if i.Name == device {
			return errors.New("stop the existing bridge before changing protection")
		}
	}
	return nil
}
func serve(ctx context.Context, g guard, uid int, allow, stats bool) error {
	if os.Geteuid() != 0 || uid < 0 || uint64(uid) >= 1<<32-1 {
		return errors.New("requires an explicit client uid and root service in the dedicated namespace")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	s := service{g: g, id: hex.EncodeToString(id[:]), allow: allow, stats: stats}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: guardipc.Address, Net: "unix"})
	if err != nil {
		return err
	}
	defer l.Close()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		func() {
			defer c.Close()
			if !guardipc.Peer(c, uint32(uid)) || c.SetReadDeadline(time.Now().Add(time.Second)) != nil {
				return
			}
			var q guardipc.Request
			d := json.NewDecoder(io.LimitReader(c, 512))
			d.DisallowUnknownFields()
			if d.Decode(&q) != nil || ctx.Err() != nil {
				return
			}
			r, err := s.execute(q)
			if err == nil && c.SetWriteDeadline(time.Now().Add(time.Second)) == nil {
				_ = json.NewEncoder(c).Encode(r)
			}
		}()
	}
}

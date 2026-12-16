package helper

import (
	"errors"
	"sync"
)

// TUNOwner keeps one authenticated channel per created adapter. Service
// operations never share these channels or inherit their elevation.
type TUNOwner struct {
	mu       sync.Mutex
	channels map[string]*ChannelServer
}

func (o *TUNOwner) Request(req Request, open func() (*ChannelServer, error)) (Result, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if req.Name == "" {
		return Result{}, errors.New("empty adapter name")
	}
	srv := o.channels[req.Name]
	switch req.Type {
	case OpTUNCreate:
		if srv != nil {
			return Result{}, errors.New("adapter already held")
		}
		var err error
		srv, err = open()
		if err != nil {
			return Result{}, err
		}
	case OpTUNRemove:
		if srv == nil {
			return Result{}, errors.New("adapter not held")
		}
	default:
		return Result{}, errors.New("expected TUN operation")
	}
	res, err := srv.Request(req)
	if err == nil && (res.V != ProtocolVersion || res.Type != req.Type) {
		err = errors.New("unexpected helper response")
	}
	if err != nil || req.Type == OpTUNCreate && !res.OK || req.Type == OpTUNRemove && res.OK {
		srv.Close()
		delete(o.channels, req.Name)
	} else if req.Type == OpTUNCreate {
		if o.channels == nil {
			o.channels = make(map[string]*ChannelServer)
		}
		o.channels[req.Name] = srv
	}
	return res, err
}

func (o *TUNOwner) ReleaseAll() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	var failures []error
	for name, srv := range o.channels {
		res, err := srv.Request(Request{Type: OpTUNRemove, Name: name})
		if err != nil {
			failures = append(failures, err)
		} else if !res.OK || res.Type != OpTUNRemove || res.V != ProtocolVersion {
			failures = append(failures, errors.New("helper did not confirm TUN removal"))
		}
		srv.Close()
		delete(o.channels, name)
	}
	return errors.Join(failures...)
}

package main

import (
	"context"
	"errors"
	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"net"
	"sync"
	"time"
)

type externalSession struct {
	child      *component.Child
	node       component.Node
	release    func() error
	mu         sync.Mutex
	state      daemon.ExecutorStatus
	finished   chan struct{}
	cleanupErr error
}

func (s *externalSession) health() daemon.ExecutorStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	if !s.child.Alive() {
		st.Running = false
		st.Path = "unavailable"
		st.Reason = "внешний компонент завершился"
	}
	return st
}

func startExternal(ctx context.Context, dir, alias string, gen int64) (*externalSession, error) {
	node, err := component.Load(dir, alias)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	ln.Close()
	child, err := component.Start(dir, node.Engine, node.Config(port))
	if err != nil {
		return nil, err
	}
	s := &externalSession{child: child, node: node, finished: make(chan struct{}), state: daemon.ExecutorStatus{Generation: gen, ListenAddr: addr, PID: child.PID(), Engine: node.Engine}}
	// Wait for the process to accept SOCKS connections, then verify the route.
	if err := s.waitPath(ctx, addr); err != nil {
		_ = child.Stop()
		return nil, err
	}
	if node.TUN {
		s.release, err = openTunnel(node.Target(), port, node.Routes)
		if err == nil {
			err = s.waitPath(ctx, "")
		}
		if err != nil {
			if s.release != nil {
				err = errors.Join(err, s.release())
			}
			return nil, errors.Join(err, child.Stop())
		}
		s.state.TUN = true
	}
	s.state.Running = true
	s.state.Path = "verified"
	go s.watch()
	return s, nil
}

func (s *externalSession) waitPath(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		if !s.child.Alive() {
			return errors.New("внешний компонент завершился до проверки пути")
		}
		if err := s.node.ProbePath(ctx, addr); err == nil && s.child.Alive() {
			return nil
		}
		select {
		case <-s.child.Done:
			return errors.New("внешний компонент завершился")
		case <-ctx.Done():
			return errors.New("проверка сетевого пути не прошла")
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *externalSession) watch() {
	defer close(s.finished)
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	addr := s.state.ListenAddr
	if s.node.TUN {
		addr = ""
	}
	for {
		select {
		case <-s.child.Done:
			if s.release != nil {
				s.cleanupErr = s.release()
			}
			s.mu.Lock()
			s.state = daemon.ExecutorStatus{Reason: "внешний процесс завершился", Path: "unavailable", Engine: s.node.Engine}
			s.mu.Unlock()
			return
		case <-t.C:
			err := s.node.ProbePath(context.Background(), addr)
			s.mu.Lock()
			s.state.Path = "verified"
			s.state.Reason = ""
			if err != nil {
				s.state.Path = "unavailable"
				s.state.Reason = err.Error()
			}
			s.mu.Unlock()
		}
	}
}

func (s *externalSession) stop(ctx context.Context) error {
	if err := s.child.Stop(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.finished:
		return s.cleanupErr
	}
}

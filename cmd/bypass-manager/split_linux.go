package main

import (
	"errors"
	"os"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
)

func startSplitBridge(p *splitPlan, port int, cfg map[string]any) (func() error, func() bool, error) {
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return nil, nil, &capabilityMissingError{Feature: "Linux /dev/net/tun unavailable"}
	}
	var unlock func()
	if !p.leased && p.registry != "" {
		var err error
		unlock, err = modulestore.New(p.registry).Lease("sing-box")
		if err != nil {
			return nil, nil, err
		}
		defer func() {
			if unlock != nil {
				unlock()
			}
		}()
	}
	dir, err := engineDir(p.dir, p.registry, "sing-box", p.managed)
	if err != nil {
		return nil, nil, err
	}
	child, err := component.Start(dir, "sing-box", cfg)
	if err != nil {
		return nil, nil, err
	}
	lease := unlock
	unlock = nil
	release := sync.OnceValue(func() error {
		if lease != nil {
			defer lease()
		}
		err := child.StopBridge()
		if splitReady(p.name) {
			return errors.Join(err, errors.New("split capture removal not confirmed"))
		}
		return err
	})
	return release, child.Alive, nil
}

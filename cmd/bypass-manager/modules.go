package main

import (
	"errors"
	"path/filepath"
	"runtime"

	"github.com/Blazeeers/bypass-manager/internal/modulestore"
)

// An explicit registry selection never falls back to a legacy executable.
// component.Start independently enforces the pinned platform digest.
func engineDir(legacy, registry, engine string, managed bool) (string, error) {
	if registry == "" {
		if managed {
			return "", errors.New("module registry required")
		}
		return legacy, nil
	}
	s := modulestore.New(registry)
	e, err := s.Get(engine)
	if errors.Is(err, modulestore.ErrNotFound) && !managed {
		return legacy, nil
	}
	if err != nil {
		return "", err
	}
	if e.State != modulestore.StateInstalled {
		return "", errors.New("engine module disabled")
	}
	entries, err := s.List()
	if err != nil {
		return "", err
	}
	if _, err = modulestore.CheckSet(entries, e.Manifest, true); err != nil {
		return "", err
	}
	path, err := s.Runnable(engine)
	if err != nil {
		return "", err
	}
	base := engine
	if runtime.GOOS == "windows" {
		base += ".exe"
	}
	if filepath.Base(path) != base {
		return "", errors.New("invalid engine entry name")
	}
	return filepath.Abs(filepath.Dir(path))
}

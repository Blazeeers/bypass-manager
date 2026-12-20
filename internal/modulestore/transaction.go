package modulestore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/transport"
)

// state.json is the commit point. An empty slot refers to the original v1 layout.
type pointer struct {
	Seen           map[string]int64 `json:"seen,omitempty"`
	Signed         bool             `json:"signed,omitempty"`
	PreviousSigned bool             `json:"previous_signed,omitempty"`
	Digest         string           `json:"digest,omitempty"`
	Nonce          string           `json:"nonce,omitempty"`
	IndexTime      int64            `json:"index_time,omitempty"`
	PreviousDigest string           `json:"previous_digest,omitempty"`

	State          string `json:"state"`
	Source         string `json:"source"`
	Revision       int    `json:"revision"`
	Slot           string `json:"slot,omitempty"`
	Previous       string `json:"previous,omitempty"`
	PreviousSource string `json:"previous_source,omitempty"`
	Transaction    string `json:"transaction,omitempty"`
}

func (s *Store) lock() (func(), error) {
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	l := transport.NewProfileLock(s.dir)
	if err := l.Acquire(); err != nil {
		return nil, err
	}
	return l.Release, nil
}
func (s *Store) readPointer(id string) (pointer, error) {
	if !mod.ValidName(id) || !filepath.IsLocal(id) {
		return pointer{}, errors.New("invalid module id")
	}
	var p pointer
	if info, err := os.Lstat(s.moduleDir(id)); err != nil {
		if os.IsNotExist(err) {
			return p, ErrNotFound
		}
		return p, err
	} else if !info.IsDir() {
		return p, errors.New("invalid module directory")
	}
	raw, err := os.ReadFile(s.statePath(id))
	if os.IsNotExist(err) {
		return pointer{State: StateInstalled}, nil
	}
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if p.State != StateDisabled && p.State != StateInstalled {
		return p, errors.New("invalid module state")
	}
	for _, slot := range []string{p.Slot, p.Previous} {
		if slot != "" && (!strings.HasPrefix(slot, ".release-") || filepath.Base(slot) != slot || !filepath.IsLocal(slot)) {
			return p, errors.New("invalid release slot")
		}
	}
	if p.Slot != "" {
		info, err := os.Lstat(filepath.Join(s.moduleDir(id), p.Slot))
		if err != nil || !info.IsDir() {
			return pointer{}, errors.New("invalid active directory")
		}
	}
	return p, nil
}

var ErrPublished = errors.New("publication requires reconciliation")
var ErrRevision = errors.New("module revision changed")

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func publish(dir, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if st, err := os.Lstat(path); err == nil && (!st.Mode().IsRegular() || st.Mode().Perm()&0200 == 0) {
		return os.ErrPermission
	}
	f, err := os.CreateTemp(dir, ".meta-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	if err = syncDir(dir); err != nil {
		return ErrPublished
	}
	return nil
}

// Put verifies the expected identity before creating or replacing a release.
// Existing releases are never removed during staging or on failure.
func (s *Store) Put(pkg, id string, replace bool, tx string) (Entry, error) {
	return s.put(pkg, id, replace, tx, false, nil)
}
func (s *Store) put(pkg, id string, replace bool, tx string, repair bool, check func(mod.Manifest, *pointer, bool) error) (Entry, error) {
	m, err := validatePackage(pkg)
	if err != nil {
		return Entry{}, err
	}
	if id != "" && id != m.ID {
		return Entry{}, errors.New("module id mismatch")
	}
	id = m.ID
	unlock, err := s.lock()
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	release, err := s.Lease(id)
	if err != nil {
		return Entry{}, err
	}
	defer release()
	root := s.moduleDir(id)
	p, err := s.readPointer(id)
	exists := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Entry{}, err
	}
	if exists && !replace {
		return Entry{}, fmt.Errorf("модуль %q уже установлен", id)
	}
	parent := s.dir
	if exists {
		if _, err = s.Get(id); err != nil {
			return Entry{}, err
		}
		parent = root
	} else {
		p.State = StateInstalled
	}
	if check != nil {
		if err = check(m, &p, exists); err != nil {
			return Entry{}, err
		}
	}
	tmp, err := os.MkdirTemp(parent, ".release-")
	if err != nil {
		return Entry{}, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(tmp)
		}
	}()
	for _, file := range m.Files {
		rel := filepath.FromSlash(file.Path)
		dst := filepath.Join(tmp, rel)
		if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return Entry{}, err
		}
		if err = copyFile(filepath.Join(pkg, rel), dst, file.Size); err != nil {
			return Entry{}, err
		}
		if err = syncDir(filepath.Dir(dst)); err != nil {
			return Entry{}, err
		}
	}
	if err = publish(tmp, "manifest.json", m); err != nil {
		return Entry{}, err
	}
	if _, err = validatePackage(tmp); err != nil {
		return Entry{}, err
	}
	p.Revision++
	if exists {
		old, err := s.Get(id)
		if err != nil {
			return Entry{}, err
		}
		if !repair {
			p.PreviousDigest, err = mod.ManifestDigest(old.Manifest)
			if err != nil {
				return Entry{}, err
			}
			p.Previous, p.PreviousSource = p.Slot, p.Source
			p.PreviousSigned = p.Signed
		}
		p.Slot = filepath.Base(tmp)
	}
	p.Digest, err = mod.ManifestDigest(m)
	if err != nil {
		return Entry{}, err
	}
	if !repair {
		p.Transaction = tx
	}
	p.Signed = check != nil
	p.Source = pkg
	if exists {
		if err = syncDir(root); err != nil {
			return Entry{}, err
		}
		if s.switchHook != nil {
			s.switchHook("before")
		}
		keep = true // publication may have succeeded even when directory sync fails
		if err = publish(root, "state.json", p); err != nil {
			return Entry{}, err
		}
		if s.switchHook != nil {
			s.switchHook("after")
		}
	} else {
		if err = publish(tmp, "state.json", p); err != nil {
			return Entry{}, err
		}
		if err = os.Rename(tmp, root); err != nil {
			return Entry{}, err
		}
		keep = true
		if err = syncDir(s.dir); err != nil {
			return Entry{}, ErrPublished
		}
	}
	e, err := s.Get(id)
	if err != nil {
		return Entry{}, ErrPublished
	}
	return e, nil
}

func (s *Store) change(id, state string) error { return s.set(id, state, nil) }
func (s *Store) SetEnabledAt(id string, enabled bool, revision int) error {
	state := StateDisabled
	if enabled {
		state = StateInstalled
	}
	return s.set(id, state, &revision)
}
func (s *Store) set(id, state string, revision *int) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	release, err := s.Lease(id)
	if err != nil {
		return err
	}
	defer release()
	p, err := s.readPointer(id)
	if err != nil {
		return err
	}
	if revision != nil && *revision != p.Revision {
		return ErrRevision
	}
	old, err := s.Get(id)
	if err != nil {
		return err
	}
	if err = s.check(old.Manifest, state == StateInstalled); err != nil {
		return err
	}
	p.Revision++
	p.State = state
	return publish(s.moduleDir(id), "state.json", p)
}

func (s *Store) RestorePrevious(id, tx string) (Entry, error) {
	unlock, err := s.lock()
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	release, err := s.Lease(id)
	if err != nil {
		return Entry{}, err
	}
	defer release()
	p, err := s.readPointer(id)
	if err != nil {
		return Entry{}, err
	}
	if tx == "" || p.Transaction != tx || p.Slot == "" || p.PreviousDigest == "" || (p.Signed && !p.PreviousSigned) {
		return Entry{}, errors.New("unknown module transaction")
	}
	m, err := validatePackage(filepath.Join(s.moduleDir(id), p.Previous))
	if err != nil || m.ID != id {
		return Entry{}, errors.New("previous release unavailable")
	}
	digest, err := mod.ManifestDigest(m)
	if err != nil || digest != p.PreviousDigest {
		return Entry{}, errors.New("previous release changed")
	}
	if err = s.check(m, p.State == StateInstalled); err != nil {
		return Entry{}, err
	}
	p.Signed, p.PreviousSigned = p.PreviousSigned, false
	p.Digest, p.PreviousDigest = digest, ""
	p.Slot, p.Source = p.Previous, p.PreviousSource
	p.Transaction, p.Previous, p.PreviousSource = "", "", ""
	p.Revision++
	if err = publish(s.moduleDir(id), "state.json", p); err != nil {
		return Entry{}, err
	}
	e, err := s.Get(id)
	if err != nil {
		return Entry{}, ErrPublished
	}
	return e, nil
}

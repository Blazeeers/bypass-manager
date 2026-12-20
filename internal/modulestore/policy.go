package modulestore

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/kernel/modules"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// CheckSet resolves the exact enabled set, without implicitly enabling providers.
func CheckSet(entries []Entry, candidate mod.Manifest, enabled bool) (modules.Plan, error) {
	host := modules.Host{OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: protocol.APIVersion}
	catalog := map[string][]mod.Manifest{}
	var wants []modules.Want
	add := func(m mod.Manifest) {
		catalog[m.ID] = []mod.Manifest{m}
		wants = append(wants, modules.Want{ID: m.ID, Version: m.Version})
	}
	for _, e := range entries {
		m := e.Manifest
		if m.ID == candidate.ID || e.State != StateInstalled || m.OS != host.OS || m.Arch != host.Arch {
			continue
		}
		add(m)
	}
	if enabled {
		if candidate.ModuleAPI != 1 {
			return modules.Plan{}, errors.New("unsupported module API")
		}
		add(candidate)
	}
	return modules.Resolve(catalog, wants, host)
}

func (s *Store) check(m mod.Manifest, enabled bool) error {
	entries, err := s.List()
	if err != nil {
		return err
	}
	_, err = CheckSet(entries, m, enabled)
	return err
}

// The root is provisioned out of band. Never trust a key shipped with a kit.
func (s *Store) PutSigned(pkg, id, tx string, restore bool) (Entry, error) {
	return s.put(pkg, id, true, tx, restore, func(m mod.Manifest, p *pointer, exists bool) error {
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(s.dir), "module-roots.json"))
		var roots mod.RootSet
		if err != nil || json.Unmarshal(raw, &roots) != nil || len(roots) == 0 {
			return errors.New("no trusted module publisher")
		}
		for key, pub := range roots {
			if len(pub) != ed25519.PublicKeySize || key != mod.KeyID(pub) {
				return errors.New("invalid trust root")
			}
		}
		path := filepath.Join(pkg, "index.json")
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			return errors.New("missing or invalid signed index")
		}
		raw, err = os.ReadFile(path)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		idx, err := mod.VerifyIndex(roots, raw, now, p.Nonce)
		if err != nil {
			return err
		}
		if p.Seen == nil {
			p.Seen = map[string]int64{}
		}
		for n, stamp := range p.Seen {
			if stamp < now-mod.MaxSkewSeconds {
				delete(p.Seen, n)
			}
		}
		if _, replay := p.Seen[idx.Nonce]; replay || len(idx.Nonce) > 128 || len(p.Seen) >= 4096 {
			return errors.New("invalid or reused release nonce")
		}
		p.Seen[idx.Nonce] = idx.Timestamp
		if len(idx.Entries) != 1 {
			return errors.New("expected a single module release")
		}
		e := idx.Entries[0]
		digest, err := mod.ManifestDigest(m)
		var size int64
		for _, f := range m.Files {
			size += f.Size
		}
		if err != nil || e.Issuer != idx.KeyID || e.ID != id || e.Version != m.Version || e.OS != runtime.GOOS || e.Arch != runtime.GOARCH || m.OS != e.OS || m.Arch != e.Arch || digest != e.ManifestSHA || size != e.Size {
			return errors.New("signed release mismatch")
		}
		if idx.Timestamp < p.IndexTime {
			return errors.New("stale signed release")
		}
		if len(m.Permissions) > 0 {
			return errors.New("module permissions require approval")
		}
		if exists {
			old, err := s.Get(id)
			if err != nil {
				return err
			}
			if !restore && mod.CompareVersions(m.Version, old.Manifest.Version) <= 0 {
				return errors.New("version must increase")
			}
			if restore {
				current, _ := mod.ManifestDigest(old.Manifest)
				if digest != current {
					return errors.New("use transaction_id to restore a different release")
				}
			}
		} else if restore {
			return ErrNotFound
		}
		p.Nonce, p.IndexTime = idx.Nonce, idx.Timestamp
		if err = s.check(m, p.State == StateInstalled); err != nil {
			return err
		}
		return nil
	})
}

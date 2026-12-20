package modulestore

import (
	"errors"
	"os"
	"path/filepath"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/transport"
)

// Lease lives outside the replaceable directory. Always acquire it before
// resolving a binary. The OS releases ownership if the controller dies.
func (s *Store) Lease(id string) (func(), error) {
	if !mod.ValidName(id) || !filepath.IsLocal(id) {
		return nil, errors.New("invalid module id")
	}
	path := filepath.Join(s.dir, ".owners", id)
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	l := transport.NewProfileLock(path)
	if err := l.Acquire(); err != nil {
		return nil, err
	}
	return l.Release, nil
}

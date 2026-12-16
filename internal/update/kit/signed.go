package kit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/update/verify"
	"github.com/Blazeeers/bypass-manager/packaging"
)

// InstallSigned is the only production installation entry point. For an
// unpacked release the signed payload is the exact manifest.json byte stream.
// The manifest binds every file copied to the private staging directory.
func (c *Coordinator) InstallSigned(id, release, expected, target, dst, src, meta string) (map[string]string, string, error) {
	md, err := verify.LocalMetadata(filepath.Dir(c.dir), meta, time.Now().Unix(), 64<<20)
	if err != nil {
		return nil, "", err
	}
	if md.Version == "" || md.MinAPI > protocol.APIVersion || (target != "" && target != md.Version) || (release != "" && release != md.Nonce) {
		return nil, "", errors.New("release, version or API mismatch")
	}
	root, err := rootPath(src)
	if err != nil {
		return nil, "", err
	}
	files, err := snapshot(root, c.goos)
	if err != nil {
		return nil, "", err
	}
	raw, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		return nil, "", err
	}
	if md.PayloadSize != int64(len(raw)) || files["manifest.json"] != md.PayloadHash || verify.Checksum(raw) != md.PayloadHash {
		return nil, "", errors.New("manifest differs from signed payload")
	}
	m, err := packaging.Decode(raw)
	if err != nil {
		return nil, "", err
	}
	if err := packaging.CheckPlatform(m); err != nil {
		return nil, "", err
	}
	if m.Version != md.Version || m.BuildID == "" || !slices.Contains(m.APIVersions, protocol.APIVersion) || !slices.Contains(m.SchemaVersions, protocol.DataSchema) || m.SnapshotSchema != protocol.SnapshotSchema {
		return nil, "", errors.New("incompatible package manifest")
	}
	paths, err := layout(root, c.goos)
	if err != nil {
		return nil, "", err
	}
	entries := map[string]string{}
	for key, path := range paths {
		if key != "manifest.json" && key != "checksums.txt" {
			entries[filepath.ToSlash(path)] = key
		}
	}
	var sums strings.Builder
	for _, f := range m.Files {
		key, ok := entries[f.Path]
		if !ok || files[key] != f.SHA256 {
			return nil, "", fmt.Errorf("file differs from signed manifest: %s", f.Path)
		}
		fi, err := os.Stat(filepath.Join(root, paths[key]))
		if err != nil {
			return nil, "", err
		}
		if fi.Size() != f.Size {
			return nil, "", errors.New("manifest size mismatch")
		}
		delete(entries, f.Path)
		fmt.Fprintf(&sums, "%s  %s\n", f.SHA256, f.Path)
	}
	if len(entries) != 0 || files["checksums.txt"] != verify.Checksum([]byte(sums.String())) {
		return nil, "", errors.New("incomplete signed file set or invalid checksums")
	}
	hashes, err := c.install(id, md.Nonce, expected, dst, root, files)
	return hashes, md.Version, err
}

package kit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A generation owns a dedicated package directory. Never replace a tree
// containing profile data, unrelated files, symlinks or special files.
func rootPath(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("empty package path")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	abs = filepath.Join(parent, filepath.Base(abs))
	if filepath.Base(abs) == "bin" {
		if _, err := os.Stat(filepath.Join(parent, "manifest.json")); err == nil {
			abs = parent
		}
	}
	if filepath.Dir(abs) == abs {
		return "", errors.New("invalid package root")
	}
	return abs, nil
}

func layout(root, goos string) (map[string]string, error) {
	fi, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, errors.New("expected package directory")
	}
	prefix := ""
	if d, e := os.Lstat(filepath.Join(root, "bin")); e == nil && d.IsDir() {
		prefix = "bin/"
	}
	paths := map[string]string{}
	allowed := map[string]string{"manifest.json": "manifest.json", "checksums.txt": "checksums.txt"}
	for _, n := range Programs {
		allowed[prefix+n+Suffix(goos)] = n
	}
	if goos == "windows" {
		for _, n := range []string{"wintun.dll", "wintun.LICENSE.txt"} {
			allowed[prefix+n] = n
		}
	}
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if p == root {
			return nil
		}
		rel, e := filepath.Rel(root, p)
		if e != nil {
			return e
		}
		name := filepath.ToSlash(rel)
		if d.IsDir() && name == "bin" {
			return nil
		}
		key, ok := allowed[name]
		if !ok || !d.Type().IsRegular() {
			return fmt.Errorf("unexpected package entry %q", name)
		}
		paths[key] = rel
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, n := range Programs {
		if paths[n] == "" {
			return nil, fmt.Errorf("missing %s", n)
		}
	}
	return paths, nil
}

func snapshot(root, goos string) (map[string]string, error) {
	paths, err := layout(root, goos)
	if err != nil {
		return nil, err
	}
	hashes := map[string]string{}
	for key, rel := range paths {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return nil, err
		}
		h := sha256.Sum256(data)
		hashes[key] = hex.EncodeToString(h[:])
	}
	if filepath.Dir(paths[Programs[0]]) == "bin" {
		hashes["@layout"] = "bin"
	}
	return hashes, nil
}

func stage(src, dst, goos string, want map[string]string) (string, error) {
	paths, err := layout(src, goos)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".bm-stage-")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(tmp)
		}
	}()
	for _, rel := range paths {
		p := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return "", err
		}
		if err := copyFile(filepath.Join(src, rel), p); err != nil {
			return "", err
		}
	}
	got, err := snapshot(tmp, goos)
	if err != nil {
		return "", err
	}
	if !hashesEqual(got, want) {
		return "", errors.New("staged generation differs from verified input")
	}
	if info, err := os.Stat(dst); err == nil {
		if err := os.Chmod(tmp, info.Mode().Perm()); err != nil {
			return "", err
		}
	}
	keep = true
	return tmp, nil
}

func disjoint(a, b string) bool {
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		r, e := filepath.Rel(pair[0], pair[1])
		if e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(os.PathSeparator)) {
			return false
		}
	}
	return true
}

// On platforms without a directory exchange the old directory remains
// recoverable under a deterministic sibling name until the second rename.
func (c *Coordinator) publish(src, dst string, want, before map[string]string) error {
	tmp, err := stage(src, dst, c.goos, want)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if before == nil {
		return os.Rename(tmp, dst)
	}
	old := dst + ".bm-previous"
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		return fmt.Errorf("%w: pending directory %s", ErrOutcomeUnknown, old)
	}
	got, err := snapshot(dst, c.goos)
	if err != nil || !hashesEqual(got, before) {
		return fmt.Errorf("%w: active generation changed", ErrOutcomeUnknown)
	}
	if exchanged, err := exchangeDirs(tmp, dst); exchanged || err != nil {
		return err
	}
	if err := os.Rename(dst, old); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		if restore := os.Rename(old, dst); restore != nil {
			return fmt.Errorf("%w: %v, restore: %v", ErrOutcomeUnknown, err, restore)
		}
		return err
	}
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("%w: cleanup: %v", ErrOutcomeUnknown, err)
	}
	return nil
}

func (c *Coordinator) recoverRename(dst string, before, after map[string]string) error {
	old := dst + ".bm-previous"
	if _, err := os.Lstat(old); os.IsNotExist(err) {
		return nil
	}
	got, err := snapshot(old, c.goos)
	if err != nil || !hashesEqual(got, before) {
		return ErrOutcomeUnknown
	}
	if _, err := os.Lstat(dst); os.IsNotExist(err) {
		return os.Rename(old, dst)
	}
	current, err := snapshot(dst, c.goos)
	if err != nil || !hashesEqual(current, after) {
		return ErrOutcomeUnknown
	}
	return os.RemoveAll(old)
}

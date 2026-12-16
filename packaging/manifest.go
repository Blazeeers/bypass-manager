// Package packaging — манифест комплекта (карточка I01): платформа,
// архитектура, версия, диапазоны API и схем, длина и хэш каждого файла,
// зависимости и идентификатор сборки. Установка из локального пакета без
// исходников проверяется на отдельной виртуальной машине.
package packaging

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"os"
	"path/filepath"
	"runtime"
	"sort"
)

// FileEntry — файл комплекта: относительный путь, длина, sha256.
type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest — манифест комплекта установки/обновления.
type Manifest struct {
	Platform       string      `json:"platform"`
	Arch           string      `json:"arch"`
	Version        string      `json:"version"`
	APIVersions    []int       `json:"api_versions"`
	SnapshotSchema int         `json:"snapshot_schema"`
	SchemaVersions []int       `json:"schema_versions"`
	Files          []FileEntry `json:"files"`
	Dependencies   []string    `json:"dependencies"`
	BuildID        string      `json:"build_id"`
}

// BuildManifest — манифест из содержимого файлов (путь → байты): длина и
// хэш каждого файла; пути отсортированы (детерминированный манифест).
func BuildManifest(platform, arch, version, buildID string, apiVersions, schemaVersions []int, files map[string][]byte) Manifest {
	m := Manifest{
		Platform: platform, Arch: arch, Version: version,
		SnapshotSchema: protocol.SnapshotSchema, APIVersions: apiVersions, SchemaVersions: schemaVersions,
		Dependencies: []string{}, BuildID: buildID,
	}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		data := files[path]
		sum := sha256.Sum256(data)
		m.Files = append(m.Files, FileEntry{
			Path: path, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]),
		})
	}
	return m
}

// Encode — JSON манифеста (детерминированный порядок полей — struct tags).
func (m Manifest) Encode() ([]byte, error) { return json.Marshal(m) }

// WritePackage — артефакты выпуска (QR16): файлы комплекта, манифест
// (manifest.json) и контрольные суммы (checksums.txt, sha256 на файл) в
// outDir. Платформа/архитектура — текущие (пакет для ОС сборки). Публичный
// релиз не создаётся: вызывающий решает, куда класть артефакты.
func WritePackage(outDir, version, buildID string, files map[string][]byte) (Manifest, error) {
	m := BuildManifest(runtime.GOOS, runtime.GOARCH, version, buildID,
		[]int{protocol.APIVersion}, []int{protocol.DataSchema}, files)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return m, err
	}
	for _, entry := range m.Files {
		full := filepath.Join(outDir, filepath.FromSlash(entry.Path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return m, err
		}
		if err := os.WriteFile(full, files[entry.Path], 0o755); err != nil {
			return m, err
		}
	}
	raw, err := m.Encode()
	if err != nil {
		return m, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "manifest.json"), raw, 0o644); err != nil {
		return m, err
	}
	var sums string
	for _, entry := range m.Files {
		sums += fmt.Sprintf("%s  %s\n", entry.SHA256, entry.Path)
	}
	if err := os.WriteFile(filepath.Join(outDir, "checksums.txt"), []byte(sums), 0o644); err != nil {
		return m, err
	}
	return m, nil
}

// Decode — разбор манифеста.
func Decode(raw []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// CheckPlatform — платформа и архитектура пакета должны совпадать с ОС
// установки (QR11): чужой пакет отвергается до записи. ValidateManifest
// остаётся независимым от хоста (кросс-сборочные тесты).
func CheckPlatform(m Manifest) error {
	if m.Platform != runtime.GOOS {
		return fmt.Errorf("платформа пакета %q не совпадает с %q", m.Platform, runtime.GOOS)
	}
	if m.Arch != runtime.GOARCH {
		return fmt.Errorf("архитектура пакета %q не совпадает с %q", m.Arch, runtime.GOARCH)
	}
	return nil
}

// ValidateManifest — полнота манифеста (платформа, архитектура, версия,
// идентификатор сборки, хотя бы один файл) и соответствие файлов: длина и
// sha256 каждого файла из root сверяются с манифестом; лишний файл в root —
// ошибка (состав комплекта точен).
func ValidateManifest(m Manifest, root string) error {
	if m.Platform == "" || m.Arch == "" || m.Version == "" || m.BuildID == "" {
		return fmt.Errorf("манифест: неполные поля (platform/arch/version/build_id)")
	}
	if len(m.Files) == 0 {
		return fmt.Errorf("манифест: пустой список файлов")
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		if seen[f.Path] {
			return fmt.Errorf("манифест: повтор пути %q", f.Path)
		}
		seen[f.Path] = true
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.Path)))
		if err != nil {
			return fmt.Errorf("манифест: файл %q: %w", f.Path, err)
		}
		if int64(len(data)) != f.Size {
			return fmt.Errorf("манифест: %q: длина %d != %d", f.Path, len(data), f.Size)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return fmt.Errorf("манифест: %q: хэш не совпадает", f.Path)
		}
	}
	// Лишние файлы в root — состав комплекта точен.
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if !seen[rel] {
			return fmt.Errorf("манифест: лишний файл %q (состав комплекта точен)", rel)
		}
		return nil
	})
	return err
}

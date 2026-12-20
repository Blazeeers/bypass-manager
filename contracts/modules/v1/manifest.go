// Package modules содержит версионированное описание устанавливаемого модуля
// (контракт M04, contracts/modules/v1). Манифест — единица подписанного
// пакета: id, версия, тип, платформа, диапазоны API, точка входа,
// предоставляемые/требуемые/конфликтующие возможности, полномочия и список
// файлов с digest/размером. Пакет — чистая схема и валидация без I/O:
// канонические байты для подписи, числовое сравнение версий, защита путей
// от выхода из каталога и коллизий, пределы состава.
package modules

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
)

// SchemaVersion — текущая версия схемы описания. Неизвестная схема отвергается.
const SchemaVersion = 1

// Kind — тип модуля: одноразовая задача или служба.
const (
	KindOneshot = "oneshot"
	KindService = "service"
)

// Пределы состава пакета (M04.3): число файлов, общий объём, глубина дерева,
// длина имён. Время распаковки — за пределами схемы (адаптер установки).
const (
	MaxFiles     = 256
	MaxTotalSize = 256 << 20 // 256 MiB
	MaxDepth     = 16
	MaxNameLen   = 255
)

// validOS / validArch — заявленные платформы (строгая схема; прочие — отказ).
var validOS = map[string]bool{"linux": true, "windows": true}
var validArch = map[string]bool{"amd64": true, "arm64": true}

// FileEntry — файл пакета: путь относительно корня, sha256 (64 hex), размер.
type FileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// APIRange — диапазон версий хостового API [min, max].
type APIRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Manifest — описание модуля (единица подписанного пакета).
type Manifest struct {
	Schema      int         `json:"schema"`
	ID          string      `json:"id"`
	Version     string      `json:"version"`
	Kind        string      `json:"kind"`
	OS          string      `json:"os"`
	Arch        string      `json:"arch"`
	HostAPI     APIRange    `json:"host_api"`
	ModuleAPI   int         `json:"module_api"`
	Entry       string      `json:"entry"`
	Provides    []string    `json:"provides"`
	Requires    []string    `json:"requires"`
	Conflicts   []string    `json:"conflicts"`
	Permissions []string    `json:"permissions"`
	Files       []FileEntry `json:"files"`
}

// Parse разбирает и валидирует манифест из JSON. Невалидный — ошибка с причиной.
func Parse(raw []byte) (Manifest, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("манифест: разбор: %w", err)
	}
	if err := dec.Decode(new(any)); err == nil {
		return Manifest{}, errors.New("манифест: лишний JSON после объекта")
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Validate — строгая схема: версия схемы, поля, пути, digest, пределы.
func (m Manifest) Validate() error {
	if m.Schema != SchemaVersion {
		return fmt.Errorf("манифест: неподдерживаемая схема %d (ожидается %d)", m.Schema, SchemaVersion)
	}
	if !validName(m.ID) {
		return fmt.Errorf("манифест: некорректный id %q", m.ID)
	}
	if !validVersion(m.Version) {
		return fmt.Errorf("манифест: некорректная версия %q", m.Version)
	}
	if m.Kind != KindOneshot && m.Kind != KindService {
		return fmt.Errorf("манифест: неизвестный kind %q", m.Kind)
	}
	if !validOS[m.OS] {
		return fmt.Errorf("манифест: неподдерживаемая ОС %q", m.OS)
	}
	if !validArch[m.Arch] {
		return fmt.Errorf("манифест: неподдерживаемая архитектура %q", m.Arch)
	}
	if m.HostAPI.Min < 1 || m.HostAPI.Max < m.HostAPI.Min {
		return fmt.Errorf("манифест: некорректный host_api [%d,%d]", m.HostAPI.Min, m.HostAPI.Max)
	}
	if m.ModuleAPI < 1 {
		return fmt.Errorf("манифест: module_api должен быть >= 1")
	}
	if err := validRelPath(m.Entry, "entry"); err != nil {
		return err
	}
	if pathDepth(m.Entry) > MaxDepth {
		return fmt.Errorf("манифест: entry глубже %d: %q", MaxDepth, m.Entry)
	}
	for _, list := range [][]string{m.Provides, m.Requires, m.Conflicts, m.Permissions} {
		if err := validNameList(list); err != nil {
			return err
		}
	}
	if err := validFiles(m.Files); err != nil {
		return err
	}
	return nil
}

// ValidName — экспортируемый предикат имени (id/возможность/полномочие).
func ValidName(s string) bool { return validName(s) }

// ValidVersion — экспортируемый предикат версии (major.minor.patch).
func ValidVersion(s string) bool { return validVersion(s) }

// ValidOS / ValidArch — экспортируемые предикаты заявленных платформ.
func ValidOS(s string) bool   { return validOS[s] }
func ValidArch(s string) bool { return validArch[s] }

// ValidDigest — sha256 в нижнем hex (64 символа).
func ValidDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validName — имя модуля/возможности/полномочия: строчные буквы, цифры,
// точка/дефис/подчёркивание; не начинается и не заканчивается разделителем.
func validName(s string) bool {
	if s == "" || len(s) > MaxNameLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '.', c == '-', c == '_':
			if i == 0 || i == len(s)-1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validNameList(list []string) error {
	seen := map[string]bool{}
	for _, s := range list {
		if !validName(s) {
			return fmt.Errorf("манифест: некорректное имя %q", s)
		}
		if seen[s] {
			return fmt.Errorf("манифест: повтор имени %q", s)
		}
		seen[s] = true
	}
	return nil
}

// validVersion — версия из трёх точечных неотрицательных целых
// (major.minor.patch). Сравнение числовое (CompareVersions), строковое
// сравнение не используется.
func validVersion(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
		if len(part) > 1 && part[0] == '0' {
			return false // ведущий ноль
		}
	}
	return true
}

// CompareVersions сравнивает версии числово: 1.10 > 1.9 (побайтовое сравнение
// строк дало бы обратный порядок). Короткая версия дополняется нулями.
func CompareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		x, y := 0, 0
		if i < len(pa) {
			x = atoi(pa[i])
		}
		if i < len(pb) {
			y = atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func atoi(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// validRelPath — путь относительно корня пакета: не абсолютный, без выхода
// из каталога (..), без пустых сегментов; длина в пределах MaxNameLen.
func validRelPath(p, field string) error {
	if p == "" {
		return fmt.Errorf("манифест: %s пуст", field)
	}
	if len(p) > MaxNameLen {
		return fmt.Errorf("манифест: %s слишком длинный", field)
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return fmt.Errorf("манифест: %s абсолютный: %q", field, p)
	}
	// Диск Windows (C:) — абсолютный.
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
		return fmt.Errorf("манифест: %s абсолютный (диск): %q", field, p)
	}
	clean := path.Clean(p)
	if clean != p {
		return fmt.Errorf("манифест: %s не нормализован (возможный выход из каталога): %q", field, p)
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("манифест: %s выходит из каталога: %q", field, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("манифест: %s содержит пустой/специальный сегмент: %q", field, p)
		}
		if len(seg) > MaxNameLen {
			return fmt.Errorf("манифест: %s сегмент слишком длинный: %q", field, p)
		}
	}
	return nil
}

func pathDepth(p string) int {
	return len(strings.Split(p, "/"))
}

// validFiles — список файлов: пути безопасны, digest 64 hex, размеры и пределы.
func validFiles(files []FileEntry) error {
	if len(files) == 0 {
		return errors.New("манифест: пустой список файлов")
	}
	if len(files) > MaxFiles {
		return fmt.Errorf("манифест: файлов %d > предел %d", len(files), MaxFiles)
	}
	seen := map[string]bool{}  // точные пути
	lower := map[string]bool{} // регистронезависимые (коллизии Windows)
	var total int64
	for _, f := range files {
		if err := validRelPath(f.Path, "file path"); err != nil {
			return err
		}
		if pathDepth(f.Path) > MaxDepth {
			return fmt.Errorf("манифест: путь глубже %d: %q", MaxDepth, f.Path)
		}
		if seen[f.Path] {
			return fmt.Errorf("манифест: повтор пути %q", f.Path)
		}
		seen[f.Path] = true
		low := strings.ToLower(f.Path)
		if lower[low] {
			return fmt.Errorf("манифест: коллизия пути (регистр) %q", f.Path)
		}
		lower[low] = true
		if len(f.SHA256) != 64 {
			return fmt.Errorf("манифест: sha256 %q не 64 символа", f.Path)
		}
		for i := 0; i < len(f.SHA256); i++ {
			c := f.SHA256[i]
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return fmt.Errorf("манифест: sha256 %q не нижний hex", f.Path)
			}
		}
		if f.Size < 0 {
			return fmt.Errorf("манифест: отрицательный размер %q", f.Path)
		}
		if f.Size > MaxTotalSize-total {
			return fmt.Errorf("манифест: общий объём %d > предел %d", total, MaxTotalSize)
		}
		total += f.Size
	}
	return nil
}

// Canonical — канонические байты манифеста для подписи: детерминированный
// JSON (поля в порядке объявления, без пробелов). одинаковые манифесты →
// одинаковые байты; подпись привязана к этому представлению.
func (m Manifest) Canonical() ([]byte, error) { return json.Marshal(m) }

// Encode — JSON манифеста (детерминированный порядок полей — struct tags).
func (m Manifest) Encode() ([]byte, error) { return json.Marshal(m) }

// Decode — разбор без валидации (для чтения доверенного индекса).
func Decode(raw []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

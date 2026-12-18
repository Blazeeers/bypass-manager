package modules

// Доверенный индекс доступных версий модулей (M04.3): связывает ID, версию,
// платформу, размер и digest манифеста с разрешённым издателем. Подпись —
// ed25519 (стандартная библиотека), формат envelope совпадает с
// internal/update/verify (метаданные + подпись base64). Тестовые ключи
// отделены: ключ — параметр вызова, в коде нет зашитых секретов.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// IndexSchema — версия схемы индекса.
const IndexSchema = 1

// MaxSkewSeconds — предел расхождения времени (как в internal/update/verify).
const MaxSkewSeconds = 24 * 3600

// IndexEntry — запись индекса: модуль, версия, платформа, размер пакета и
// digest манифеста (канонические байты), издатель (keyID разрешённого ключа).
type IndexEntry struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	Size        int64  `json:"size"`
	ManifestSHA string `json:"manifest_sha"`
	Issuer      string `json:"issuer"`
}

// Index — подписанный индекс доступных версий модулей.
type Index struct {
	Schema    int          `json:"schema"`
	Entries   []IndexEntry `json:"entries"`
	Timestamp int64        `json:"timestamp"`
	Nonce     string       `json:"nonce"`
	KeyID     string       `json:"key_id"`
}

// RootSet — доверенный корень индекса: keyID → публичный ключ. Отделён от
// корня обновлений; тестовые ключи генерируются вызывающей стороной.
type RootSet map[string]ed25519.PublicKey

// KeyID — отпечаток публичного ключа (стабильный идентификатор для корня).
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

type indexEnvelope struct {
	Index     Index  `json:"index"`
	Signature string `json:"signature"` // base64 ed25519
}

// SignIndex — канонический JSON индекса + подпись ed25519.
func SignIndex(key ed25519.PrivateKey, idx Index) ([]byte, error) {
	body, err := json.Marshal(idx)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(key, body)
	raw, err := json.Marshal(indexEnvelope{Index: idx, Signature: base64.StdEncoding.EncodeToString(sig)})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// VerifyIndex — проверка индекса: подпись в доверенном корне, схема, срок
// действия, nonce (replay), формат записей, издатель в корне, отсутствие
// дублей (ID+версия+платформа). Возвращает индекс или типизированную причину.
func VerifyIndex(roots RootSet, raw []byte, now int64, lastNonce string) (Index, error) {
	var env indexEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Index{}, fmt.Errorf("индекс: разбор: %w", err)
	}
	idx := env.Index
	if idx.Schema != IndexSchema {
		return Index{}, fmt.Errorf("индекс: неподдерживаемая схема %d", idx.Schema)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil {
		return Index{}, fmt.Errorf("индекс: подпись: не base64")
	}
	pub, ok := roots[idx.KeyID]
	if !ok {
		return Index{}, fmt.Errorf("индекс: ключ %q не в доверенном корне", idx.KeyID)
	}
	body, err := json.Marshal(idx)
	if err != nil {
		return Index{}, fmt.Errorf("индекс: канонизация: %w", err)
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, body, sig) {
		return Index{}, fmt.Errorf("индекс: подпись не верна")
	}
	skew := now - idx.Timestamp
	if skew < 0 {
		skew = -skew
	}
	if skew > MaxSkewSeconds {
		return Index{}, fmt.Errorf("индекс: время не подтверждено (расхождение %dс)", skew)
	}
	if idx.Nonce == "" || idx.Nonce == lastNonce {
		return Index{}, fmt.Errorf("индекс: nonce отсутствует или уже использован (replay)")
	}
	if err := validateEntries(idx.Entries, roots); err != nil {
		return Index{}, err
	}
	return idx, nil
}

// validateEntries — формат записей и издатели: id/version/платформа/digest,
// размер >= 0, издатель в доверенном корне, отсутствие дублей ключа
// (ID+версия+платформа).
func validateEntries(entries []IndexEntry, roots RootSet) error {
	if len(entries) == 0 {
		return fmt.Errorf("индекс: пустой список записей")
	}
	if len(entries) > MaxFiles {
		return fmt.Errorf("индекс: записей %d > предел %d", len(entries), MaxFiles)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if !ValidName(e.ID) {
			return fmt.Errorf("индекс: некорректный id %q", e.ID)
		}
		if !ValidVersion(e.Version) {
			return fmt.Errorf("индекс: некорректная версия %q (модуль %q)", e.Version, e.ID)
		}
		if !ValidOS(e.OS) || !ValidArch(e.Arch) {
			return fmt.Errorf("индекс: неподдерживаемая платформа %q/%q (модуль %q)", e.OS, e.Arch, e.ID)
		}
		if !ValidDigest(e.ManifestSHA) {
			return fmt.Errorf("индекс: digest манифеста %q не 64 нижних hex (модуль %q)", e.ManifestSHA, e.ID)
		}
		if e.Size < 0 {
			return fmt.Errorf("индекс: отрицательный размер (модуль %q)", e.ID)
		}
		if _, ok := roots[e.Issuer]; !ok {
			return fmt.Errorf("индекс: издатель %q не в доверенном корне (модуль %q)", e.Issuer, e.ID)
		}
		key := e.ID + "@" + e.Version + "/" + e.OS + "/" + e.Arch
		if seen[key] {
			return fmt.Errorf("индекс: дубль записи %q", key)
		}
		seen[key] = true
	}
	return nil
}

// ManifestDigest — digest канонических байтов манифеста (для записи индекса).
func ManifestDigest(m Manifest) (string, error) {
	raw, err := m.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// EntryFor — запись индекса для манифеста (издатель — keyID).
func EntryFor(m Manifest, issuer string) IndexEntry {
	return IndexEntry{
		ID: m.ID, Version: m.Version, OS: m.OS, Arch: m.Arch,
		ManifestSHA: mustDigest(m), Issuer: issuer,
	}
}

func mustDigest(m Manifest) string {
	raw, _ := m.Canonical()
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SelectVersion — записи индекса для модуля id на платформе хоста, отсортированные
// по числовому правилу (наибольшая версия последняя). Пустой список — нет
// совместимых версий.
func SelectVersion(idx Index, id, os, arch string) []IndexEntry {
	var out []IndexEntry
	for _, e := range idx.Entries {
		if e.ID == id && e.OS == os && e.Arch == arch {
			out = append(out, e)
		}
	}
	// Сортировка вставками по CompareVersions (детерминизм, малый список).
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && CompareVersions(out[j].Version, out[j-1].Version) < 0; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

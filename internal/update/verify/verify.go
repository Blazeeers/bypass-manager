// Package verify — доверие к обновлению (карточка I02): проверка
// подписанных метаданных (ed25519 — стандартная библиотека), доверенный
// корень, срок действия, ротация, защита от устаревших метаданных и replay,
// проверка каждой полезной нагрузки до распаковки.
//
// Тестовые ключи отделены от производственных: ключ — параметр вызова,
// в коде нет зашитых секретов; тесты генерируют ключи сами.
package verify

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Metadata — подписываемые метаданные релиза.
type Metadata struct {
	Version     string   `json:"version"`
	PayloadHash string   `json:"payload_hash"` // sha256 архива (hex)
	PayloadSize int64    `json:"payload_size"`
	MinAPI      int      `json:"min_api"`
	Timestamp   int64    `json:"timestamp"`
	Nonce       string   `json:"nonce"`
	KeyID       string   `json:"key_id"` // отпечаток публичного ключа (ротация)
	Files       []string `json:"files,omitempty"`
}

// envelope — формат подписанных метаданных.
type envelope struct {
	Metadata  Metadata `json:"metadata"`
	Signature string   `json:"signature"` // base64 ed25519
}

// KeyID — отпечаток публичного ключа (стабильный идентификатор для корня).
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// Sign — канонический JSON метаданных + подпись ed25519.
func Sign(key ed25519.PrivateKey, md Metadata) ([]byte, error) {
	body, err := json.Marshal(md)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(key, body)
	raw, err := json.Marshal(envelope{Metadata: md, Signature: base64.StdEncoding.EncodeToString(sig)})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// RootSet — доверенный корень: keyID → публичный ключ. Ротация: Replace
// (старый ключ остаётся до явного удаления — окно возврата).
type RootSet map[string]ed25519.PublicKey

// Replace — ротация ключа корня.
func (r RootSet) Replace(keyID string, pub ed25519.PublicKey) { r[keyID] = pub }

// Remove — удаление ключа из корня.
func (r RootSet) Remove(keyID string) { delete(r, keyID) }

// MaxSkewSeconds — предел расхождения времени (реакция на неподтверждённое
// время: метаданные слишком старые или из будущего — отказ).
const MaxSkewSeconds = 24 * 3600

// Verify — проверка метаданных: подпись в доверенном корне, срок действия,
// nonce (replay), размер полезной нагрузки, пути без выхода за каталог.
// Возвращает метаданные или типизированную причину отказа.
func Verify(roots RootSet, raw []byte, now int64, lastNonce string, maxPayloadSize int64) (Metadata, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Metadata{}, fmt.Errorf("метаданные: разбор: %w", err)
	}
	md := env.Metadata
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil {
		return Metadata{}, fmt.Errorf("метаданные: подпись: не base64")
	}
	pub, ok := roots[md.KeyID]
	if !ok {
		return Metadata{}, fmt.Errorf("метаданные: ключ %q не в доверенном корне", md.KeyID)
	}
	body, err := json.Marshal(md)
	if err != nil {
		return Metadata{}, fmt.Errorf("метаданные: канонизация: %w", err)
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, body, sig) {
		return Metadata{}, fmt.Errorf("метаданные: подпись не верна")
	}
	skew := now - md.Timestamp
	if skew < 0 {
		skew = -skew
	}
	if skew > MaxSkewSeconds {
		return Metadata{}, fmt.Errorf("метаданные: время не подтверждено (расхождение %dс)", skew)
	}
	if md.Nonce == "" || md.Nonce == lastNonce {
		return Metadata{}, fmt.Errorf("метаданные: nonce отсутствует или уже использован (replay)")
	}
	if md.PayloadSize < 0 || md.PayloadSize > maxPayloadSize {
		return Metadata{}, fmt.Errorf("метаданные: размер нагрузки %d вне лимита %d", md.PayloadSize, maxPayloadSize)
	}
	if err := ValidatePaths(md.Files); err != nil {
		return Metadata{}, err
	}
	return md, nil
}

// ValidatePaths — пути архива: относительные, без «..» и абсолютных префиксов
// (выход за каталог распаковки — отказ до записи).
func ValidatePaths(files []string) error {
	for _, f := range files {
		clean := path.Clean(strings.ReplaceAll(f, "\\", "/"))
		if path.IsAbs(clean) || strings.HasPrefix(f, "/") || clean == ".." ||
			strings.HasPrefix(clean, "../") {
			return fmt.Errorf("метаданные: недопустимый путь %q", f)
		}
	}
	return nil
}

// Checksum — sha256 полезной нагрузки (hex).
func Checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// VerifyPayload — контрольная сумма архива до распаковки (каждая полезная
// нагрузка проверяется до записи вне staging).
func VerifyPayload(expectedHash string, data []byte) error {
	if Checksum(data) != strings.ToLower(expectedHash) {
		return fmt.Errorf("полезная нагрузка: контрольная сумма не совпадает")
	}
	return nil
}

func LocalMetadata(dataDir, metaPath string, now, maxPackageBytes int64) (Metadata, error) {
	rootRaw, err := os.ReadFile(filepath.Join(dataDir, "updates", "root.json"))
	if err != nil {
		return Metadata{}, fmt.Errorf("доверенный корень: %w", err)
	}
	var rootMap map[string]string
	if err := json.Unmarshal(rootRaw, &rootMap); err != nil {
		return Metadata{}, fmt.Errorf("доверенный корень: %w", err)
	}
	roots := RootSet{}
	for keyID, encoded := range rootMap {
		pub, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return Metadata{}, fmt.Errorf("корень: ключ %q: %w", keyID, err)
		}
		roots[keyID] = ed25519.PublicKey(pub)
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return Metadata{}, err
	}
	return Verify(roots, raw, now, "", maxPackageBytes)
}

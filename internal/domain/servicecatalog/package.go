package servicecatalog

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// PackageFormatVersion — версия формата пакета обновления каталога.
// Не путать с Version (версия формата каталога) и catalog_version
// (монотонно растущий номер содержимого каталога у издателя).
const PackageFormatVersion = 1

// DefaultLimits — ограничения проверки пакета по умолчанию.
const (
	DefaultMaxPackageBytes = 256 * 1024
	DefaultMaxGroups       = maxGroups
	DefaultMaxMatcherItems = 8192
)

// ErrorCode — типизированный код отказа проверки пакета.
type ErrorCode string

const (
	CodeBadFormat       ErrorCode = "bad_format"
	CodeTooLarge        ErrorCode = "too_large"
	CodeVersionConflict ErrorCode = "version_conflict"
	CodeDigestMismatch  ErrorCode = "digest_mismatch"
	CodeBadSignature    ErrorCode = "bad_signature"
	CodeUnknownKey      ErrorCode = "unknown_key"
	CodeNoTrustedKey    ErrorCode = "no_trusted_key"
	CodeInvalidCatalog  ErrorCode = "invalid_catalog"
)

// VerifyError — отказ проверки пакета с кодом.
type VerifyError struct {
	Code    ErrorCode
	Message string
}

func (e *VerifyError) Error() string {
	return string(e.Code) + ": " + e.Message
}

// ErrorCodeOf возвращает код отказа; для не-VerifyError — пустую строку.
func ErrorCodeOf(err error) ErrorCode {
	var ve *VerifyError
	if errors.As(err, &ve) {
		return ve.Code
	}
	return ""
}

// IsCode — ошибка имеет данный код отказа.
func IsCode(err error, code ErrorCode) bool {
	return ErrorCodeOf(err) == code
}

// Package — подписанный пакет обновления каталога. Payload — пользовательский
// слой каталога (version, groups, remove) в формате service_catalog v1.
// SHA256 и Signature считаются по каноническому JSON payload (см. CanonicalPayload).
type Package struct {
	FormatVersion  int             `json:"format_version"`
	CatalogVersion int             `json:"catalog_version"`
	Publisher      string          `json:"publisher"`
	Revision       string          `json:"revision"`
	KeyID          string          `json:"key_id"`
	Payload        json.RawMessage `json:"payload"`
	SHA256         string          `json:"sha256"`
	Signature      string          `json:"signature"`
}

// Limits — лимиты проверки пакета (нулевые поля берут значения по умолчанию).
type Limits struct {
	MaxPackageBytes int
	MaxGroups       int
	MaxMatcherItems int
}

// WithDefaults дополняет нулевые поля значениями по умолчанию.
func (l Limits) WithDefaults() Limits {
	if l.MaxPackageBytes <= 0 {
		l.MaxPackageBytes = DefaultMaxPackageBytes
	}
	if l.MaxGroups <= 0 {
		l.MaxGroups = DefaultMaxGroups
	}
	if l.MaxMatcherItems <= 0 {
		l.MaxMatcherItems = DefaultMaxMatcherItems
	}
	return l
}

// VerifyOptions — контекст проверки относительно уже применённого каталога.
type VerifyOptions struct {
	CurrentVersion  int
	CurrentRevision string
	Limits          Limits
	// AllowDowngrade — явный режим отката: версия ниже текущей допустима.
	AllowDowngrade bool
}

// VerifiedPackage — результат успешной проверки пакета.
type VerifiedPackage struct {
	Package          Package
	Catalog          Catalog
	Digest           string
	Payload          map[string]any
	CanonicalPayload []byte
}

// CanonicalPayload возвращает канонический JSON payload (компактный,
// ключи объектов отсортированы, числа без переформатирования). Payload
// обязан быть JSON-объектом без завершающих данных.
func CanonicalPayload(raw json.RawMessage) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "пустой payload"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "payload не JSON: " + err.Error()}
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "лишние данные после payload"}
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "payload должен быть объектом"}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "payload не сериализуется"}
	}
	return out, nil
}

// Sign подписывает payload закрытым ключом ed25519 и возвращает hex sha256
// канонического payload и hex подпись. Ключи не встраиваются: вызывающий
// передаёт свой приватный ключ (тестовый издатель — в тестах).
func Sign(payload any, priv ed25519.PrivateKey) (digestHex, signatureHex string, canonical []byte, err error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", "", nil, errors.New("servicecatalog: некорректный приватный ключ ed25519")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", nil, fmt.Errorf("servicecatalog: payload не сериализуется: %v", err)
	}
	canonical, err = CanonicalPayload(raw)
	if err != nil {
		return "", "", nil, err
	}
	sum := sha256.Sum256(canonical)
	sig := ed25519.Sign(priv, canonical)
	return hex.EncodeToString(sum[:]), hex.EncodeToString(sig), canonical, nil
}

// BuildPackage собирает и подписывает пакет. Никаких встроенных ключей
// и адресов: издатель передаёт ключ явно (в тестах — свой).
func BuildPackage(payload any, catalogVersion int, publisher, revision, keyID string, priv ed25519.PrivateKey) ([]byte, error) {
	digest, sig, canonical, err := Sign(payload, priv)
	if err != nil {
		return nil, err
	}
	pkg := Package{
		FormatVersion:  PackageFormatVersion,
		CatalogVersion: catalogVersion,
		Publisher:      publisher,
		Revision:       revision,
		KeyID:          keyID,
		Payload:        canonical,
		SHA256:         digest,
		Signature:      sig,
	}
	return json.MarshalIndent(pkg, "", "  ")
}

// Verify проверяет пакет при текущей версии каталога без сведений о текущей
// ревизии: равная версия считается идемпотентной. Демон использует
// VerifyWithOptions с текущей ревизией (равная версия с другим содержимым —
// version_conflict).
func Verify(raw []byte, trustedKeys map[string]ed25519.PublicKey, currentVersion int, limits Limits) (*VerifiedPackage, error) {
	return VerifyWithOptions(raw, trustedKeys, VerifyOptions{
		CurrentVersion: currentVersion,
		Limits:         limits,
	})
}

// VerifyWithOptions — полная проверка пакета: размер, строгий разбор,
// формат, версия (downgrade/идемпотентность), sha256, доверенный ключ,
// подпись ed25519, компиляция и валидация каталога, лимиты групп/matchers.
func VerifyWithOptions(raw []byte, trustedKeys map[string]ed25519.PublicKey, opts VerifyOptions) (*VerifiedPackage, error) {
	limits := opts.Limits.WithDefaults()
	if len(raw) == 0 {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "пустой пакет"}
	}
	if len(raw) > limits.MaxPackageBytes {
		return nil, &VerifyError{Code: CodeTooLarge, Message: fmt.Sprintf("пакет %d байт больше лимита %d", len(raw), limits.MaxPackageBytes)}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var pkg Package
	if err := dec.Decode(&pkg); err != nil {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "разбор пакета: " + err.Error()}
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "лишние данные после пакета"}
	}
	if pkg.FormatVersion != PackageFormatVersion {
		return nil, &VerifyError{Code: CodeBadFormat, Message: fmt.Sprintf("неподдерживаемая версия формата пакета %d (ожидается %d)", pkg.FormatVersion, PackageFormatVersion)}
	}
	if pkg.CatalogVersion < 1 {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "catalog_version должен быть положительным целым"}
	}
	if err := validatePackageText("publisher", pkg.Publisher); err != nil {
		return nil, err
	}
	if err := validatePackageText("revision", pkg.Revision); err != nil {
		return nil, err
	}
	if !validKeyID(pkg.KeyID) {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "некорректный key_id"}
	}
	if pkg.CatalogVersion < opts.CurrentVersion && !opts.AllowDowngrade {
		return nil, &VerifyError{Code: CodeVersionConflict, Message: fmt.Sprintf("версия каталога %d ниже текущей %d (downgrade запрещён)", pkg.CatalogVersion, opts.CurrentVersion)}
	}
	canonical, err := CanonicalPayload(pkg.Payload)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canonical)
	digest := hex.EncodeToString(sum[:])
	if !validHex(pkg.SHA256, 64) {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "sha256 должен быть 64 hex-символа"}
	}
	if !strings.EqualFold(pkg.SHA256, digest) {
		return nil, &VerifyError{Code: CodeDigestMismatch, Message: "sha256 не совпадает с каноническим payload"}
	}
	if len(trustedKeys) == 0 {
		return nil, &VerifyError{Code: CodeNoTrustedKey, Message: "нет доверенного ключа: список ключей пуст"}
	}
	pub, ok := trustedKeys[pkg.KeyID]
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, &VerifyError{Code: CodeUnknownKey, Message: fmt.Sprintf("ключ %q не найден среди доверенных", pkg.KeyID)}
	}
	if !validHex(pkg.Signature, 128) {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "signature должен быть 128 hex-символов"}
	}
	sig, _ := hex.DecodeString(pkg.Signature)
	if !ed25519.Verify(pub, canonical, sig) {
		return nil, &VerifyError{Code: CodeBadSignature, Message: "подпись ed25519 недействительна"}
	}
	// Каталог собирается и валидируется после проверки подписи: до этого
	// недоверенные данные не должны влиять даже на сообщения валидатора.
	pdec := json.NewDecoder(bytes.NewReader(canonical))
	pdec.UseNumber()
	var payloadMap map[string]any
	if err := pdec.Decode(&payloadMap); err != nil {
		return nil, &VerifyError{Code: CodeBadFormat, Message: "payload не объект"}
	}
	cat, err := Compile(payloadMap)
	if err != nil {
		return nil, &VerifyError{Code: CodeInvalidCatalog, Message: err.Error()}
	}
	if len(cat.Groups) > limits.MaxGroups {
		return nil, &VerifyError{Code: CodeTooLarge, Message: fmt.Sprintf("групп %d больше лимита %d", len(cat.Groups), limits.MaxGroups)}
	}
	if n := catalogMatcherCount(cat); n > limits.MaxMatcherItems {
		return nil, &VerifyError{Code: CodeTooLarge, Message: fmt.Sprintf("matchers %d больше лимита %d", n, limits.MaxMatcherItems)}
	}
	if pkg.CatalogVersion == opts.CurrentVersion && !opts.AllowDowngrade && opts.CurrentRevision != "" && cat.Revision != opts.CurrentRevision {
		return nil, &VerifyError{Code: CodeVersionConflict, Message: fmt.Sprintf("версия каталога %d уже применена с другим содержимым", pkg.CatalogVersion)}
	}
	return &VerifiedPackage{
		Package:          pkg,
		Catalog:          cat,
		Digest:           digest,
		Payload:          payloadMap,
		CanonicalPayload: canonical,
	}, nil
}

func catalogMatcherCount(cat Catalog) int {
	total := 0
	for i := range cat.Groups {
		total += matcherCount(&cat.Groups[i].Matchers)
	}
	return total
}

func validatePackageText(field, v string) *VerifyError {
	if v == "" || len(v) > 128 || hasControl(v) || strings.TrimSpace(v) != v {
		return &VerifyError{Code: CodeBadFormat, Message: "некорректное поле " + field}
	}
	return nil
}

func validKeyID(s string) bool {
	if s == "" || len(s) > maxIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			continue
		}
		return false
	}
	return true
}

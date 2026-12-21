package servicecatalog

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
)

// testPublisher — тестовый издатель: ключи генерируются в процессе, в
// production-код не попадают. Возвращает пакет и карту доверенных ключей.
func testPublisher(t *testing.T, keyID string) (ed25519.PrivateKey, map[string]ed25519.PublicKey) {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i*7 + 3)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return priv, map[string]ed25519.PublicKey{keyID: pub}
}

func validLayer() map[string]any {
	return map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":            "partner_stream",
				"name":          "Partner Stream",
				"class":         "stream",
				"matchers":      map[string]any{"domains": []any{"media.partner.example"}},
				"ordered_paths": []any{"vpn"},
			},
		},
	}
}

func mustBuild(t *testing.T, payload any, version int, keyID string, priv ed25519.PrivateKey) []byte {
	t.Helper()
	raw, err := BuildPackage(payload, version, "test-publisher", "rev-1", keyID, priv)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPackageVerifyValid(t *testing.T) {
	priv, keys := testPublisher(t, "test-key-1")
	raw := mustBuild(t, validLayer(), 2, "test-key-1", priv)
	got, err := VerifyWithOptions(raw, keys, VerifyOptions{CurrentVersion: 1, CurrentRevision: Builtin().Revision})
	if err != nil {
		t.Fatal(err)
	}
	if got.Package.CatalogVersion != 2 || got.Package.Publisher != "test-publisher" || got.Package.Revision != "rev-1" {
		t.Errorf("package = %+v", got.Package)
	}
	if !got.Catalog.HasGroup("partner_stream") {
		t.Errorf("в каталоге нет новой группы: %+v", got.Catalog.Groups)
	}
	if got.Catalog.Revision == "" || got.Digest == "" {
		t.Errorf("пустые revision/digest: %q %q", got.Catalog.Revision, got.Digest)
	}
}

func TestPackageVerifyIdempotent(t *testing.T) {
	priv, keys := testPublisher(t, "test-key-1")
	raw := mustBuild(t, validLayer(), 2, "test-key-1", priv)
	first, err := Verify(raw, keys, 1, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	// Та же версия и то же содержимое — идемпотентно.
	if _, err := VerifyWithOptions(raw, keys, VerifyOptions{CurrentVersion: 2, CurrentRevision: first.Catalog.Revision}); err != nil {
		t.Errorf("та же версия и содержимое: %v", err)
	}
	// Та же версия, другое содержимое — конфликт.
	other := validLayer()
	other["groups"].([]any)[0].(map[string]any)["name"] = "Other"
	rawOther := mustBuild(t, other, 2, "test-key-1", priv)
	if _, err := VerifyWithOptions(rawOther, keys, VerifyOptions{CurrentVersion: 2, CurrentRevision: first.Catalog.Revision}); !IsCode(err, CodeVersionConflict) {
		t.Errorf("та же версия с другим содержимым: %v", err)
	}
}

func TestPackageVerifyRejects(t *testing.T) {
	priv, keys := testPublisher(t, "test-key-1")
	good := mustBuild(t, validLayer(), 2, "test-key-1", priv)

	t.Run("подделанный payload", func(t *testing.T) {
		var pkg Package
		if err := json.Unmarshal(good, &pkg); err != nil {
			t.Fatal(err)
		}
		pkg.Payload = json.RawMessage(strings.Replace(string(pkg.Payload), "media.partner.example", "evil.partner.example", 1))
		raw, _ := json.Marshal(pkg)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeDigestMismatch) {
			t.Errorf("ошибка = %v, хотим digest_mismatch", err)
		}
	})

	t.Run("подделанная подпись", func(t *testing.T) {
		var pkg Package
		if err := json.Unmarshal(good, &pkg); err != nil {
			t.Fatal(err)
		}
		sig := []byte(pkg.Signature)
		if sig[0] == '0' {
			sig[0] = '1'
		} else {
			sig[0] = '0'
		}
		pkg.Signature = string(sig)
		raw, _ := json.Marshal(pkg)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeBadSignature) {
			t.Errorf("ошибка = %v, хотим bad_signature", err)
		}
	})

	t.Run("чужой key_id", func(t *testing.T) {
		raw := mustBuild(t, validLayer(), 2, "unknown-key", priv)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeUnknownKey) {
			t.Errorf("ошибка = %v, хотим unknown_key", err)
		}
	})

	t.Run("чужой приватный ключ с тем же key_id", func(t *testing.T) {
		otherPriv, _ := testPublisher(t, "test-key-1")
		// Другой seed: подменяем первый байт приватного ключа.
		bad := ed25519.NewKeyFromSeed(bytesRepeat(otherPriv.Seed(), 0xff))
		raw := mustBuild(t, validLayer(), 2, "test-key-1", bad)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeBadSignature) {
			t.Errorf("ошибка = %v, хотим bad_signature", err)
		}
	})

	t.Run("пустой список ключей", func(t *testing.T) {
		if _, err := Verify(good, nil, 1, Limits{}); !IsCode(err, CodeNoTrustedKey) {
			t.Errorf("ошибка = %v, хотим no_trusted_key", err)
		}
		if _, err := Verify(good, map[string]ed25519.PublicKey{}, 1, Limits{}); !IsCode(err, CodeNoTrustedKey) {
			t.Errorf("ошибка = %v, хотим no_trusted_key", err)
		}
	})

	t.Run("пакет больше лимита", func(t *testing.T) {
		if _, err := Verify(good, keys, 1, Limits{MaxPackageBytes: 10}); !IsCode(err, CodeTooLarge) {
			t.Errorf("ошибка = %v, хотим too_large", err)
		}
	})

	t.Run("слишком много групп по лимиту", func(t *testing.T) {
		if _, err := Verify(good, keys, 1, Limits{MaxGroups: 2}); !IsCode(err, CodeTooLarge) {
			t.Errorf("ошибка = %v, хотим too_large", err)
		}
	})

	t.Run("версия ниже текущей", func(t *testing.T) {
		if _, err := Verify(good, keys, 3, Limits{}); !IsCode(err, CodeVersionConflict) {
			t.Errorf("ошибка = %v, хотим version_conflict", err)
		}
		// Явный режим отката разрешает понижение.
		if _, err := VerifyWithOptions(good, keys, VerifyOptions{CurrentVersion: 3, AllowDowngrade: true}); err != nil {
			t.Errorf("AllowDowngrade: %v", err)
		}
	})

	t.Run("неизвестное поле пакета", func(t *testing.T) {
		var obj map[string]any
		if err := json.Unmarshal(good, &obj); err != nil {
			t.Fatal(err)
		}
		obj["source_url"] = "http://example.invalid/pkg"
		raw, _ := json.Marshal(obj)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeBadFormat) {
			t.Errorf("ошибка = %v, хотим bad_format", err)
		}
	})

	t.Run("неподдерживаемая версия формата", func(t *testing.T) {
		var obj map[string]any
		_ = json.Unmarshal(good, &obj)
		obj["format_version"] = 2
		raw, _ := json.Marshal(obj)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeBadFormat) {
			t.Errorf("ошибка = %v, хотим bad_format", err)
		}
	})

	t.Run("невалидный каталог в подписанном пакете", func(t *testing.T) {
		bad := map[string]any{
			"version": 1,
			"groups": []any{map[string]any{
				"id":            "evil",
				"matchers":      map[string]any{"domains": []any{"evil.example"}},
				"ordered_paths": []any{"shell"},
			}},
		}
		raw := mustBuild(t, bad, 2, "test-key-1", priv)
		if _, err := Verify(raw, keys, 1, Limits{}); !IsCode(err, CodeInvalidCatalog) {
			t.Errorf("ошибка = %v, хотим invalid_catalog", err)
		}
	})

	t.Run("мусор вместо JSON", func(t *testing.T) {
		if _, err := Verify([]byte("{not json"), keys, 1, Limits{}); !IsCode(err, CodeBadFormat) {
			t.Errorf("ошибка = %v, хотим bad_format", err)
		}
	})
}

func bytesRepeat(seed []byte, fill byte) []byte {
	out := make([]byte, len(seed))
	copy(out, seed)
	if len(out) > 0 {
		out[0] = fill
	}
	return out
}

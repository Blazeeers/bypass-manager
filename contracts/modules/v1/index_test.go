package modules

// Тесты доверенного индекса (M04.3): подпись ed25519, доверенный корень,
// издатель, replay, схема, формат записей, дубли. Тестовые ключи генерируются
// здесь (в коде нет зашитых секретов).

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"
)

func testRoot(t *testing.T) (RootSet, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return RootSet{KeyID(pub): pub}, priv
}

func validIndex(t *testing.T, issuer string) Index {
	t.Helper()
	return Index{
		Schema: IndexSchema,
		Entries: []IndexEntry{
			{ID: "diagnostics", Version: "1.0.0", OS: "linux", Arch: "amd64", Size: 100, ManifestSHA: validDigest(), Issuer: issuer},
			{ID: "diagnostics", Version: "1.1.0", OS: "linux", Arch: "amd64", Size: 120, ManifestSHA: validDigest(), Issuer: issuer},
		},
		Timestamp: time.Now().Unix(),
		Nonce:     "nonce-1",
		KeyID:     issuer,
	}
}

func validDigest() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	return hexOf(b)
}

func hexOf(b []byte) string {
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, hexDigits[c>>4], hexDigits[c&0xf])
	}
	return string(out)
}

func TestVerifyIndexValid(t *testing.T) {
	roots, priv := testRoot(t)
	idx := validIndex(t, KeyID(priv.Public().(ed25519.PublicKey)))
	raw, err := SignIndex(priv, idx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyIndex(roots, raw, time.Now().Unix(), "")
	if err != nil {
		t.Fatalf("валидный индекс отклонён: %v", err)
	}
	if len(got.Entries) != 2 {
		t.Errorf("записей = %d, хотим 2", len(got.Entries))
	}
}

func TestVerifyIndexUnknownIssuer(t *testing.T) {
	roots, priv := testRoot(t)
	// Издатель — ключ, которого нет в корне.
	_, other := testRoot(t)
	idx := validIndex(t, KeyID(other.Public().(ed25519.PublicKey)))
	raw, _ := SignIndex(priv, idx)
	if _, err := VerifyIndex(roots, raw, time.Now().Unix(), ""); err == nil {
		t.Error("неизвестный издатель должен отклоняться")
	}
}

func TestVerifyIndexBadSignature(t *testing.T) {
	roots, priv := testRoot(t)
	idx := validIndex(t, KeyID(priv.Public().(ed25519.PublicKey)))
	raw, _ := SignIndex(priv, idx)
	// Повреждение подписи.
	var env map[string]any
	json.Unmarshal(raw, &env)
	env["signature"] = "aGVsbG8=" // валидный base64, но не та подпись
	corrupt, _ := json.Marshal(env)
	if _, err := VerifyIndex(roots, corrupt, time.Now().Unix(), ""); err == nil {
		t.Error("повреждённая подпись должна отклоняться")
	}
}

func TestVerifyIndexBadSchema(t *testing.T) {
	roots, priv := testRoot(t)
	idx := validIndex(t, KeyID(priv.Public().(ed25519.PublicKey)))
	idx.Schema = 99
	raw, _ := SignIndex(priv, idx)
	if _, err := VerifyIndex(roots, raw, time.Now().Unix(), ""); err == nil {
		t.Error("неподдерживаемая схема должна отклоняться")
	}
}

func TestVerifyIndexReplay(t *testing.T) {
	roots, priv := testRoot(t)
	idx := validIndex(t, KeyID(priv.Public().(ed25519.PublicKey)))
	raw, _ := SignIndex(priv, idx)
	now := time.Now().Unix()
	// Первый прогон успешен.
	if _, err := VerifyIndex(roots, raw, now, ""); err != nil {
		t.Fatal(err)
	}
	// Повтор с тем же nonce — отказ.
	if _, err := VerifyIndex(roots, raw, now, idx.Nonce); err == nil {
		t.Error("replay (тот же nonce) должен отклоняться")
	}
}

func TestVerifyIndexSkew(t *testing.T) {
	roots, priv := testRoot(t)
	idx := validIndex(t, KeyID(priv.Public().(ed25519.PublicKey)))
	idx.Timestamp = time.Now().Add(-48 * time.Hour).Unix()
	raw, _ := SignIndex(priv, idx)
	if _, err := VerifyIndex(roots, raw, time.Now().Unix(), ""); err == nil {
		t.Error("сильное расхождение времени должно отклоняться")
	}
}

func TestVerifyIndexBadEntries(t *testing.T) {
	roots, priv := testRoot(t)
	issuer := KeyID(priv.Public().(ed25519.PublicKey))
	cases := []IndexEntry{
		{ID: "Bad_ID", Version: "1.0.0", OS: "linux", Arch: "amd64", Size: 1, ManifestSHA: validDigest(), Issuer: issuer},
		{ID: "m", Version: "1.0", OS: "linux", Arch: "amd64", Size: 1, ManifestSHA: validDigest(), Issuer: issuer},
		{ID: "m", Version: "1.0.0", OS: "plan9", Arch: "amd64", Size: 1, ManifestSHA: validDigest(), Issuer: issuer},
		{ID: "m", Version: "1.0.0", OS: "linux", Arch: "amd64", Size: 1, ManifestSHA: "short", Issuer: issuer},
		{ID: "m", Version: "1.0.0", OS: "linux", Arch: "amd64", Size: -1, ManifestSHA: validDigest(), Issuer: issuer},
	}
	for _, e := range cases {
		idx := Index{Schema: IndexSchema, Entries: []IndexEntry{e}, Timestamp: time.Now().Unix(), Nonce: "n", KeyID: issuer}
		raw, _ := SignIndex(priv, idx)
		if _, err := VerifyIndex(roots, raw, time.Now().Unix(), ""); err == nil {
			t.Errorf("запись %+v должна отклоняться", e)
		}
	}
}

func TestVerifyIndexDuplicate(t *testing.T) {
	roots, priv := testRoot(t)
	issuer := KeyID(priv.Public().(ed25519.PublicKey))
	dup := IndexEntry{ID: "m", Version: "1.0.0", OS: "linux", Arch: "amd64", Size: 1, ManifestSHA: validDigest(), Issuer: issuer}
	idx := Index{Schema: IndexSchema, Entries: []IndexEntry{dup, dup}, Timestamp: time.Now().Unix(), Nonce: "n", KeyID: issuer}
	raw, _ := SignIndex(priv, idx)
	if _, err := VerifyIndex(roots, raw, time.Now().Unix(), ""); err == nil {
		t.Error("дубль записи должен отклоняться")
	}
}

func TestManifestDigestAndSelect(t *testing.T) {
	m, err := Parse([]byte(validRaw))
	if err != nil {
		t.Fatal(err)
	}
	d1, err := ManifestDigest(m)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidDigest(d1) {
		t.Errorf("digest манифеста невалиден: %q", d1)
	}
	// Детерминизм: тот же манифест → тот же digest.
	m2, _ := Parse([]byte(validRaw))
	d2, _ := ManifestDigest(m2)
	if d1 != d2 {
		t.Error("digest манифеста недетерминирован")
	}
	// SelectVersion: сортировка по числовому правилу.
	idx := Index{Entries: []IndexEntry{
		{ID: "m", Version: "1.9.0", OS: "linux", Arch: "amd64"},
		{ID: "m", Version: "1.10.0", OS: "linux", Arch: "amd64"},
		{ID: "m", Version: "1.2.0", OS: "windows", Arch: "amd64"},
	}}
	sel := SelectVersion(idx, "m", "linux", "amd64")
	if len(sel) != 2 || sel[0].Version != "1.9.0" || sel[1].Version != "1.10.0" {
		t.Errorf("SelectVersion = %+v, хотим [1.9.0 1.10.0] (числовое)", sel)
	}
}

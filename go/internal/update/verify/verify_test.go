package verify

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"testing"
)

func testRoot(t *testing.T) (RootSet, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	roots := RootSet{}
	roots.Replace(KeyID(pub), pub)
	return roots, priv
}

func testMeta() Metadata {
	return Metadata{
		Version: "2.0.0", PayloadHash: "ab12", PayloadSize: 1024,
		MinAPI: 1, Timestamp: 1000, Nonce: "n-1", KeyID: "set",
		Files: []string{"bin/app.exe", "data/config.json"},
	}
}

func TestVerifyHappy(t *testing.T) {
	roots, priv := testRoot(t)
	md := testMeta()
	md.KeyID = KeyID(priv.Public().(ed25519.PublicKey))
	raw, err := Sign(priv, md)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(roots, raw, 1000+60, "n-0", 4096)
	if err != nil {
		t.Fatalf("валидные метаданные отвергнуты: %v", err)
	}
	if got.Version != "2.0.0" || got.PayloadSize != 1024 {
		t.Errorf("метаданные: %+v", got)
	}
}

func TestVerifyRejections(t *testing.T) {
	roots, priv := testRoot(t)
	keyID := KeyID(priv.Public().(ed25519.PublicKey))
	sign := func(md Metadata) []byte {
		md.KeyID = keyID
		raw, err := Sign(priv, md)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	cases := []struct {
		name  string
		md    Metadata
		now   int64
		seen  string
		limit int64
	}{
		{"время слишком старое", testMeta(), 1000 + MaxSkewSeconds + 1, "n-0", 4096},
		{"время из будущего", testMeta(), 1000 - MaxSkewSeconds - 1, "n-0", 4096},
		{"nonce повтор", testMeta(), 1000, "n-1", 4096},
		{"nonce пуст", func() Metadata { m := testMeta(); m.Nonce = ""; return m }(), 1000, "n-0", 4096},
		{"размер вне лимита", func() Metadata { m := testMeta(); m.PayloadSize = 100000; return m }(), 1000, "n-0", 4096},
		{"путь с ..", func() Metadata { m := testMeta(); m.Files = []string{"../evil"}; return m }(), 1000, "n-0", 4096},
		{"абсолютный путь", func() Metadata { m := testMeta(); m.Files = []string{"/etc/passwd"}; return m }(), 1000, "n-0", 4096},
	}
	for _, c := range cases {
		if _, err := Verify(roots, sign(c.md), c.now, c.seen, c.limit); err == nil {
			t.Errorf("%s: ожидался отказ", c.name)
		}
	}
	// Чужой ключ — не в корне.
	otherPub, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	foreign := testMeta()
	foreign.KeyID = KeyID(otherPub)
	foreignRaw, _ := Sign(otherPriv, foreign)
	if _, err := Verify(roots, foreignRaw, 1000, "n-0", 4096); err == nil {
		t.Error("чужой ключ должен отвергаться")
	}
	// Подделанная подпись: валидный base64, но не подпись к этим данным.
	fakeSig := base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	forged := testMeta()
	forged.KeyID = keyID
	raw2, err := json.Marshal(envelope{Metadata: forged, Signature: fakeSig})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(roots, raw2, 1000, "n-0", 4096); err == nil {
		t.Error("подделанная подпись должна отвергаться")
	}
}

func TestRotation(t *testing.T) {
	roots, oldPriv := testRoot(t)
	newPub, newPriv, _ := ed25519.GenerateKey(rand.Reader)
	// Старый ключ работает.
	md := testMeta()
	md.KeyID = KeyID(oldPriv.Public().(ed25519.PublicKey))
	raw, _ := Sign(oldPriv, md)
	if _, err := Verify(roots, raw, 1000, "n-0", 4096); err != nil {
		t.Fatalf("старый ключ: %v", err)
	}
	// Ротация: новый ключ добавлен, старый удалён — старый отказ.
	roots.Replace(KeyID(newPub), newPub)
	roots.Remove(KeyID(oldPriv.Public().(ed25519.PublicKey)))
	if _, err := Verify(roots, raw, 1000, "n-0", 4096); err == nil {
		t.Error("удалённый ключ должен отвергаться")
	}
	md.KeyID = KeyID(newPub)
	raw, _ = Sign(newPriv, md)
	if _, err := Verify(roots, raw, 1000, "n-0", 4096); err != nil {
		t.Errorf("новый ключ после ротации: %v", err)
	}
}

func TestPayloadChecksum(t *testing.T) {
	data := []byte("payload")
	if err := VerifyPayload(Checksum(data), data); err != nil {
		t.Errorf("валидный архив: %v", err)
	}
	if err := VerifyPayload("0000", data); err == nil {
		t.Error("подмена файла должна отвергаться по контрольной сумме")
	}
}

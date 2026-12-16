package packaging

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/update/verify"
)

// qr11Chain — тестовая цепочка ключей (QR11): ключи генерируются в тесте,
// рабочий ключ владельца не используется.
func qr11Chain(t *testing.T) (verify.RootSet, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	roots := verify.RootSet{}
	roots.Replace(verify.KeyID(pub), pub)
	return roots, priv
}

func qr11Files() map[string][]byte {
	return map[string][]byte{
		"bin/bypass-manager": []byte("core-binary-A"),
		"data/defaults.json": []byte(`{"schema":1}`),
	}
}

func qr11Write(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for path, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPackageAInstallCRejectQR11 — QR11: пакет A (подписан тестовым ключом,
// верная платформа, верный хэш) устанавливается в пустой каталог; пакет C
// (чужая платформа / недоверенная подпись) отвергается без изменения A.
func TestPackageAInstallCRejectQR11(t *testing.T) {
	roots, priv := qr11Chain(t)
	keyID := verify.KeyID(priv.Public().(ed25519.PublicKey))
	now := time.Now().Unix()
	files := qr11Files()

	// Пакет A: манифест верной платформы, подписанные метаданные.
	mA := BuildManifest(runtime.GOOS, runtime.GOARCH, "1.0.0", "build-a", []int{1}, []int{1}, files)
	if err := CheckPlatform(mA); err != nil {
		t.Fatalf("платформа A: %v", err)
	}
	mdA := verify.Metadata{
		Version: "1.0.0", PayloadHash: verify.Checksum([]byte("core-binary-A")),
		PayloadSize: int64(len(files["bin/bypass-manager"])), MinAPI: 1,
		Timestamp: now, Nonce: "qr11-a", KeyID: keyID,
		Files: []string{"bin/bypass-manager", "data/defaults.json"},
	}
	rawA, err := verify.Sign(priv, mdA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verify.Verify(roots, rawA, now+1, "qr11-prev", 1<<20); err != nil {
		t.Fatalf("метаданные A не доверены: %v", err)
	}

	// Установка A в пустой каталог: файлы в pkg/, манифест рядом (состав
	// точен — манифест не входит в проверяемый каталог).
	installDir := t.TempDir()
	pkgDir := filepath.Join(installDir, "pkg")
	qr11Write(t, pkgDir, files)
	rawManifest, err := mA.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "manifest.json"), rawManifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateManifest(mA, pkgDir); err != nil {
		t.Fatalf("состав A: %v", err)
	}
	snapshotA, err := os.ReadFile(filepath.Join(pkgDir, "bin", "bypass-manager"))
	if err != nil {
		t.Fatal(err)
	}

	// Пакет C: чужая платформа — отвергается до записи (A не меняется).
	mC := BuildManifest("plan9", runtime.GOARCH, "9.9.9", "build-c", []int{1}, []int{1}, files)
	if err := CheckPlatform(mC); err == nil {
		t.Fatal("пакет чужой платформы должен отвергаться")
	}

	// Пакет C: недоверенная подпись (чужой ключ) — отвергается верификацией.
	otherPub, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	mdC := mdA
	mdC.KeyID = verify.KeyID(otherPub)
	mdC.Nonce = "qr11-c"
	rawC, _ := verify.Sign(otherPriv, mdC)
	if _, err := verify.Verify(roots, rawC, now+1, "qr11-prev", 1<<20); err == nil {
		t.Fatal("пакет с чужим ключом должен отвергаться")
	}

	// Пакет C: просроченные метаданные — отвергаются (срок действия).
	mdExpired := mdA
	mdExpired.Timestamp = now - verify.MaxSkewSeconds - 10
	mdExpired.Nonce = "qr11-exp"
	rawExpired, _ := verify.Sign(priv, mdExpired)
	if _, err := verify.Verify(roots, rawExpired, now+1, "qr11-prev", 1<<20); err == nil {
		t.Fatal("просроченный пакет должен отвергаться")
	}

	// A не изменился после отказов C.
	after, err := os.ReadFile(filepath.Join(pkgDir, "bin", "bypass-manager"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(snapshotA) {
		t.Fatal("отказ пакета C изменил установленный пакет A")
	}
}

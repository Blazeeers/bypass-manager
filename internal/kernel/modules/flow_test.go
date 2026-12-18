package modules

// Тесты проверенного плана (M04.4/M04.5): доверенный индекс + сверка digest +
// решатель. Негативный контроль: подмена digest, отсутствующий манифест,
// недоверенный индекс, несовместимая платформа.

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

var flowHost = Host{OS: "linux", Arch: "amd64", HostAPI: 1}

func flowManifest(t *testing.T, id, version string, provides, requires []string) mod.Manifest {
	t.Helper()
	m := mod.Manifest{
		Schema: 1, ID: id, Version: version, Kind: mod.KindService,
		OS: "linux", Arch: "amd64", HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + id,
		Provides: provides, Requires: requires,
		Files: []mod.FileEntry{{Path: "bin/" + id, SHA256: repeatHex(64), Size: 1}},
	}
	return m
}

func repeatHex(n int) string {
	out := make([]byte, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, "0123456789abcdef"[i%16])
	}
	return string(out)
}

func flowRoot(t *testing.T) (mod.RootSet, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return mod.RootSet{mod.KeyID(pub): pub}, priv
}

// indexFor — индекс с записями для манифестов (digest = ManifestDigest).
func indexFor(t *testing.T, issuer string, manifests ...mod.Manifest) mod.Index {
	t.Helper()
	idx := mod.Index{Schema: mod.IndexSchema, Timestamp: time.Now().Unix(), Nonce: "n", KeyID: issuer}
	for _, m := range manifests {
		digest, err := mod.ManifestDigest(m)
		if err != nil {
			t.Fatal(err)
		}
		idx.Entries = append(idx.Entries, mod.IndexEntry{
			ID: m.ID, Version: m.Version, OS: m.OS, Arch: m.Arch,
			Size: 1, ManifestSHA: digest, Issuer: issuer,
		})
	}
	return idx
}

func TestPlanFromIndexValid(t *testing.T) {
	roots, priv := flowRoot(t)
	issuer := mod.KeyID(priv.Public().(ed25519.PublicKey))
	a := flowManifest(t, "a", "1.0.0", []string{"a.feat"}, nil)
	b := flowManifest(t, "b", "1.0.0", []string{"b.feat"}, []string{"a.feat"})
	idx := indexFor(t, issuer, a, b)
	raw, err := mod.SignIndex(priv, idx)
	if err != nil {
		t.Fatal(err)
	}
	fetched := map[string][]mod.Manifest{"a": {a}, "b": {b}}
	plan, err := PlanFromIndex(roots, raw, time.Now().Unix(), fetched, []Want{{ID: "b"}}, flowHost)
	if err != nil {
		t.Fatal(err)
	}
	// Зависимость b→a: a раньше b.
	if len(plan.StartOrder) != 2 || plan.StartOrder[0].ID != "a" || plan.StartOrder[1].ID != "b" {
		t.Errorf("порядок = %v, хотим [a b]", plan.StartOrder)
	}
}

func TestPlanFromIndexDigestMismatch(t *testing.T) {
	roots, priv := flowRoot(t)
	issuer := mod.KeyID(priv.Public().(ed25519.PublicKey))
	a := flowManifest(t, "a", "1.0.0", nil, nil)
	idx := indexFor(t, issuer, a)
	raw, _ := mod.SignIndex(priv, idx)
	// Подменённый манифест (другой content) — digest не совпадёт с индексом.
	tampered := a
	tampered.Entry = "bin/other"
	fetched := map[string][]mod.Manifest{"a": {tampered}}
	if _, err := PlanFromIndex(roots, raw, time.Now().Unix(), fetched, []Want{{ID: "a"}}, flowHost); err == nil {
		t.Error("подмена манифеста (digest) должна отклоняться")
	}
}

func TestPlanFromIndexMissingManifest(t *testing.T) {
	roots, priv := flowRoot(t)
	issuer := mod.KeyID(priv.Public().(ed25519.PublicKey))
	a := flowManifest(t, "a", "1.0.0", nil, nil)
	idx := indexFor(t, issuer, a)
	raw, _ := mod.SignIndex(priv, idx)
	// Манифест не предоставлен.
	if _, err := PlanFromIndex(roots, raw, time.Now().Unix(), map[string][]mod.Manifest{}, []Want{{ID: "a"}}, flowHost); err == nil {
		t.Error("отсутствующий манифест должен отклоняться")
	}
}

func TestPlanFromIndexUntrusted(t *testing.T) {
	_, priv := flowRoot(t)
	issuer := mod.KeyID(priv.Public().(ed25519.PublicKey))
	a := flowManifest(t, "a", "1.0.0", nil, nil)
	idx := indexFor(t, issuer, a)
	raw, _ := mod.SignIndex(priv, idx)
	// Другой доверенный корень (не тот ключ).
	otherRoots, _ := flowRoot(t)
	fetched := map[string][]mod.Manifest{"a": {a}}
	if _, err := PlanFromIndex(otherRoots, raw, time.Now().Unix(), fetched, []Want{{ID: "a"}}, flowHost); err == nil {
		t.Error("недоверенный индекс должен отклоняться")
	}
}

func TestCatalogFromIndexPlatformFilter(t *testing.T) {
	_, priv := flowRoot(t)
	issuer := mod.KeyID(priv.Public().(ed25519.PublicKey))
	a := flowManifest(t, "a", "1.0.0", nil, nil)
	idx := indexFor(t, issuer, a)
	fetched := map[string][]mod.Manifest{"a": {a}}
	// Хост с другой ОС — нет совместимых записей.
	otherHost := Host{OS: "windows", Arch: "amd64", HostAPI: 1}
	if _, err := CatalogFromIndex(idx, fetched, otherHost); err == nil {
		t.Error("несовместимая платформа должна отклоняться")
	}
	// Совместимый хост — каталог собран.
	cat, err := CatalogFromIndex(idx, fetched, flowHost)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat["a"]) != 1 {
		t.Errorf("каталог = %v, хотим 1 манифест", cat)
	}
}

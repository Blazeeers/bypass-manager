package main

import (
	"encoding/base64"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImport(t *testing.T) {
	const link = "trojan://PRIVATE_MARKER@example.org:443#unknown"
	var out strings.Builder
	dir := filepath.Join(t.TempDir(), "candidate")
	args := []string{"-out", dir, "-probe", "https://example.net"}
	if run(nil, strings.NewReader(link), &out) != nil || run(args, strings.NewReader(base64.StdEncoding.EncodeToString([]byte(link))), &out) != nil {
		t.Fatal("valid input rejected")
	}
	if run(args, strings.NewReader(link), &out) == nil || run(nil, strings.NewReader(link+"\ninvalid"), &out) == nil {
		t.Fatal("unsafe update")
	}
	b, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Remark («unknown») теперь намеренно попадает в имя каталога (ТЗ Go-1,
	// правило 4); учётные данные и адрес хоста не должны просачиваться.
	for _, marker := range []string{"PRIVATE_MARKER", "example.org"} {
		if strings.Contains(string(b)+out.String(), marker) {
			t.Fatal("private output")
		}
	}
}
func TestImportFrom(t *testing.T) {
	const link = "trojan://PRIVATE_MARKER@example.org:443#unknown"
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "a")
	dirB := filepath.Join(tmp, "b")
	dirC := filepath.Join(tmp, "c")
	var out strings.Builder
	if run([]string{"-out", dirA, "-probe", "https://example.net"}, strings.NewReader(link), &out) != nil {
		t.Fatal("first write failed")
	}
	if run([]string{"-from", dirA, "-out", dirB, "-probe", "https://example.net"}, strings.NewReader(link), &out) != nil {
		t.Fatal("repeat merge rejected")
	}
	a, err := os.ReadFile(filepath.Join(dirA, "nodes.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dirB, "nodes.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("repeat merge changed the set")
	}
	other := "trojan://SECOND_MARKER@example.org:8443#second"
	if run([]string{"-from", dirA, "-out", dirC, "-probe", "https://example.net"}, strings.NewReader(other), &out) != nil {
		t.Fatal("add to base failed")
	}
	c, err := os.ReadFile(filepath.Join(dirC, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(c), "\"id\"") != 2 {
		t.Fatalf("base not preserved: %s", c)
	}
	if strings.Contains(out.String(), "PRIVATE_MARKER") || strings.Contains(out.String(), "SECOND_MARKER") {
		t.Fatal("private output")
	}
}

func TestFetchPolicy(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "::ffff:10.1.2.3", "169.254.169.254", "100.64.0.1", "fc00::1", "0.0.0.0"} {
		if public(netip.MustParseAddr(s)) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"http://example.org", "https://example.org:8080", "https://user@example.org"} {
		if _, err := fetch(s); err == nil {
			t.Fatal(s)
		}
	}
}

func TestImportFromSecretRef(t *testing.T) {
	dir := t.TempDir()
	store := storage.NewStore(dir)
	secrets := storage.NewFileSecretsStore(filepath.Join(dir, "secrets"))
	if err := secrets.Set("xray_links", "trojan://PRIVATE_MARKER@example.org:443#unknown"); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	args := []string{"-data-dir", dir, "-secret-ref", "xray_links"}
	if run(args, strings.NewReader(""), &out) == nil {
		t.Fatal("unreferenced value accepted")
	}
	if _, err := store.Save(func(st *storage.State) { st.Data["sensitive_refs"] = []any{"xray_links", "api_key"} }); err != nil {
		t.Fatal(err)
	}
	if err := run(args, strings.NewReader(""), &out); err != nil || strings.Contains(out.String(), "PRIVATE_MARKER") {
		t.Fatal("private import failed")
	}
	args[3] = "api_key"
	if run(args, strings.NewReader(""), &out) == nil {
		t.Fatal("unsupported key accepted")
	}
}

package daemon

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/update/verify"
)

func TestAuditPolicy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			_, e := s.dispatch("updater.policy.set", map[string]any{"policy": map[string]any{"mode": "auto"}})
			if e != nil {
				t.Error(e)
				return
			}
		}
	}()
	for range 100 {
		s.dispatch("updater.policy.get", nil)
	}
	<-done
}
func TestAuditBusy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	defer close(gate)
	s.SetChecksRun(func(ctx context.Context, id string, task map[string]any) (map[string]any, error) {
		<-gate
		return nil, nil
	})
	for i := range 15 {
		params := map[string]any{"operation_id": fmt.Sprint("test-", i), "targets": []any{"http://localhost/"}}
		_, e := s.dispatch("checks.run", params)
		if e != nil {
			_, second := s.dispatch("checks.run", params)
			t.Log(i, e, second)
			if e.Kind != "BUSY" || second == nil || second.Kind != "BUSY" {
				t.Fatal("ожидались два отказа BUSY при занятой очереди")
			}
			return
		}
	}
	t.Fatal("no busy")
}

func TestAuditPublicData(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i, patch := range []map[string]any{{"mode": "all", "connection": map[string]any{"status": "running"}}, {"mode": false}, {"update_transaction": nil}, {"profiles": []any{map[string]any{"id": "a", "name": false}}}} {
		if _, e := s.dispatch("settings.patch", map[string]any{"operation_id": fmt.Sprint("bad", i), "patch": patch, "expected_config_rev": json.Number("0")}); e == nil || e.Kind != "INVALID_PARAMS" {
			t.Fatalf("patch %d: %v", i, e)
		}
	}
	st, err := s.store.Save(func(st *storage.State) {
		items := []any{map[string]any{"id": "a", "password": "CANARY"}}
		st.Data["password"] = "CANARY"
		st.Data["profiles"] = items
		st.Data["catalog"] = map[string]any{"nodes": items}
	})
	if err != nil || st.Revision != 1 {
		t.Fatal("invalid patch changed state", err)
	}
	for _, method := range []string{"state.get", "settings.get", "profiles.list", "connection.nodes"} {
		out, e := s.dispatch(method, nil)
		b, err := json.Marshal(out)
		if e != nil || err != nil || strings.Contains(string(b), "CANARY") {
			t.Fatalf("%s returned sensitive data or failed", method)
		}
	}
}

func TestAuditDurableUpdate(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method string, p map[string]any) map[string]any {
		t.Helper()
		r, e := s.dispatch(method, p)
		if e != nil {
			t.Fatalf("%s: %v", method, e)
		}
		return r
	}
	call("updater.policy.set", map[string]any{"policy": map[string]any{"mode": "auto", "interval_hours": json.Number("8")}})
	one := map[string]any{"transaction_id": "one"}
	two := map[string]any{"transaction_id": "two"}
	call("core.prepare_update", one)
	if _, e := s.dispatch("connection.stop", map[string]any{"operation_id": "blocked", "expected_config_rev": json.Number("1")}); e == nil || e.Kind != "UPDATE_IN_PROGRESS" {
		t.Fatal(e)
	}
	call("core.commit_update", one)
	s, err = NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := call("updater.policy.get", nil); p["mode"] != "auto" || p["interval_hours"] != 8 {
		t.Fatal(p)
	}
	call("core.prepare_update", two)
	if r := call("core.commit_update", one); r["already"] != true {
		t.Fatal(r)
	}
	call("core.commit_update", two)
	call("connection.stop", map[string]any{"operation_id": "noop", "expected_config_rev": json.Number("4")})
	if r := call("operations.get", map[string]any{"operation_id": "noop"}); r["status"] != "completed" {
		t.Fatal(r)
	}
}

func TestLocalUpdateCheck(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := verify.KeyID(pub)
	root, err := json.Marshal(map[string]string{key: base64.StdEncoding.EncodeToString(pub)})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	s.nowFunc = func() time.Time { return now }
	signed, err := verify.Sign(priv, verify.Metadata{Version: "1.2.3", Timestamp: 1000, KeyID: key, Nonce: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{"root.json": root, "metadata.json": signed} {
		if err := os.WriteFile(filepath.Join(dir, "updates", file), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, e := s.dispatch("updater.check", nil)
	if e != nil || r["checked"] != true || r["version"] != "1.2.3" {
		t.Fatal(r, e)
	}
	now = now.Add(time.Duration(verify.MaxSkewSeconds+1) * time.Second)
	r, e = s.dispatch("updater.check", nil)
	if e != nil || r["checked"] != false {
		t.Fatal(r, e)
	}
}

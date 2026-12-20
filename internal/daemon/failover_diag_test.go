package daemon

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// M13: диагностика политики восстановления в core.health. Активный
// исполнитель по умолчанию выключен; режим — passive.
func TestFailoverDiagnosticsPassiveDefault(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	fo, _ := out["failover"].(map[string]any)
	if fo == nil {
		t.Fatal("блок failover отсутствует в health")
	}
	if fo["mode"] != "passive" {
		t.Errorf("режим = %v, хотим passive (исполнитель выключен)", fo["mode"])
	}
	if fo["executor"] != "off" {
		t.Errorf("исполнитель = %v, хотим off", fo["executor"])
	}
	if _, ok := fo["budget"].(map[string]any); !ok {
		t.Errorf("бюджет отсутствует: %v", fo)
	}
	if fo["next_allowed_ms"] == nil {
		t.Errorf("время следующего действия отсутствует: %v", fo)
	}
}

// TestFailoverDiagnosticsActiveMode — тестовая инъекция разрешения включает
// активную ветку (только тестовый код; производственного обхода нет).
func TestFailoverDiagnosticsActiveMode(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetFailoverEnabled(true)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["active_node"] = "n1"
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
			map[string]any{"id": "n1", "name": "n1"},
			map[string]any{"id": "n2", "name": "n2"},
		}}
		setSessionState(st, SessionDegraded, ObsWorkerUnavailable, 1)
	}); err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	fo, _ := out["failover"].(map[string]any)
	if fo["mode"] != "active" {
		t.Errorf("режим = %v, хотим active", fo["mode"])
	}
	// Исполнитель остаётся выключенным даже в активном режиме диагностики.
	if fo["executor"] != "off" {
		t.Errorf("исполнитель = %v, хотим off", fo["executor"])
	}
}

// Activation remains test-only until the platform gate has been qualified.
func (s *Server) SetFailoverEnabled(enabled bool) { s.failoverEnabled = enabled }

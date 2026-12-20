package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/migration"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// SetTrayDirFn — шов каталога настроек Tray (P1.6.2): cmd связывает на
// Windows (%APPDATA%\bypass-tray). Путь от клиента не принимается.
func (s *Server) SetTrayDirFn(fn func() (string, error)) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.trayDirFn = fn
}

func (s *Server) trayDirFnPort() func() (string, error) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return s.trayDirFn
}

// readTrayJSON — чтение JSON-файла из каталога Tray; отсутствующий файл —
// (nil, nil), ошибка разбора — (nil, err).
func readTrayJSON(dir, name string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// trayMigrationPreview — чтение config.json Tray, маппинг TrayConfig,
// state.json.zapret_user_off → zapret_user_off; route_overrides.json —
// заметка (перенос в audit-слой отложен). Шов не подключён — FEATURE_UNAVAILABLE.
func (s *Server) trayMigrationPreview() (map[string]any, []string, *protocol.Error) {
	dir := s.trayDirFnPort()
	if dir == nil {
		return nil, nil, protocol.NewError(protocol.KindFeatureUnavailable, "импорт Tray недоступен на этой ОС")
	}
	path, err := dir()
	if err != nil {
		return nil, nil, protocol.NewError(protocol.KindFeatureUnavailable, "каталог Tray недоступен")
	}
	raw, rerr := readTrayJSON(path, "config.json")
	if rerr != nil || raw == nil {
		return nil, nil, protocol.NewError(protocol.KindDataIncompatible, "config.json Tray не найден или не разобран")
	}
	patch, notes, terr := migration.TrayConfig(raw)
	if terr != nil {
		return nil, nil, protocol.InternalError("TrayConfig: " + terr.Error())
	}
	if state, _ := readTrayJSON(path, "state.json"); state != nil {
		if v, ok := state["zapret_user_off"]; ok {
			patch["zapret_user_off"] = migration.Truthy(v)
		}
	}
	if _, serr := os.Stat(filepath.Join(path, "route_overrides.json")); serr == nil {
		notes = append(notes, "route_overrides.json: перенос в audit-слой отложен (P2)")
	}
	sort.Strings(notes)
	return patch, notes, nil
}

// handleMigrationTrayPlan — анализ настроек Tray без записи (P1.6.2, read):
// {patch, notes, conflicts}; conflicts — ключи patch, отличающиеся от текущих
// настроек (нормализованное сравнение).
func (s *Server) handleMigrationTrayPlan(params map[string]any) (map[string]any, *protocol.Error) {
	patch, notes, perr := s.trayMigrationPreview()
	if perr != nil {
		return nil, perr
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	conflicts := []string{}
	for key, want := range patch {
		if cur, ok := st.Data[key]; ok && migration.JSONNorm(cur) != migration.JSONNorm(want) {
			conflicts = append(conflicts, key)
		}
	}
	sort.Strings(conflicts)
	return map[string]any{"patch": patch, "notes": notes, "conflicts": conflicts}, nil
}

// handleMigrationTrayApply — импорт настроек Tray (P1.6.2, mutate): запись
// через тот же путь, что settings.patch (идемпотентность по operation_id,
// журнал, рост ревизии); ответ — результат патча + заметки миграции.
func (s *Server) handleMigrationTrayApply(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	revNumber, _ := params["expected_config_rev"].(json.Number)
	patch, notes, perr := s.trayMigrationPreview()
	if perr != nil {
		return nil, perr
	}
	result, aerr := s.handleSettingsPatch(map[string]any{
		"operation_id":        id,
		"patch":               patch,
		"expected_config_rev": revNumber,
	})
	if aerr != nil {
		return nil, aerr
	}
	return map[string]any{"operation_id": result["operation_id"], "config_rev": result["config_rev"], "notes": notes}, nil
}

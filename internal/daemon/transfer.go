package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/kernel/transfer"
	"github.com/Blazeeers/bypass-manager/internal/kernel/transfer/fs"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// DS1: публичный IPC-путь переноса профиля поверх internal/kernel/transfer/fs.
// Переносимые ключи — только явно разрешённые портативные поля; секреты
// (api_key и т.п.) в безопасный экспорт не попадают. Резерв и манифест
// импорта лежат в приватном каталоге операции под dataDir/transfers/<hash>.
var transferKnownKeys = []string{"mode", "profiles", "catalog"}

func transferDir(dataDir, id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(dataDir, "transfers", hex.EncodeToString(sum[:8]))
}

func transferError(err error) *protocol.Error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "устаревший план"):
		return protocol.NewError(protocol.KindStaleRevision, msg)
	case strings.Contains(msg, "после импорта профиль изменился"), strings.Contains(msg, "конфликт восстановления"):
		return protocol.NewError(protocol.KindOperationConflict, msg)
	case strings.Contains(msg, "файл переноса"), strings.Contains(msg, "секреты"), strings.Contains(msg, "формат"),
		strings.Contains(msg, "несовместимый"), strings.Contains(msg, "резерв"), strings.Contains(msg, "манифест"):
		return protocol.NewError(protocol.KindVerifyFailed, msg)
	case os.IsNotExist(err) || strings.Contains(msg, "no such file"):
		return protocol.InvalidParams("файл переноса недоступен")
	default:
		return protocol.NewError(protocol.KindInvalidParams, msg)
	}
}

// handleTransferAnalyze — разбор файла переноса без записи состояния и без
// изменения исходного файла. Возвращает формат, ключи настроек, наличие
// маршрутов, размер и sha256.
func (s *Server) handleTransferAnalyze(params map[string]any) (map[string]any, *protocol.Error) {
	path, _ := params["path"].(string)
	if path == "" {
		return nil, protocol.InvalidParams("нужен path")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, protocol.InvalidParams("файл переноса недоступен")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, transfer.MaxBytes+1))
	if err != nil {
		return nil, protocol.InternalError("чтение файла переноса")
	}
	if len(raw) > transfer.MaxBytes {
		return nil, protocol.NewError(protocol.KindVerifyFailed, "файл переноса больше лимита")
	}
	data, _, reason := transfer.Decode(raw)
	if reason != "" {
		return nil, protocol.NewError(protocol.KindVerifyFailed, "файл переноса: "+reason)
	}
	format := intFromValue(data["format"])
	if format != transfer.FormatVersion {
		return nil, protocol.NewError(protocol.KindVerifyFailed, "файл переноса: несовместимый формат")
	}
	settings, ok := data["settings"].(map[string]any)
	if !ok {
		return nil, protocol.NewError(protocol.KindVerifyFailed, "файл переноса: settings не объект")
	}
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	routes, hasRoutes := data["routes"]
	if hasRoutes {
		switch routes.(type) {
		case map[string]any, string:
		default:
			return nil, protocol.NewError(protocol.KindVerifyFailed, "файл переноса: routes не объект и не строка")
		}
		if !transfer.PublicSetting(transfer.RoutesKey, routes) {
			return nil, protocol.NewError(protocol.KindVerifyFailed, "секреты в маршрутах")
		}
	}
	sum := sha256.Sum256(raw)
	// QR05: анализ без записи показывает неизвестные поля, наличие секретов
	// и предупреждения; отпечаток входа сверяется импортом по sha256.
	known := map[string]bool{}
	for _, key := range transferKnownKeys {
		known[key] = true
	}
	unknown := []string{}
	secretsPresent := false
	for _, key := range keys {
		if !known[key] {
			unknown = append(unknown, key)
		}
		if !transfer.PublicSetting(key, settings[key]) {
			secretsPresent = true
		}
	}
	warnings := []string{}
	if len(unknown) > 0 {
		warnings = append(warnings, "неизвестные ключи будут пропущены при импорте: "+strings.Join(unknown, ", "))
	}
	if secretsPresent {
		warnings = append(warnings, "секреты в файле не переносятся")
	}
	return map[string]any{
		"format": format, "settings_keys": keys, "routes": hasRoutes,
		"bytes": len(raw), "sha256": hex.EncodeToString(sum[:]), "valid": true,
		"unknown_keys": unknown, "secrets_present": secretsPresent, "warnings": warnings,
	}, nil
}

// readTransferInput читает файл переноса в пределах лимита формата.
func readTransferInput(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, transfer.MaxBytes+1))
}

// handleTransferExport — атомарный экспорт переносимых полей в файл. Состояние
// профиля не изменяется; ревизия только сверяется. Секреты маршрутов
// включаются лишь при include_secrets=true; api_key не экспортируется никогда.
func (s *Server) handleTransferExport(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	path, _ := params["path"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || path == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id, expected_config_rev и path")
	}
	includeSecrets, _ := params["include_secrets"].(bool)
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "transfer.export", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
	}
	entry := map[string]any{"operation_id": id, "method": "transfer.export", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения экспорта")
	}
	if err := fs.Export(s.store, path, transferKnownKeys, includeSecrets); err != nil {
		perr := transferError(err)
		entry["status"] = "failed"
		entry["result"] = map[string]any{"operation_id": id, "reason": perr.Message}
		_ = s.journal.Append(entry)
		return nil, perr
	}
	result := map[string]any{
		"operation_id": id, "path": path, "include_secrets": includeSecrets,
		"config_rev": st.Revision, "format": transfer.FormatVersion,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог экспорта требует сверки")
	}
	return result, nil
}

// handleTransferImport — импорт в единственного писателя (Store.Update под
// блокировкой операции): бэкап+манифест до активации, повтор того же файла
// не дублирует данные, смена входа после импорта — конфликт, устаревший план
// отклоняется до записи.
func (s *Server) handleTransferImport(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	path, _ := params["path"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || path == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id, expected_config_rev и path")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "transfer.import", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
	}
	// QR05: привязка отпечатка анализа к импорту — подмена входа после
	// analyze отклоняется до записи состояния.
	if raw, _ := params["sha256"].(string); strings.TrimSpace(raw) != "" {
		want := strings.TrimSpace(raw)
		data, rerr := readTransferInput(path)
		if rerr != nil {
			return nil, protocol.InvalidParams("файл переноса недоступен")
		}
		sum := sha256.Sum256(data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
			return nil, protocol.NewError(protocol.KindVerifyFailed, "отпечаток файла переноса не совпадает с анализом")
		}
	}
	entry := map[string]any{"operation_id": id, "method": "transfer.import", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения импорта")
	}
	rep, err := fs.Import(s.store, transferDir(s.dataDir, id), path, int(expected), transferKnownKeys)
	if err != nil {
		perr := transferError(err)
		entry["status"] = "failed"
		entry["result"] = map[string]any{"operation_id": id, "reason": perr.Message}
		_ = s.journal.Append(entry)
		return nil, perr
	}
	// F02: чувствительные ключи файла переноса — в хранилище секретов
	// (идемпотентно: повтор импорта не дублирует записи).
	if err := s.importSecretsFromFile(path); err != nil {
		entry["status"] = "failed"
		entry["result"] = map[string]any{"operation_id": id, "reason": "импорт секретов не выполнен"}
		_ = s.journal.Append(entry)
		return nil, protocol.InternalError("импорт секретов не выполнен")
	}
	result := map[string]any{
		"operation_id": id, "applied": rep.Applied, "skipped": rep.Skipped, "already": rep.Already,
		"backup": rep.Backup, "manifest": rep.Manifest, "config_rev": rep.Revision,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог импорта требует сверки")
	}
	return result, nil
}

// handleTransferRestore — возврат к резерву импорта (import_id): новая
// ревизия, без отката номера; конфликт с более новыми правками — отказ.
func (s *Server) handleTransferRestore(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	importID, _ := params["import_id"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || importID == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id, expected_config_rev и import_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "transfer.restore", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
	}
	entry := map[string]any{"operation_id": id, "method": "transfer.restore", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения возврата")
	}
	if err := fs.Restore(s.store, transferDir(s.dataDir, importID)); err != nil {
		perr := transferError(err)
		entry["status"] = "failed"
		entry["result"] = map[string]any{"operation_id": id, "reason": perr.Message}
		_ = s.journal.Append(entry)
		return nil, perr
	}
	after, err := s.store.Load()
	if err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог возврата требует сверки")
	}
	result := map[string]any{"operation_id": id, "restored": true, "import_id": importID, "config_rev": after.Revision}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог возврата требует сверки")
	}
	return result, nil
}

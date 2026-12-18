package daemon

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/transport"
	"github.com/Blazeeers/bypass-manager/internal/update/kit"
)

// Production writes run from the standalone updater after the daemon
// releases its profile lock. The transaction log is shared with the CLI.

// localDir проверяет каталог на локальность (без path traversal): сырой путь
// не должен содержать .. (выход за каталог); результат — чистый локальный путь.
func localDir(p string) (string, *protocol.Error) {
	if p == "" {
		return "", protocol.InvalidParams("пустой каталог")
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return "", protocol.InvalidParams("каталог не должен выходить через ..: " + p)
		}
	}
	clean := filepath.Clean(p)
	if !filepath.IsLocal(clean) && !filepath.IsAbs(clean) {
		return "", protocol.InvalidParams("некорректный каталог: " + p)
	}
	return clean, nil
}

// kitCoordinator — координатор транзакций комплекта в каталоге updates.
func (s *Server) kitCoordinator() *kit.Coordinator {
	return kit.NewCoordinator(filepath.Join(s.profileDir, "updates"), runtime.GOOS)
}

// kitError — маппинг типизированных причин координатора в коды контракта.
func kitError(context string, err error) *protocol.Error {
	switch {
	case errors.Is(err, kit.ErrOperationConflict):
		return protocol.NewError(protocol.KindOperationConflict, context+": "+err.Error())
	case errors.Is(err, kit.ErrBusy):
		return protocol.NewError(protocol.KindBusy, context+": "+err.Error())
	case errors.Is(err, kit.ErrOutcomeUnknown):
		return protocol.NewError(protocol.KindOutcomeUnknown, context+": "+err.Error())
	default:
		return protocol.NewError(protocol.KindVerifyFailed, context+": "+err.Error())
	}
}

func (s *Server) handleUpdaterInstall(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	releaseID, _ := params["release_id"].(string)
	version, _ := params["expected_active_version"].(string)
	kitDirRaw, _ := params["kit_dir"].(string)
	candDirRaw, _ := params["candidate_dir"].(string)
	if opID == "" || releaseID == "" || version == "" || kitDirRaw == "" || candDirRaw == "" {
		return nil, protocol.InvalidParams("нужны operation_id, release_id, expected_active_version, kit_dir, candidate_dir")
	}
	kitDir, perr := localDir(kitDirRaw)
	if perr != nil {
		return nil, perr
	}
	candDir, perr := localDir(candDirRaw)
	if perr != nil {
		return nil, perr
	}
	lock := transport.NewProfileLock(s.profileDir)
	if err := lock.Acquire(); err != nil {
		return nil, kitError("остановите демон", kit.ErrBusy)
	}
	defer lock.Release()
	hashes, installed, rerr := s.kitCoordinator().InstallSigned(opID, releaseID, version, "", kitDir, candDir, filepath.Join(s.profileDir, "updates", "metadata.json"))
	if rerr != nil {
		return nil, kitError("смена комплекта", rerr)
	}
	return map[string]any{
		"operation_id": opID, "release_id": releaseID, "version": installed,
		"installed": true, "hashes": hashes,
	}, nil
}

func (s *Server) handleUpdaterRollback(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	txID, _ := params["transaction_id"].(string)
	kitDirRaw, _ := params["kit_dir"].(string)
	if opID == "" || kitDirRaw == "" {
		return nil, protocol.InvalidParams("нужны operation_id и kit_dir")
	}
	kitDir, perr := localDir(kitDirRaw)
	if perr != nil {
		return nil, perr
	}
	lock := transport.NewProfileLock(s.profileDir)
	if err := lock.Acquire(); err != nil {
		return nil, kitError("остановите демон", kit.ErrBusy)
	}
	defer lock.Release()
	var rerr error
	if txID != "" {
		rerr = s.kitCoordinator().RollbackInstall(txID, kitDir)
	} else {
		rerr = s.kitCoordinator().Rollback(opID, kitDir)
	}
	if rerr != nil {
		return nil, kitError("возврат комплекта", rerr)
	}
	result := map[string]any{"operation_id": opID, "rolled_back": true}
	if txID != "" {
		result["transaction_id"] = txID
	}
	return result, nil
}

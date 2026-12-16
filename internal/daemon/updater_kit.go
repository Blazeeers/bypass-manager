package daemon

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/update/kit"
)

// QR17/фаза H + R02/R03: IPC-связка updater.install/rollback через единый
// координатор комплекта (kit.Coordinator) — тот же путь, что и у CLI
// обновлятора. kit_dir/candidate_dir задаёт доверенный локальный оператор
// (установщик), не GUI-клиент; пути проверяются на локальность (без выхода
// через ..). Quiesce: вызывающий обязан остановить демон и обновлятор до
// замены — на Windows перезапись запущенного бинарника невозможна, замена
// при блокировке откатится и вернёт ошибку (без ложного успеха).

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
	return kit.NewCoordinator(filepath.Join(s.dataDir, "updates"), runtime.GOOS)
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
	hashes, rerr := s.kitCoordinator().Install(opID, releaseID, version, kitDir, candDir)
	if rerr != nil {
		// Отказ замены (в т.ч. блокировка запущенного бинарника при отсутствии
		// quiesce) — координатор уже вернул комплект из резерва; ложного успеха нет.
		return nil, kitError("смена комплекта", rerr)
	}
	return map[string]any{
		"operation_id": opID, "release_id": releaseID, "version": version,
		"installed": true, "hashes": hashes,
	}, nil
}

func (s *Server) handleUpdaterRollback(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	kitDirRaw, _ := params["kit_dir"].(string)
	if opID == "" || kitDirRaw == "" {
		return nil, protocol.InvalidParams("нужны operation_id и kit_dir")
	}
	kitDir, perr := localDir(kitDirRaw)
	if perr != nil {
		return nil, perr
	}
	if rerr := s.kitCoordinator().Rollback(opID, kitDir); rerr != nil {
		return nil, kitError("возврат комплекта", rerr)
	}
	return map[string]any{"operation_id": opID, "rolled_back": true}, nil
}

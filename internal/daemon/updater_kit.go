package daemon

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/update/kit"
)

// QR17/фаза H: IPC-связка updater.install/rollback с kit-адаптером реальной
// смены бинарников. kit_dir/candidate_dir задаёт доверенный локальный оператор
// (установщик), не GUI-клиент; пути проверяются на локальность (без выхода
// через ..). Quiesce: вызывающий обязан остановить демон и обновлятор до
// замены — на Windows перезапись запущенного бинарника невозможна, kit.Replace
// при блокировке откатится и вернет ошибку (без ложного успеха).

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
	backupDir := filepath.Join(s.dataDir, "updates", "backup")
	hashes, rerr := kit.Replace(kitDir, candDir, backupDir, runtime.GOOS)
	if rerr != nil {
		// Отказ замены (в т.ч. блокировка запущенного бинарника при отсутствии
		// quiesce) — kit.Replace уже откатил резерв; ложного успеха нет.
		return nil, protocol.NewError(protocol.KindVerifyFailed, "смена комплекта: "+rerr.Error())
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
	backupDir := filepath.Join(s.dataDir, "updates", "backup")
	if rerr := kit.Rollback(kitDir, backupDir, runtime.GOOS); rerr != nil {
		return nil, protocol.NewError(protocol.KindVerifyFailed, "возврат комплекта: "+fmt.Sprintf("%v", rerr))
	}
	return map[string]any{"operation_id": opID, "rolled_back": true}, nil
}

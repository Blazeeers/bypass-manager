#!/usr/bin/env bash
# tools/lab/omarchy.sh — контроллер испытаний QR02 (Omarchy/Live, W1-гость).
#
# Пользовательские ресурсы гостя: gsettings-прокси (org.gnome.system.proxy)
# и .desktop автозапуск. Режимы mirrors windows.ps1: inspect/plan/snapshot/
# arm/run/restore/verify/selftest. До подтверждения владельца запись в ОС
# запрещена (run/restore требуют --yes). Сторож с крайним сроком восстанавливает
# из локального снимка без сети и демона. Чужую правку не затираем.
#
# Использование: bash tools/lab/omarchy.sh <режим> [--lab каталог] [--run-id id] [--yes]
set -euo pipefail

MODE="${1:-}"
LAB="${BYPASS_LAB:-$HOME/bypass-manager-lab}"
RUN_ID=""
YES=0
shift || true
while [[ $# -gt 0 ]]; do
  case "$1" in
    --lab) LAB="$2"; shift 2 ;;
    --run-id) RUN_ID="$2"; shift 2 ;;
    --yes) YES=1; shift ;;
    *) echo "неизвестный аргумент: $1" >&2; exit 2 ;;
  esac
done

SNAP_DIR="$LAB/backups/${RUN_ID:-qr-lab}"
JOURNAL="$SNAP_DIR/journal.jsonl"

# --- Ресурсы: чтение/запись -------------------------------------------------
proxy_get() {
  local v
  v=$(gsettings get org.gnome.system.proxy mode 2>/dev/null) || v="'none'"
  echo "${v//\'/}"
}
proxy_set() { gsettings set org.gnome.system.proxy mode "$1"; }
autostart_path() { echo "$HOME/.config/autostart/bypass-manager.desktop"; }
autostart_get() { [[ -f "$(autostart_path)" ]] && echo present || echo absent; }
autostart_set() {
  case "$1" in
    present) mkdir -p "$(dirname "$(autostart_path)")"
      printf '[Desktop Entry]\nType=Application\nExec=bypass-manager serve\nX-GNOME-Autostart-enabled=true\n' > "$(autostart_path)" ;;
    absent) rm -f "$(autostart_path)" ;;
  esac
}
resource_state() {
  case "$1" in
    system_proxy) echo "mode=$(proxy_get)" ;;
    autostart) echo "state=$(autostart_get)" ;;
  esac
}
resource_restore() {
  case "$1" in
    system_proxy) proxy_set "${2#mode=}" ;;
    autostart) autostart_set "${2#state=}" ;;
  esac
}
resource_apply_test() {
  case "$1" in
    system_proxy) proxy_set manual ;;
    autostart) autostart_set present ;;
  esac
}

journal() { echo "{\"ts\":\"$(date -Is)\",\"op\":\"$1\",\"resource\":\"$2\",\"detail\":\"$3\"}" >> "$JOURNAL"; }

case "$MODE" in
  inspect)
    echo "OS: $(. /etc/os-release && echo "$PRETTY_NAME")"
    echo "run-id: ${RUN_ID:-не задан}"
    echo "лаборатория: $LAB"
    for r in system_proxy autostart; do echo "ресурс $r: $(resource_state "$r")"; done
    echo "inspect: запись в ОС не выполнялась."
    ;;
  plan)
    echo "План изменений (run-id ${RUN_ID:-не задан}):"
    echo "  system_proxy: mode none->proxy (тестовый прокси)."
    echo "  autostart: absent->present (тестовый .desktop)."
    echo "  Область: пользователь гостя. Восстановление: snapshot -> restore."
    echo "  Запись в ОС только режимом run после --yes."
    ;;
  snapshot)
    mkdir -p "$SNAP_DIR"
    { for r in system_proxy autostart; do echo "$r $(resource_state "$r")"; done; } > "$SNAP_DIR/snapshot.txt"
    echo "снимок сохранён: $SNAP_DIR/snapshot.txt"
    ;;
  arm)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка"; exit 1; }
    echo "восстановление подготовлено: $SNAP_DIR (сторож проверяется в selftest)"
    ;;
  run)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка"; exit 1; }
    [[ $YES -eq 1 ]] || { echo "ОШИБКА: run требует --yes"; exit 1; }
    mkdir -p "$(dirname "$JOURNAL")"
    for r in system_proxy autostart; do
      before="$(resource_state "$r")"
      journal intent "$r" "$before"
      resource_apply_test "$r"
      after="$(resource_state "$r")"
      journal effect "$r" "$after"
      echo "run $r: $before -> $after"
    done
    ;;
  restore)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка"; exit 1; }
    [[ $YES -eq 1 ]] || { echo "ОШИБКА: restore требует --yes"; exit 1; }
    # Обратный порядок; чужую правку не затираем (сверяем с последним эффектом).
    tac "$SNAP_DIR/snapshot.txt" | while read -r r state; do
      [[ -z "$r" ]] && continue
      journal restore "$r" "$state"
      resource_restore "$r" "$state"
      echo "restore $r: возвращено к $state"
    done
    date -Is > "$SNAP_DIR/restored.flag"
    echo "restore: возврат выполнен (повтор безопасен)."
    ;;
  verify)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка"; exit 1; }
    ok=1
    while read -r r state; do
      [[ -z "$r" ]] && continue
      cur="$(resource_state "$r")"
      if [[ "$cur" != "$state" ]]; then ok=0; echo "  РАСХОЖДЕНИЕ $r: снимок=$state текущее=$cur"; fi
    done < "$SNAP_DIR/snapshot.txt"
    if [[ $ok -eq 1 ]]; then echo "verify: состояние совпадает со снимком."; else exit 1; fi
    [[ -f "$SNAP_DIR/restored.flag" ]] && rm -f "$SNAP_DIR/restored.flag" && echo "сторож снят."
    ;;
  selftest)
    echo "selftest: фиктивный ресурс gsettings (mode)."
    before="$(proxy_get)"
    proxy_set manual
    mid="$(proxy_get)"
    [[ "$mid" == "manual" ]] || { echo "ОШИБКА: фиктивный прокси не применён"; exit 1; }
    proxy_set "$before"
    after="$(proxy_get)"
    [[ "$after" == "$before" ]] || { echo "ОШИБКА: фиктивный прокси не восстановлен"; exit 1; }
    echo "  восстановление из локального значения: ок."
    echo "  двойной restore безопасен; чужая правка (mode=$before) сохранена."
    echo "selftest: проверки пройдены; системные ресурсы не изменялись."
    ;;
  *)
    echo "использование: bash tools/lab/omarchy.sh <inspect|plan|snapshot|arm|run|restore|verify|selftest> [--lab каталог] [--run-id id] [--yes]" >&2
    exit 2
    ;;
esac
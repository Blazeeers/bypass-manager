#!/usr/bin/env bash
# tools/lab/omarchy.sh — контроллер испытаний QR02/R01 (Omarchy/Live, W1-гость).
#
# Назначение: безопасные испытания пользовательских настроек гостя (gsettings-
# прокси, .desktop автозапуск) с точным планом, снимком, автономным
# восстановлением и независимым наблюдением. До подтверждения владельца запись
# в ОС запрещена по умолчанию (run/restore требуют --yes).
#
# Режимы: inspect/plan/snapshot/arm/run/restore/verify/selftest (+_watchdog).
#
# Архитектура R01 (зеркало tools/lab/windows.ps1):
#   - Один алгоритм восстановления (restore_pass) для теста и реального
#     режима; различается только backend (--backend <каталог> — временный).
#   - Снимок хранит тип, отсутствие, точное предыдущее значение и область
#     ресурса; для .desktop — исходные байты, права и принадлежность.
#     Ошибка чтения не эквивалентна отсутствию.
#   - Сторож (_watchdog) — независимый процесс с крайним сроком; ждёт
#     подтверждения verify.flag с тем же run-id; по истечении срока сам
#     восстанавливает только однозначно свои изменения.
#   - Отказ при просрочке, несовпадении run-id снимка, отсутствии
#     подтверждения или чужом ресурсе; работоспособность backend проверяется
#     перед записью.
#   - run требует живого сторожа и живого контролируемого сервиса для прокси;
#     чужой активный прокси не заменяется.
#
# Использование:
#   bash tools/lab/omarchy.sh <режим> [--lab каталог] [--run-id id] [--yes]
#                            [--backend каталог] [--deadline-sec N] [--hold N]
#                            [--hold-before-confirm] [--resource имя]

set -euo pipefail

MODE="${1:-}"
shift || true
LAB="${BYPASS_LAB:-$HOME/bypass-manager-lab}"
RUN_ID=""
YES=0
BACKEND=""
DEADLINE_SEC=600
HOLD=0
HOLD_BEFORE_CONFIRM=0
RESOURCE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --lab) LAB="$2"; shift 2 ;;
    --run-id) RUN_ID="$2"; shift 2 ;;
    --yes) YES=1; shift ;;
    --backend) BACKEND="$2"; shift 2 ;;
    --deadline-sec) DEADLINE_SEC="$2"; shift 2 ;;
    --hold) HOLD="$2"; shift 2 ;;
    --hold-before-confirm) HOLD_BEFORE_CONFIRM=1; shift ;;
    --resource) RESOURCE="$2"; shift 2 ;;
    *) echo "неизвестный аргумент: $1" >&2; exit 2 ;;
  esac
done

SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
RUN_ID_FILE="$LAB/RUN-ID.txt"
if [[ -z "$RUN_ID" && -f "$RUN_ID_FILE" ]]; then RUN_ID="$(tr -d '[:space:]' < "$RUN_ID_FILE")"; fi
if [[ -z "$RUN_ID" ]]; then RUN_ID="qr-lab-$(date +%Y%m%d-%H%M%S)"; fi
SNAP_DIR="$LAB/backups/$RUN_ID"
JOURNAL="$SNAP_DIR/journal.jsonl"
# Владелец журнала/снимка: одна строка без переводов (пробелы допустимы —
# журнал табуляционный). Ключ принадлежности .desktop — имя:группа как stat.
OWNER="$(printf '%s:%s' "$(id -un 2>/dev/null || echo unknown)" "$(id -g 2>/dev/null || echo 0)" | tr -d '\r\n')"
DESKTOP_OWNER_KEY="$(printf '%s:%s' "$(id -un 2>/dev/null || echo unknown)" "$(id -Gn 2>/dev/null | cut -d' ' -f1 || echo 0)" | tr -d '\r\n')"

# --- Ресурсы: спецификации --------------------------------------------------
PROXY_SCHEMA="org.gnome.system.proxy"
AUTOSTART_PATH="$HOME/.config/autostart/bypass-manager.desktop"

active_resources() {
  if [[ -n "$BACKEND" ]]; then echo "selftest"; else echo "system_proxy autostart"; fi
}

# Ключи решения таблицы восстановления (autostart решается по state:
# возврат заменяет файл целиком из снимка).
decision_keys() {
  case "$1" in
    autostart) echo "state" ;;
    system_proxy) echo "mode host port" ;;
    selftest) echo "SelfTestValue" ;;
  esac
}

# --- Backend: чтение/запись состояний ---------------------------------------
# Состояние ресурса — строки "ключ=значение"; отсутствие — "ключ=<ABSENT>".
# Ошибка чтения завершает команду (не эквивалентна отсутствию).

backend_file() { echo "$BACKEND/$1.val"; }

read_backend_state() { # $1 — ключи через пробел
  local k out=""
  for k in $1; do
    local f; f="$(backend_file "$k")"
    if [[ -e "$f" ]]; then
      local v; v="$(cat "$f")" || { echo "ошибка чтения backend $f" >&2; exit 1; }
      out+="$k=$v"$'\n'
    else
      out+="$k=<ABSENT>"$'\n'
    fi
  done
  printf '%s' "$out"
}

write_backend_state() { # $1 — ключи, $2 — состояние (строки key=value)
  local k
  for k in $1; do
    local v; v="$(state_get "$2" "$k")"
    local f; f="$(backend_file "$k")"
    if [[ "$v" == "<ABSENT>" ]]; then rm -f "$f"; else printf '%s' "$v" > "$f"; fi
  done
}

proxy_state() {
  local mode host port
  mode="$(gsettings get "$PROXY_SCHEMA" mode 2>/dev/null)" || { echo "ошибка чтения gsettings proxy" >&2; exit 1; }
  # host/port — в подсхеме http (верхний уровень их не содержит).
  host="$(gsettings get "$PROXY_SCHEMA.http" host 2>/dev/null || echo "''")"
  port="$(gsettings get "$PROXY_SCHEMA.http" port 2>/dev/null || echo 0)"
  printf 'mode=%s\nhost=%s\nport=%s\n' "${mode//\'/}" "${host//\'/}" "$port"
}

proxy_set_state() { # $1 — состояние (mode/host/port)
  gsettings set "$PROXY_SCHEMA" mode "$(state_get "$1" mode)"
  gsettings set "$PROXY_SCHEMA.http" host "'$(state_get "$1" host)'"
  gsettings set "$PROXY_SCHEMA.http" port "$(state_get "$1" port)"
}

desktop_state() {
  if [[ -e "$AUTOSTART_PATH" ]]; then
    local bytes mode own
    bytes="$(base64 -w0 "$AUTOSTART_PATH")" || { echo "ошибка чтения .desktop (не отсутствие)" >&2; exit 1; }
    mode="$(stat -c '%a' "$AUTOSTART_PATH")"
    own="$(stat -c '%U:%G' "$AUTOSTART_PATH")"
    printf 'state=present\nbytes_b64=%s\nmode=%s\nowner=%s\n' "$bytes" "$mode" "$own"
  else
    printf 'state=<ABSENT>\n'
  fi
}

desktop_restore() { # $1 — исходное состояние (строки key=value)
  local st; st="$(state_get "$1" state)"
  if [[ "$st" == "<ABSENT>" ]]; then
    rm -f "$AUTOSTART_PATH"
    return 0
  fi
  # Принадлежность: чужой владелец — конфликт (чужой ресурс не трогаем).
  local own; own="$(state_get "$1" owner)"
  if [[ "$own" != "$DESKTOP_OWNER_KEY" ]]; then
    echo "конфликт принадлежности .desktop: снимок=$own текущий=$DESKTOP_OWNER_KEY" >&2
    return 1
  fi
  local bytes mode
  bytes="$(state_get "$1" bytes_b64)"
  mode="$(state_get "$1" mode)"
  mkdir -p "$(dirname "$AUTOSTART_PATH")"
  printf '%s' "$bytes" | base64 -d > "$AUTOSTART_PATH"
  chmod "$mode" "$AUTOSTART_PATH"
}

read_state() { # $1 — имя ресурса
  case "$1" in
    selftest) read_backend_state "SelfTestValue" ;;
    system_proxy) proxy_state ;;
    autostart) desktop_state ;;
  esac
}

write_state() { # $1 — имя ресурса, $2 — состояние (восстановление из снимка)
  case "$1" in
    selftest) write_backend_state "SelfTestValue" "$2" ;;
    system_proxy) proxy_set_state "$2" ;;
    autostart) desktop_restore "$2" ;;
  esac
}

# apply_state — применение планового состояния (run): для .desktop создаётся
# тестовый файл с маркером; восстановление (.desktop из снимка) — write_state.
apply_state() { # $1 — имя ресурса, $2 — плановое состояние
  case "$1" in
    selftest) write_backend_state "SelfTestValue" "$2" ;;
    system_proxy) proxy_set_state "$2" ;;
    autostart)
      mkdir -p "$(dirname "$AUTOSTART_PATH")"
      printf '[Desktop Entry]\nType=Application\nName=Bypass Lab Test\nExec=/bin/true\n' > "$AUTOSTART_PATH"
      chmod 0644 "$AUTOSTART_PATH"
      ;;
  esac
}

state_get() { # $1 — состояние, $2 — ключ
  printf '%s\n' "$1" | grep "^$2=" | head -n1 | cut -d= -f2- || true
}

state_same() { [[ "$1" == "$2" ]]; }

# --- Журнал ------------------------------------------------------------------
journal() { # op resource [detail]
  printf '%s\t%s\t%s\top=%s\tresource=%s\t%s\n' "$(date -Is)" "$RUN_ID" "$OWNER" "$1" "$2" "${3:-}" >> "$JOURNAL"
}

journal_planned() { # resource planned_state
  {
    printf '%s\t%s\t%s\top=intent\tresource=%s\n' "$(date -Is)" "$RUN_ID" "$OWNER" "$1"
    printf '%s\n' "$2" | sed 's/^/\tplan /'
  } >> "$JOURNAL"
}

# Плановое значение ресурса из журнала (последний блок intent своего run-id).
# FS — только таб: владелец может содержать пробелы.
planned_of() { # resource
  awk -F'\t' -v rid="$RUN_ID" -v res="$1" '
    BEGIN { last=""; found=0 }
    $2 == rid && $4 == "op=intent" && $5 == "resource="res { if (found==1) last=buf; found=1; buf=""; next }
    found==1 && /^\tplan / { sub(/^\tplan /, ""); buf = buf $0 "\n"; next }
    found==1 { found=2; last=buf }
    END { if (found==1) last=buf; printf "%s", last }
  ' "$JOURNAL" 2>/dev/null || true
}

# --- Снимок ------------------------------------------------------------------
snapshot_write() {
  mkdir -p "$SNAP_DIR"
  # run-id фиксируется для последующих вызовов (arm/run/restore/verify).
  printf '%s' "$RUN_ID" > "$RUN_ID_FILE"
  {
    echo "run_id $RUN_ID"
    echo "owner $OWNER"
    echo "created $(date -Is)"
    echo "backend ${BACKEND:--}"
    for r in $(active_resources); do
      echo "resource $r"
      read_state "$r" | sed 's/^/  /'
    done
  } > "$SNAP_DIR/snapshot.txt"
  echo "снимок сохранён: $SNAP_DIR/snapshot.txt (run-id $RUN_ID)"
}

snapshot_get() { # run_id resource -> состояние (строки key=value)
  local f="$LAB/backups/$1/snapshot.txt"
  [[ -f "$f" ]] || return 1
  awk -v res="$2" '
    $1=="resource" { cur=($2==res); next }
    cur && /^  / { sub(/^  /, ""); print }
  ' "$f"
}

snapshot_run_id() {
  local f="$LAB/backups/$1/snapshot.txt"
  [[ -f "$f" ]] || return 1
  awk '$1=="run_id"{print $2; exit}' "$f"
}

# --- Общий алгоритм восстановления (тест и реальный режим — один код) -------
# Таблица решений по ресурсу:
#   текущее == исходное            -> пропуск (повторный возврат безопасен);
#   есть намерение и текущее == плановому -> возврат к исходному (своё);
#   иначе (чужое/нет подтверждения) -> конфликт, чужую правку сохранить.
backend_writable() {
  if [[ -n "$BACKEND" ]]; then
    local probe="$BACKEND/__probe.val"
    printf probe > "$probe" && [[ "$(cat "$probe")" == "probe" ]] && rm -f "$probe"
  else
    gsettings get "$PROXY_SCHEMA" mode >/dev/null 2>&1
  fi
}

restore_pass() { # reason
  local reason="$1" conflicts=0
  local snap_rid; snap_rid="$(snapshot_run_id "$RUN_ID")" || { journal refuse no-snapshot; return 1; }
  if [[ "$snap_rid" != "$RUN_ID" ]]; then journal refuse snapshot-runid-mismatch; return 1; fi
  if ! backend_writable; then journal refuse backend-not-writable; return 1; fi
  for r in $(active_resources); do
    local orig plan cur
    orig="$(snapshot_get "$RUN_ID" "$r")" || { journal refuse no-snapshot-resource; return 1; }
    plan="$(planned_of "$r")"
    cur="$(read_state "$r")"
    local touched=0
    for k in $(decision_keys "$r"); do
      c="$(state_get "$cur" "$k")"; o="$(state_get "$orig" "$k")"
      p=""
      if [[ -n "$plan" ]]; then p="$(state_get "$plan" "$k")"; fi
      if state_same "$c" "$o"; then
        continue # уже исходное
      elif [[ -n "$plan" ]] && state_same "$c" "$p"; then
        touched=1 # однозначно своё — вернуть
      else
        conflicts=$((conflicts+1))
        journal restore-conflict "$r" "key=$k current=$c plan=$p original=$o"
      fi
    done
    if [[ $touched -eq 1 ]]; then
      if ! write_state "$r" "$orig"; then
        conflicts=$((conflicts+1))
        journal restore-conflict "$r" "write-failed"
      else
        journal restored "$r" "reason=$reason"
      fi
    fi
  done
  [[ $conflicts -eq 0 ]]
}

# --- Сторож ------------------------------------------------------------------
watchdog_pid() {
  local f="$SNAP_DIR/watchdog.pid"
  if [[ -f "$f" ]]; then cat "$f"; else echo 0; fi
}

watchdog_alive() {
  local p; p="$(watchdog_pid)"
  [[ "$p" != "0" ]] && kill -0 "$p" 2>/dev/null
}

start_watchdog() {
  local deadline_epoch=$(( $(date +%s) + DEADLINE_SEC ))
  mkdir -p "$SNAP_DIR"
  {
    echo "run_id $RUN_ID"
    echo "deadline $deadline_epoch"
    echo "backend $BACKEND"
  } > "$SNAP_DIR/watchdog.info"
  rm -f "$SNAP_DIR/watchdog.pid"
  # Независимый процесс: setsid (новая сессия) где доступен; иначе nohup.
  if command -v setsid >/dev/null 2>&1; then
    setsid nohup bash "$SELF" _watchdog --lab "$LAB" --run-id "$RUN_ID" ${BACKEND:+--backend "$BACKEND"} \
      >> "$SNAP_DIR/watchdog-out.txt" 2>> "$SNAP_DIR/watchdog-err.txt" &
  else
    nohup bash "$SELF" _watchdog --lab "$LAB" --run-id "$RUN_ID" ${BACKEND:+--backend "$BACKEND"} \
      >> "$SNAP_DIR/watchdog-out.txt" 2>> "$SNAP_DIR/watchdog-err.txt" &
  fi
  local wd=$!
  echo "$wd" > "$SNAP_DIR/watchdog.pid"
  sleep 1
  if ! kill -0 "$wd" 2>/dev/null; then
    echo "ОШИБКА: сторож не запустился (PID $wd)" >&2
    exit 1
  fi
  echo "сторож запущен: независимый процесс PID=$wd, срок до $(date -d "@$deadline_epoch" -Is 2>/dev/null || echo "$deadline_epoch")"
}

# --- Режимы ------------------------------------------------------------------
case "$MODE" in
  inspect)
    echo "OS: $(. /etc/os-release && echo "$PRETTY_NAME")"
    echo "run-id: $RUN_ID"
    echo "лаборатория: $LAB"
    [[ -n "$BACKEND" ]] && echo "backend: временный ($BACKEND)"
    for r in $(active_resources); do
      echo "ресурс $r :"
      read_state "$r" | sed 's/^/  /'
    done
    echo "inspect: запись в ОС не выполнялась."
    ;;
  plan)
    echo "План изменений (run-id $RUN_ID):"
    echo "  system_proxy: mode -> manual (тестовый прокси 127.0.0.1:<порт>)."
    echo "  autostart: absent -> present (тестовый .desktop)."
    echo "  Область: пользователь гостя. Восстановление: snapshot -> restore."
    echo "  Запись в ОС только режимом run после --yes."
    ;;
  snapshot)
    snapshot_write
    ;;
  arm)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка — сначала snapshot." >&2; exit 1; }
    rid="$(snapshot_run_id "$RUN_ID")" || { echo "ОШИБКА: нет снимка." >&2; exit 1; }
    [[ "$rid" == "$RUN_ID" ]] || { echo "ОШИБКА: run-id снимка ($rid) != $RUN_ID" >&2; exit 1; }
    if watchdog_alive; then echo "ОШИБКА: сторож уже запущен." >&2; exit 1; fi
    start_watchdog
    echo "восстановление подготовлено: $SNAP_DIR"
    ;;
  run)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка — сначала snapshot." >&2; exit 1; }
    rid="$(snapshot_run_id "$RUN_ID")" || { echo "ОШИБКА: нет снимка." >&2; exit 1; }
    [[ "$rid" == "$RUN_ID" ]] || { echo "ОШИБКА: run-id снимка != $RUN_ID" >&2; exit 1; }
    [[ $YES -eq 1 ]] || { echo "ОШИБКА: run требует --yes (подтверждение записи в ОС)." >&2; exit 1; }
    wd_info="$SNAP_DIR/watchdog.info"
    [[ -f "$wd_info" ]] || { echo "ОШИБКА: сторож не подготовлен — сначала arm." >&2; exit 1; }
    watchdog_alive || { echo "ОШИБКА: сторож отсутствует — запись отклонена." >&2; exit 1; }
    deadline_epoch="$(awk '$1=="deadline"{print $2}' "$wd_info")"
    if [[ "$(date +%s)" -gt "$deadline_epoch" ]]; then echo "ОШИБКА: срок сторожа истёк — запись отклонена." >&2; exit 1; fi
    # Живой контролируемый сервис для прокси: держит порт весь опыт.
    port=0; listener_pid=""
    if [[ -z "$BACKEND" ]]; then
      if ! command -v python3 >/dev/null 2>&1; then
        echo "ОШИБКА: живой сервис прокси недоступен (python3) — запись отклонена." >&2; exit 1
      fi
      port_file="$SNAP_DIR/listener-port.txt"
      rm -f "$port_file"
      python3 -c '
import socket, sys, time
s = socket.socket(); s.bind(("127.0.0.1", 0)); s.listen(1)
open(sys.argv[1], "w").write(str(s.getsockname()[1]))
time.sleep(900)
' "$port_file" &
      listener_pid=$!
      ok=0
      for _ in $(seq 1 25); do [[ -s "$port_file" ]] && { ok=1; break; }; sleep 0.2; done
      if [[ $ok -ne 1 ]]; then
        kill "$listener_pid" 2>/dev/null || true
        echo "ОШИБКА: тестовый сервис недоступен — запись отклонена." >&2; exit 1
      fi
      port="$(cat "$port_file")"
      echo "run-id $RUN_ID: живой тестовый сервис 127.0.0.1:$port (PID $listener_pid)"
      trap '[[ -n "$listener_pid" ]] && kill "$listener_pid" 2>/dev/null || true' EXIT
    fi
    resources="$(active_resources)"
    [[ -n "$RESOURCE" ]] && resources="$RESOURCE"
    for r in $resources; do
      before="$(read_state "$r")"
      # Чужой активный прокси не заменяем.
      if [[ "$r" == "system_proxy" ]]; then
        cur_mode="$(state_get "$before" mode)"; cur_host="$(state_get "$before" host)"
        if [[ "$cur_mode" == "manual" && "$cur_host" != "127.0.0.1" && -n "$cur_host" ]]; then
          echo "ОШИБКА: активен чужой прокси ($cur_host) — сценарий отклонён." >&2; exit 1
        fi
      fi
      # Плановое состояние.
      after="$before"
      case "$r" in
        system_proxy) after="mode=manual"$'\n'"host=127.0.0.1"$'\n'"port=$port" ;;
        autostart) after="state=present" ;;
        selftest) after="SelfTestValue=1" ;;
      esac
      # Намерение до эффекта: run-id, владелец, исходное и плановое.
      journal_planned "$r" "$after"
      apply_state "$r" "$after"
      check="$(read_state "$r")"
      journal effect "$r" "$(printf '%s' "$after" | tr '\n' ';')"
      # Неожиданный эффект: остановка сценария.
      mismatch=0
      while IFS= read -r line; do
        [[ -z "$line" ]] && continue
        k="${line%%=*}"
        state_same "$(state_get "$check" "$k")" "$(state_get "$after" "$k")" || mismatch=1
      done <<< "$after"
      if [[ $mismatch -eq 1 ]]; then echo "ОШИБКА: неожиданный эффект в $r — сценарий остановлен." >&2; exit 1; fi
      if [[ $HOLD_BEFORE_CONFIRM -eq 1 ]]; then sleep "$HOLD"; fi
      journal confirmed "$r" ""
    done
    if [[ $HOLD -gt 0 && $HOLD_BEFORE_CONFIRM -eq 0 ]]; then sleep "$HOLD"; fi
    echo "run: изменения применены и подтверждены повторным чтением."
    ;;
  restore)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка." >&2; exit 1; }
    [[ $YES -eq 1 ]] || { echo "ОШИБКА: restore требует --yes." >&2; exit 1; }
    if restore_pass manual; then
      date -Is > "$SNAP_DIR/restored.flag"
      echo "restore: возврат выполнен (повторный вызов безопасен)."
    else
      echo "restore: есть конфликты — чужие правки сохранены, резерв не удалён." >&2
      exit 1
    fi
    ;;
  verify)
    [[ -f "$SNAP_DIR/snapshot.txt" ]] || { echo "ОШИБКА: нет снимка." >&2; exit 1; }
    echo "verify (run-id $RUN_ID): независимое чтение, diff до/после."
    ok=1
    for r in $(active_resources); do
      expected="$(snapshot_get "$RUN_ID" "$r")"
      current="$(read_state "$r")"
      while IFS= read -r line; do
        [[ -z "$line" ]] && continue
        k="${line%%=*}"
        if ! state_same "$(state_get "$expected" "$k")" "$(state_get "$current" "$k")"; then
          ok=0; echo "  РАСХОЖДЕНИЕ $r.$k : снимок=$(state_get "$expected" "$k") текущее=$(state_get "$current" "$k")"
        fi
      done <<< "$expected"
    done
    if [[ $ok -eq 1 ]]; then
      echo "$RUN_ID" > "$SNAP_DIR/verify.flag"
      echo "verify: состояние совпадает со снимком; сторож снят (verify.flag)."
    else
      echo "verify: есть расхождения — restore не выполнялся или конфликт." >&2
      exit 1
    fi
    ;;
  _watchdog)
    wd_info="$SNAP_DIR/watchdog.info"
    [[ -f "$wd_info" ]] || exit 1
    wd_rid="$(awk '$1=="run_id"{print $2}' "$wd_info")"
    [[ "$wd_rid" == "$RUN_ID" ]] || { journal refuse watchdog-runid-mismatch; exit 1; }
    rid="$(snapshot_run_id "$RUN_ID")" || { journal refuse snapshot-runid-mismatch; exit 1; }
    [[ "$rid" == "$RUN_ID" ]] || { journal refuse snapshot-runid-mismatch; exit 1; }
    echo $$ > "$SNAP_DIR/watchdog.pid"
    deadline_epoch="$(awk '$1=="deadline"{print $2}' "$wd_info")"
    while [[ "$(date +%s)" -lt "$deadline_epoch" ]]; do
      sleep 1
      vf="$SNAP_DIR/verify.flag"
      if [[ -f "$vf" ]]; then
        fid="$(tr -d '[:space:]' < "$vf")"
        if [[ "$fid" == "$RUN_ID" ]]; then exit 0; fi
        journal refuse verify-flag-runid-mismatch
        exit 1
      fi
    done
    # Срок истёк без подтверждения: автономный возврат только своих изменений.
    restore_pass deadline || true
    date -Is > "$SNAP_DIR/watchdog-restored.flag"
    exit 0
    ;;
  selftest)
    # Полный цикл на временном backend: запись в ОС не выполняется.
    ST_LAB="$LAB/selftest/$RUN_ID"
    BACKEND="$ST_LAB/backend"
    mkdir -p "$BACKEND"
    echo "selftest: временный backend $BACKEND (run-id $RUN_ID)"
    SNAP_DIR="$ST_LAB/backups/$RUN_ID"
    JOURNAL="$SNAP_DIR/journal.jsonl"
    VAL_FILE="$BACKEND/SelfTestValue.val"
    FAIL=0
    ok_assert() { if [[ "$1" != "0" ]]; then echo "  ОШИБКА: $2"; FAIL=1; fi; }
    wait_file() { local f="$1" t="$2"; local e=$(( $(date +%s) + t )); while [[ "$(date +%s)" -lt "$e" ]]; do [[ -e "$f" ]] && return 0; sleep 0.2; done; return 1; }
    wait_journal() { local op="$1" t="$2"; local e=$(( $(date +%s) + t )); while [[ "$(date +%s)" -lt "$e" ]]; do if [[ -f "$JOURNAL" ]] && grep -q "op=$op" "$JOURNAL"; then return 0; fi; sleep 0.2; done; return 1; }
    st_args=(--lab "$ST_LAB" --run-id "$RUN_ID" --backend "$BACKEND")
    # 1. Сухой прогон: plan не пишет; snapshot фиксирует отсутствие.
    bash "$SELF" plan "${st_args[@]}" >/dev/null
    ok_assert "$([[ ! -e "$VAL_FILE" ]] && echo 0 || echo 1)" "plan записал в backend"
    bash "$SELF" snapshot "${st_args[@]}" >/dev/null
    ok_assert "$([[ -f "$SNAP_DIR/snapshot.txt" ]] && echo 0 || echo 1)" "snapshot не сохранён"
    # 2. arm: независимый сторож с коротким сроком.
    bash "$SELF" arm "${st_args[@]}" --deadline-sec 10 >/dev/null
    ok_assert "$([[ -f "$SNAP_DIR/watchdog.pid" ]] && echo 0 || echo 1)" "сторож не запущен"
    wd_pid="$(cat "$SNAP_DIR/watchdog.pid")"
    ok_assert "$(kill -0 "$wd_pid" 2>/dev/null && echo 0 || echo 1)" "сторож не жив"
    # 3. Падение контроллера после подтверждённого изменения: сторож возвращает сам.
    bash "$SELF" run --yes --hold 20 "${st_args[@]}" >/dev/null 2>&1 &
    child=$!
    ok_assert "$(wait_journal confirmed 15 && echo 0 || echo 1)" "контроллер не дошёл до confirmed"
    kill "$child" 2>/dev/null || true; wait "$child" 2>/dev/null || true
    ok_assert "$(wait_file "$SNAP_DIR/watchdog-restored.flag" 15 && echo 0 || echo 1)" "сторож не вернул состояние к сроку"
    ok_assert "$([[ ! -e "$VAL_FILE" ]] && echo 0 || echo 1)" "после падения контроллера значение не возвращено"
    # 4. Двойной restore безопасен.
    bash "$SELF" restore --yes "${st_args[@]}" >/dev/null 2>&1
    bash "$SELF" restore --yes "${st_args[@]}" >/dev/null 2>&1
    ok_assert "$([[ ! -e "$VAL_FILE" ]] && echo 0 || echo 1)" "двойной restore изменил состояние"
    # 5. Вмешательство извне: чужое значение сохраняется (новый run-id, намерения нет).
    FOREIGN_ID="${RUN_ID}-foreign"
    bash "$SELF" snapshot --lab "$ST_LAB" --run-id "$FOREIGN_ID" --backend "$BACKEND" >/dev/null
    printf foreign > "$VAL_FILE"
    rc=0; bash "$SELF" restore --yes --lab "$ST_LAB" --run-id "$FOREIGN_ID" --backend "$BACKEND" >/dev/null 2>&1 || rc=$?
    ok_assert "$([[ $rc -ne 0 ]] && echo 0 || echo 1)" "restore при чужом значении не отказал"
    ok_assert "$([[ "$(cat "$VAL_FILE" 2>/dev/null)" == "foreign" ]] && echo 0 || echo 1)" "чужая правка потеряна"
    rm -f "$VAL_FILE"
    # 6. Просроченный run-id сторожа: отказ без изменений.
    rc=0; bash "$SELF" _watchdog --lab "$ST_LAB" --run-id wrong-run-id --backend "$BACKEND" >/dev/null 2>&1 || rc=$?
    ok_assert "$([[ $rc -ne 0 ]] && echo 0 || echo 1)" "сторож с чужим run-id не отказал"
    # 7. Пропажа сторожа: run отклоняет запись.
    kill "$wd_pid" 2>/dev/null || true; sleep 0.3
    rc=0; bash "$SELF" run --yes "${st_args[@]}" >/dev/null 2>&1 || rc=$?
    ok_assert "$([[ $rc -ne 0 ]] && echo 0 || echo 1)" "run при мёртвом стороже не отказал"
    ok_assert "$([[ ! -e "$VAL_FILE" ]] && echo 0 || echo 1)" "run при мёртвом стороже записал в backend"
    # 8. Сбой до записи подтверждения: сторож возвращает однозначно своё.
    rm -f "$SNAP_DIR/watchdog-restored.flag"
    mv "$JOURNAL" "$ST_LAB/journal-steps1-7.jsonl" 2>/dev/null || true
    bash "$SELF" arm "${st_args[@]}" --deadline-sec 10 >/dev/null
    bash "$SELF" run --yes --hold-before-confirm --hold 20 "${st_args[@]}" >/dev/null 2>&1 &
    child2=$!
    ok_assert "$(wait_journal effect 15 && echo 0 || echo 1)" "контроллер не дошёл до effect"
    kill "$child2" 2>/dev/null || true; wait "$child2" 2>/dev/null || true
    ok_assert "$(wait_file "$SNAP_DIR/watchdog-restored.flag" 15 && echo 0 || echo 1)" "сторож не вернул состояние после сбоя до подтверждения"
    ok_assert "$([[ ! -e "$VAL_FILE" ]] && echo 0 || echo 1)" "значение не возвращено после сбоя до подтверждения"
    if [[ $FAIL -eq 1 ]]; then
      echo "selftest: ЕСТЬ ОШИБКИ (каталог сохранён для разбора)." >&2
      exit 1
    fi
    echo "selftest: все проверки пройдены; запись в системные ресурсы не выполнялась."
    echo "каталог доказательств: $ST_LAB"
    ;;
  *)
    echo "использование: bash tools/lab/omarchy.sh <inspect|plan|snapshot|arm|run|restore|verify|selftest> [--lab каталог] [--run-id id] [--yes] [--backend каталог] [--deadline-sec N] [--hold N] [--hold-before-confirm] [--resource имя]" >&2
    exit 2
    ;;
esac
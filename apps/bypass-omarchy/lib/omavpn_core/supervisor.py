"""Цикл агента: реальные данные дашборда (Ф1a), режим «только чтение».

Что делает супервизор:

* раз в ``status_interval`` (30 с) собирает **тяжёлый** статус через
  :mod:`status` и раскладывает секции по снапшоту, затем пересчитывает
  производные поля (:func:`state.derive`) и сетевую карту
  (:func:`netmap.build_map`); полный сбор не учащается;
* раз в ``liveness_interval`` (5 с) снимает **дешёвую** локальную доступность
  (:mod:`liveness`): pid-файлы, ``/proc`` и готовый кэш снапшота, без
  ``fork``/``exec`` и без сети. Результат лежит в ``state.liveness``;
* если включён opt-in ``settings.local_recovery`` и VPN уверенно мёртв
  несколько проверок подряд, агент один раз вызывает существующее действие
  ``vpn.restart`` под тем же ``flock``, что и ``omavpn-guard``. По умолчанию
  флаг выключен: агент только показывает статус;
* раз в секунду в **отдельном** daemon-потоке снимает трафик
  (:class:`traffic.TrafficSampler`) и шлёт событие ``traffic``; в ``state``
  точка попадает на ближайшем тике;
* health — только если ``health_enabled`` и прошёл ``health_interval``
  (по умолчанию 600 с). Тяжёлая проба идёт в фоне, чтобы не блокировать цикл;
* журнал действий — раз в ``activity_interval`` (30 с);
* FSM надзора (Ф4b) — на каждом тике: намерение из ``settings``, свежий
  ``health`` и ``tick`` дают :class:`~omavpn_core.fsm.Decision`. Действия
  выполняются **только** через инъектируемый словарь ``actions`` и только при
  ``dry_run=False``; по умолчанию ``dry_run=True`` — решение попадает в
  ``state.fsm.decision``, но система не трогается. ``needs_privileges`` —
  флаг в состоянии, никакого ``pkexec`` из цикла;
* память сети (Ф4b) — только чтение ``zapret-autotune`` через :mod:`netmem`;
* ``state.json`` пишется только при реальной смене содержимого, ``rev``
  растёт только тогда же; события ``state``/``health``/``activity`` — по
  факту изменения.

Старых отдельных heal-путей здесь нет и не должно появляться: единственный
владелец действий — FSM (``actions``). Health-проба идёт с
``--health-json`` (``heal_vpn=False``), поэтому чтение статуса ничего не лечит.
"""

from __future__ import annotations

import logging
import os
import random
import threading
import time
from pathlib import Path
from typing import Any, Callable

from . import (
    activity,
    config,
    diagnose,
    fsm,
    history,
    liveness,
    netmap,
    netmem,
    paths,
    secrets,
    state,
    status,
    traffic,
    updater,
    wizard,
)
from .events import EventBus, state_event

__all__ = [
    "Supervisor",
    "DEFAULT_REFRESH",
    "STATUS_SECTIONS",
    "LOG_MAX_BYTES",
    "default_actions",
    "action_ok",
    "rotate_log",
]

log = logging.getLogger("omavpn.supervisor")

#: Период основного цикла supervisor (тик) по умолчанию.
DEFAULT_REFRESH = 5.0
#: Период тяжёлого сбора статуса. Раньше он совпадал с тиком (5 с) и запускал
#: несколько процессов каждые 5 секунд. Быстрый контроль теперь делает
#: :mod:`liveness`; полный сбор остаётся прежним по содержанию, но реже —
#: чаще его никто не вызывает.
DEFAULT_STATUS_INTERVAL = 30.0
#: Период дешёвой локальной проверки доступности.
DEFAULT_LIVENESS_INTERVAL = 5.0
#: Период сэмплера трафика.
DEFAULT_TRAFFIC_INTERVAL = 1.0
#: Период health-проб (сеть): 10 минут.
DEFAULT_HEALTH_INTERVAL = 600.0
#: Период чтения журнала действий.
DEFAULT_ACTIVITY_INTERVAL = 30.0
#: Перепровод health при плохом уровне: один отчёт — ещё не приговор.
HEALTH_BAD_RECHECK = 120.0
#: Сколько подряд идущих разных отчётов плохого уровня нужно, чтобы лечить.
HEALTH_BAD_CONFIRM = 2
#: Прежние имена (совместимость со старыми ссылками).
HEALTH_DOWN_RECHECK = HEALTH_BAD_RECHECK
HEALTH_DOWN_CONFIRM = HEALTH_BAD_CONFIRM
#: Порог ротации ``agent.log``: 256 КБ (G8). Старый лог уходит в ``.1``.
LOG_MAX_BYTES = 256 * 1024

#: Быстрое восстановление: сколько подряд проверок должны увидеть мёртвый VPN.
RECOVERY_CONFIRM = 3
#: Пауза после успешного восстановления: не дёргать туннель на каждом флапе.
RECOVERY_COOLDOWN = 600.0
#: Экспоненциальная пауза после неудачных попыток (как у guard/FSM).
RECOVERY_BACKOFF_BASE = 600.0
RECOVERY_BACKOFF_FACTOR = 2.0
RECOVERY_BACKOFF_CAP = 3600.0


def rotate_log(path: str | os.PathLike[str], max_bytes: int = LOG_MAX_BYTES) -> bool:
    """Переименовать разросшийся лог в ``<имя>.1``. ``True`` — ротация была.

    Вызывается до открытия файла на запись: держать два открытых дескриптора
    на одном логе нельзя, иначе старые строки продолжат писаться в ``.1``.
    Предыдущий ``.1`` перезаписывается: храним один архив, как в Windows.
    """
    target = Path(path)
    try:
        if target.stat().st_size <= max(0, int(max_bytes)):
            return False
    except OSError:
        return False
    try:
        os.replace(target, target.with_name(target.name + ".1"))
    except OSError:
        return False
    return True

#: Секции, которые приходят из :func:`status.collect_state`.
STATUS_SECTIONS = (
    "vpn",
    "zapret",
    "tgwsproxy",
    "health",
    "route_audit",
    "routes",
    "refilter",
    "updates",
    "direct",
)

Collector = Callable[..., dict]
Action = Callable[[], Any]


def default_actions() -> dict[str, Action]:
    """Реальные действия агента. Вызываются только при ``dry_run=False``.

    Импорт :mod:`vpn` ленивый: при ``dry_run=True`` (умолчание) модуль не нужен
    и ни один процесс не запускается. ``switch_server`` — подбор лучшей пары;
    это долгая операция, поэтому включать её стоит осознанно.
    """
    from . import vpn

    def switch_server() -> Any:
        """Смена сервера: ``ok`` только если CLI действительно применил выбор."""
        result = vpn.best()
        if isinstance(result, dict) and result.get("ok") and not result.get("applied", False):
            # Нашли лучшую пару, но настройки/переподключение не применились:
            # для FSM это неудача, иначе счётчик неудач сбросится впустую.
            failed = dict(result)
            failed["ok"] = False
            failed["error"] = result.get("error") or "лучшая нода не применена"
            return failed
        return result

    return {
        "start": lambda: vpn.on(),
        "stop": lambda: vpn.off(),
        "heal": lambda: vpn.restart(),
        "switch_server": switch_server,
    }


def action_ok(result: Any) -> bool:
    """Привести ответ действия к ``bool``. ``None`` — «выполнено без ошибки».

    Действия :mod:`vpn` возвращают ``{"ok": bool, ...}``; тестовые фейки могут
    вернуть ``True``/``False`` или ``None``. Исключение обрабатывает
    вызывающий и превращает в ``ok=False``.
    """
    if isinstance(result, dict):
        return bool(result.get("ok", False))
    if result is None:
        return True
    return bool(result)


def _as_float(value: Any, default: float = 0.0) -> float:
    if isinstance(value, bool):
        return default
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def _as_int(value: Any, default: int = 0) -> int:
    if isinstance(value, bool):
        return default
    try:
        return int(value)
    except (TypeError, ValueError):
        return default


def _net_signature(net: Any) -> tuple[Any, ...] | None:
    """Поля сети, из-за которых стоит писать state (без ``age``)."""
    if not isinstance(net, dict):
        return None
    return (
        net.get("key", ""),
        net.get("iface", ""),
        net.get("strategy", ""),
        net.get("source", ""),
    )


def _dedupe(items: list[Any]) -> list[Any]:
    seen: set[Any] = set()
    out: list[Any] = []
    for item in items:
        key = item if isinstance(item, str) else repr(item)
        if key in seen:
            continue
        seen.add(key)
        out.append(item)
    return out


#: Поля ошибок, в которые может попасть текст команды со ссылкой или UUID.
_ERROR_FIELDS = ("last_error", "settings_error", "privileges_reason")


def _redact_snapshot(snapshot: dict[str, Any]) -> None:
    """Маскировать секреты в строках ошибок и журнале перед записью state.

    ``state.json`` читает панель и человек; ``vless://``, UUID и ключи REALITY
    не должны попадать даже в отладочный текст упавшей команды. Полный
    ``redact_obj`` по снапшоту не нужен: черновик телеграм-конфига и route
    overrides сюда не кладутся.
    """
    vpn = snapshot.get("vpn")
    if isinstance(vpn, dict):
        for key in _ERROR_FIELDS:
            value = vpn.get(key)
            if isinstance(value, str) and value:
                vpn[key] = secrets.redact_text(value)
    fsm_state = snapshot.get("fsm")
    if isinstance(fsm_state, dict):
        record = fsm_state.get("last_action")
        if isinstance(record, dict) and isinstance(record.get("error"), str):
            record["error"] = secrets.redact_text(record["error"])
    degraded = snapshot.get("degraded")
    if isinstance(degraded, list):
        snapshot["degraded"] = [
            secrets.redact_text(item) if isinstance(item, str) else item
            for item in degraded
        ]
    activity = snapshot.get("activity")
    if isinstance(activity, list):
        for row in activity:
            if isinstance(row, dict) and isinstance(row.get("text"), str):
                row["text"] = secrets.redact_text(row["text"])


class Supervisor:
    """Периодический цикл агента. Один экземпляр на процесс."""

    def __init__(
        self,
        root: str | os.PathLike[str] | None = None,
        *,
        bus: EventBus | None = None,
        jobs: Any = None,
        refresh: float = DEFAULT_REFRESH,
        status_enabled: bool = True,
        health_enabled: bool = True,
        traffic_enabled: bool = True,
        liveness_enabled: bool = True,
        status_interval: float | None = None,
        liveness_interval: float = DEFAULT_LIVENESS_INTERVAL,
        liveness_jitter: float = 0.0,
        traffic_interval: float = DEFAULT_TRAFFIC_INTERVAL,
        health_interval: float = DEFAULT_HEALTH_INTERVAL,
        activity_interval: float = DEFAULT_ACTIVITY_INTERVAL,
        collector: Collector | None = None,
        probe: Callable[..., dict] | None = None,
        sampler: Any = None,
        journal: Any = None,
        fsm_instance: fsm.GuardFSM | None = None,
        fsm_policy: fsm.GuardPolicy | None = None,
        clock: Callable[[], float] | None = None,
        mono_clock: Callable[[], float] | None = None,
        recovery_enabled: bool | None = None,
        recovery_action: Callable[[], Any] | None = None,
        recovery_confirm: int = RECOVERY_CONFIRM,
        recovery_cooldown: float = RECOVERY_COOLDOWN,
        recovery_backoff_base: float = RECOVERY_BACKOFF_BASE,
        recovery_backoff_factor: float = RECOVERY_BACKOFF_FACTOR,
        recovery_backoff_cap: float = RECOVERY_BACKOFF_CAP,
        actions: dict[str, Action] | None = None,
        dry_run: bool = True,
        privileges: bool = False,
        privileges_reason: str = "",
        net_snapshot: Callable[..., dict] | None = None,
        rng: random.Random | None = None,
    ) -> None:
        self.root = root
        self.bus = bus if bus is not None else EventBus()
        self.jobs = jobs
        self.refresh = max(0.1, float(refresh))
        self.status_enabled = bool(status_enabled)
        self.health_enabled = bool(health_enabled)
        self.traffic_enabled = bool(traffic_enabled)
        self.liveness_enabled = bool(liveness_enabled)
        # Тяжёлый сбор по умолчанию реже тика: 5-секундную сетку закрывает
        # liveness. Явный status_interval по-прежнему главнее.
        self.status_interval = max(
            0.1,
            float(DEFAULT_STATUS_INTERVAL if status_interval is None else status_interval),
        )
        self.liveness_interval = max(0.5, float(liveness_interval))
        self.liveness_jitter = max(0.0, float(liveness_jitter))
        self._probe = probe or liveness.probe
        self._mono = mono_clock or time.monotonic
        self._rng = rng or random.Random()
        self._next_liveness = 0.0
        self._last_status_mono = 0.0
        self._last_live: dict[str, Any] | None = None
        self._last_live_mono = 0.0
        #: Был ли свежий probe в текущем тике. Пересчёт серии по старому
        #: измерению запрещён: иначе одно наблюдение выдаётся за серию.
        self._liveness_probed_now = False
        self._live_dead_streak = 0
        self._live_dead_since = 0.0
        self._live_dead_last = 0.0
        self._live_notice_sent = False
        #: Generation сессии, для которой notice уже отправлен. Новый явный on
        #: (новая generation) перевзводит уведомление, продолжающийся dead — нет.
        self._notice_generation = ""
        self._recovery_override = recovery_enabled
        self._recovery_action = recovery_action
        self.recovery_confirm = max(1, int(recovery_confirm))
        self.recovery_cooldown = max(0.0, float(recovery_cooldown))
        self.recovery_backoff_base = max(0.0, float(recovery_backoff_base))
        self.recovery_backoff_factor = max(1.0, float(recovery_backoff_factor))
        self.recovery_backoff_cap = max(0.0, float(recovery_backoff_cap))
        self._recovery_fail_streak = 0
        self._recovery_last_mono = 0.0
        self._recovery_last_wall = 0.0
        self._recovery_next_mono = 0.0
        self._recovery_last_record: dict[str, Any] | None = None
        self._recovery_note = ""
        self._recovery_running = False
        self.traffic_interval = max(0.1, float(traffic_interval))
        self.health_interval = max(1.0, float(health_interval))
        self.activity_interval = max(0.5, float(activity_interval))

        self._collector: Collector = collector or status.collect_state
        self._sampler = sampler
        if self._sampler is None and self.traffic_enabled:
            # База «за сутки» живёт в state, чтобы перезапуск агента её не терял.
            self._sampler = traffic.TrafficSampler(
                day_file=paths.state_dir(root) / "traffic_day.json"
            )
        self._journal = journal if journal is not None else activity.ActivityJournal(root)

        # --- FSM надзора (Ф4b) ------------------------------------------
        self.dry_run = bool(dry_run)
        self.fsm = (
            fsm_instance
            if fsm_instance is not None
            else fsm.GuardFSM(
                desired="on", policy=fsm_policy, clock=clock, dry_run=dry_run
            )
        )
        # Режим наблюдения принадлежит супервизору: даже инъектированный FSM
        # не должен взводить дедлайны, если действия выполняет не он.
        self.fsm.dry_run = bool(dry_run)
        if privileges:
            self.fsm.set_privileges_required(True, privileges_reason)
        if actions is not None:
            self.actions: dict[str, Action] = dict(actions)
        elif self.dry_run:
            self.actions = {}
        else:
            self.actions = default_actions()
        self.last_action: dict[str, Any] | None = None
        self._net_snapshot = net_snapshot or netmem.snapshot
        self._tick_lock = threading.Lock()

        self.last_error = ""
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._traffic_thread: threading.Thread | None = None
        self._health_thread: threading.Thread | None = None
        self._lock = threading.RLock()
        self._last_status = 0.0
        self._last_activity = 0.0
        self._last_health = 0.0
        self._pending_health: dict | None = None
        #: Подтверждение плохого health: сколько разных отчётов подряд и какой.
        self._health_down_streak = 0
        self._health_down_checked = 0.0
        self._health_bad_level = ""
        self._fsm_bootstrapped = False

    # --- публикация после установки ---------------------------------------
    def publish_updates(self, now: float | None = None) -> bool:
        """Сразу записать свежую секцию ``updates`` в снапшот.

        Зовётся API после удачной установки: кэш обновлений и
        ``versions.json`` уже записаны, но статус пересобирается только раз в
        ``status_interval`` (30 с), и панель после «Обновить» показывала бы
        «доступно» до ручной проверки. Форму панели берём из
        :func:`updater.cached` (он сверяется с ``versions.json``), пишем под
        tick-lock, чтобы не спорить с фоновым сбором. Сети не касаемся.
        """
        with self._tick_lock:
            moment = time.time() if now is None else float(now)
            snapshot = state.load_state(self.root)
            settings = config.load_settings(self.root).data
            state.merge_intent(snapshot, settings)
            try:
                fresh = updater.cached(self.root)
            except OSError:
                return False
            try:
                checked = float(fresh.get("checked") or 0)
            except (TypeError, ValueError):
                checked = 0.0
            if checked <= 0:
                return False
            section = status._compat_updates(fresh)
            if snapshot.get("updates") == section:
                return False
            snapshot["updates"] = section
            state.derive(snapshot, settings, now=moment)
            _redact_snapshot(snapshot)
            changed = state.save_state(snapshot, self.root)
            if changed:
                log.debug("updates опубликованы: rev=%s", snapshot.get("rev"))
                self.bus.emit(state_event(snapshot))
            return changed

    # --- один шаг ---------------------------------------------------------
    def tick(self, now: float | None = None) -> bool:
        """Один цикл. ``True`` — снапшот изменился и записан.

        Блокировка не даёт ручному ``guard.tick`` из API и фоновому циклу
        выполнить действия одновременно (один владелец — FSM).
        """
        with self._tick_lock:
            return self._tick(now)

    def _tick(self, now: float | None = None) -> bool:
        moment = time.time() if now is None else float(now)
        loaded = config.load_settings(self.root)
        settings = loaded.data
        snapshot = state.load_state(self.root)
        state.merge_intent(snapshot, settings)

        # degraded — производная от текущего сбора, а не накопительный журнал.
        # Раньше одна разовая ошибка bypass-status оставалась в state.json
        # навсегда: список переносили из прошлого снапшота и чистили только
        # settings_error/status. При удачном сборе список должен исчезнуть.
        status_due = self.status_enabled and (
            self._last_status <= 0 or moment - self._last_status >= self.status_interval
        )
        degraded = (
            [] if status_due else
            [item for item in (snapshot.get("degraded") or [])
             if item not in ("settings_error", "status")]
        )
        if not loaded.ok:
            degraded.append("settings_error")

        # --- статус (только чтение) --------------------------------------
        if status_due:
            fresh = self._safe_collect(settings, health=False)
            # Попытка и успех — разные вещи. ``_last_status`` двигается всегда,
            # чтобы неудача не вызывала retry-storm каждые 5 с. А возраст
            # zapret-кэша считается только от ПОСЛЕДНЕГО ВАЛИДНОГО сбора:
            # иначе старый state.json после неудачи навсегда выглядел бы свежим.
            self._last_status = moment
            if fresh is None:
                degraded.append("status")
            else:
                self._last_status_mono = self._mono()
                for key in STATUS_SECTIONS:
                    if key in fresh:
                        snapshot[key] = fresh[key]
                degraded.extend(fresh.get("degraded") or [])
                # Карта путей — производная от status/settings, без сети.
                snapshot["netmap"] = netmap.build_map(snapshot, settings)

        # --- health, доехавший из фонового потока ------------------------
        pending = self._take_pending_health()
        health_changed = False
        if pending is not None:
            health_changed = pending != snapshot.get("health")
            snapshot["health"] = pending

        # --- быстрая локальная доступность (5 с, без процессов) -----------
        self._liveness_probed_now = False
        self._update_liveness(snapshot, settings, moment)

        # --- FSM надзора и память сети (Ф4b) -----------------------------
        self._update_health_confirmation(snapshot, moment)
        self._apply_fsm(snapshot, moment)
        # Уведомление/будущее безопасное действие — строго после FSM: если он
        # уже выдал действие, быстрый путь не вмешивается.
        self._maybe_local_recovery(snapshot, settings, moment)
        self._apply_net(snapshot, moment)
        self._apply_diagnose(snapshot, settings)
        self._apply_wizard(snapshot, settings, moment)

        # --- журнал действий ---------------------------------------------
        activity_changed = False
        if moment - self._last_activity >= self.activity_interval:
            rows = self._safe_activity()
            self._last_activity = moment
            if rows is not None and rows != snapshot.get("activity"):
                snapshot["activity"] = rows
                activity_changed = True

        self._apply_history(snapshot, time.time() if now is None else moment)

        # --- трафик: последняя точка сэмплера ----------------------------
        if self._sampler is not None and self.traffic_enabled:
            snapshot["traffic"] = self._sampler.snapshot()

        self._sync_jobs(snapshot)
        state.derive(snapshot, settings, now=moment)
        snapshot["degraded"] = _dedupe(degraded)
        _redact_snapshot(snapshot)

        changed = state.save_state(snapshot, self.root)
        if changed:
            log.debug("state.json обновлён: rev=%s", snapshot.get("rev"))
            self.bus.emit(state_event(snapshot))
        if health_changed:
            self.bus.emit(
                {
                    "type": "health",
                    "level": snapshot.get("health", {}).get("level", "unknown"),
                    "verdict": snapshot.get("health", {}).get("verdict", "unknown"),
                    "checked": snapshot.get("health", {}).get("checked", 0),
                    "items": snapshot.get("health", {}).get("items", []),
                }
            )
        if activity_changed:
            self.bus.emit(
                {"type": "activity", "entries": list(snapshot.get("activity") or [])[:5]}
            )

        self._maybe_start_health(
            settings, moment, str(snapshot.get("health", {}).get("level", "unknown"))
        )
        return changed

    # --- здоровье: свежесть и подтверждение down --------------------------
    def _health_view(
        self, snapshot: dict[str, Any], moment: float
    ) -> tuple[str, float, bool]:
        """``(уровень, checked, свежий)`` по секции health.

        Свежесть та же, что у FSM (``2 * health_minutes``), плюс явный флаг
        ``stale`` от источника: кэш bypass-status живёт 15 минут и может
        держать разовый ``down`` дольше, чем ему можно верить.
        """
        health = snapshot.get("health") if isinstance(snapshot.get("health"), dict) else {}
        verdict = str(health.get("verdict", "") or "").strip().lower()
        level = str(health.get("level", "unknown") or "unknown").strip().lower()
        if verdict == "tuning":
            # Autotune zapret — штатный процесс: ни лечить, ни желтить бар.
            level = "ok"
        if level not in fsm.HEALTH_LEVELS:
            level = "unknown"
        checked = _as_float(health.get("checked"), 0.0)
        stale = bool(health.get("stale", False))
        fresh = bool(
            checked > 0
            and not stale
            and (moment - checked) < self.fsm.policy.freshness()
        )
        return level, checked, fresh

    def _update_health_confirmation(self, snapshot: dict[str, Any], moment: float) -> None:
        """Считать разные отчёты плохого уровня подряд, не накручивая один.

        Подтверждение общее для ``down`` и ``degraded``: разовый флап пробы
        (Telegram через прокси, троттлинг YouTube) не должен запускать restart.
        Серия считается по паре ``(level, checked)``; ``ok``/``unknown`` или
        смена уровня её сбрасывают.
        """
        level, checked, fresh = self._health_view(snapshot, moment)
        if not fresh or level in ("ok", "unknown"):
            self._health_down_streak = 0
            self._health_down_checked = 0.0
            self._health_bad_level = ""
            return
        if checked == self._health_down_checked and level == self._health_bad_level:
            return  # тот же отчёт повторно не считаем
        if (
            level == self._health_bad_level
            and self._health_down_checked > 0
            and checked > self._health_down_checked
        ):
            self._health_down_streak += 1
        else:
            # Новый уровень (в том числе лучше) — серия начинается заново.
            self._health_down_streak = 1
        self._health_down_checked = checked
        self._health_bad_level = level

    def _fsm_health_level(self, snapshot: dict[str, Any], moment: float) -> str:
        """Уровень для FSM: плохой — только после подтверждения двумя отчётами."""
        level, _checked, fresh = self._health_view(snapshot, moment)
        if not fresh:
            return "unknown"
        if level in ("down", "degraded"):
            if (
                self._health_bad_level != level
                or self._health_down_streak < HEALTH_BAD_CONFIRM
            ):
                return "unknown"
        return level

    # --- FSM надзора ------------------------------------------------------
    def set_privileges(self, required: bool, reason: str = "") -> None:
        """Отметить нехватку прав без вызова ``pkexec`` (кнопка у человека)."""
        self.fsm.set_privileges_required(required, reason)

    def _apply_fsm(self, snapshot: dict[str, Any], moment: float) -> None:
        """Скормить FSM намерение и свежий health, выполнить его решение.

        Порядок важен: ``set_desired`` может выдать start/stop, ``update_health``
        — heal, ``tick`` — дедлайн/повтор. Действий за тик не больше одного:
        FSM после выдачи действия находится в CONNECTING/HEALING/STOPPING и
        второго не отдаст.
        """
        intent = snapshot.get("intent") if isinstance(snapshot.get("intent"), dict) else {}
        desired = "off" if str(intent.get("desired", "on")) == "off" else "on"
        self.fsm.set_heal_enabled(bool(intent.get("autoheal", True)))

        if not self._fsm_bootstrapped:
            self._fsm_bootstrapped = True
            vpn_section = snapshot.get("vpn")
            vpn_state = (
                str(vpn_section.get("state", "")) if isinstance(vpn_section, dict) else ""
            )
            if vpn_state in ("on", "partial"):
                # Туннель уже поднят: ``omavpn on`` — это off+on, рестарт не нужен.
                self.fsm.adopt_running(now=moment)

        decisions = [
            self.fsm.set_desired(desired, now=moment),
        ]

        _level, checked, fresh = self._health_view(snapshot, moment)
        fsm_level = self._fsm_health_level(snapshot, moment)
        decisions.append(
            self.fsm.update_health(
                fsm_level,
                checked_at=checked if fresh else 0.0,
                now=moment,
            )
        )
        decisions.append(self.fsm.tick(moment))

        decision = next((item for item in decisions if item.kind), decisions[-1])
        # Все три вызова пишут last_reason; в состоянии оставляем то решение,
        # которое реально выбрано.
        self.fsm.last_reason = decision.reason

        if decision.kind in fsm.ACTION_KINDS:
            if not self.dry_run:
                self.last_action = self._run_action(decision.kind, moment)
            # dry_run: решение видно в state.fsm.decision, действий нет.
        elif decision.kind == "needs_privileges":
            vpn_section = snapshot.setdefault("vpn", {})
            if isinstance(vpn_section, dict):
                vpn_section["needs_privileges"] = True
                vpn_section["privileges_reason"] = decision.reason
        elif not self.fsm.needs_privileges:
            vpn_section = snapshot.get("vpn")
            if isinstance(vpn_section, dict):
                vpn_section["needs_privileges"] = False
                vpn_section.pop("privileges_reason", None)

        fsm_state = self.fsm.to_state_dict(now=moment)
        fsm_state["decision"] = {
            "kind": decision.kind,
            "reason": decision.reason,
            "deadline": decision.deadline,
        }
        fsm_state["dry_run"] = self.dry_run
        fsm_state["last_action"] = self.last_action
        snapshot["fsm"] = fsm_state

    def _run_action(self, kind: str, moment: float) -> dict[str, Any]:
        """Вызвать ровно один инъектированный callback и отдать результат FSM.

        ``moment`` — время решения; результат фиксируем по часам FSM уже после
        действия: долгий ``switch_server`` не должен «завершаться» в прошлом
        (иначе backoff начинается раньше, чем закончилась попытка).
        """
        callback = self.actions.get(kind)
        if callback is None:
            ok = False
            error = f"нет callback для действия {kind}"
        else:
            error = ""
            result: Any = None
            try:
                result = callback()
                ok = action_ok(result)
            except Exception as exc:  # действие не должно ронять цикл
                ok = False
                error = f"{type(exc).__name__}: {exc}"
                log.exception("действие %s упало", kind)
            # Действие может вернуть {"ok": False, "error": "..."} без
            # исключения: раньше текст терялся, и в state/json оставалось
            # пустое «ошибка ()». Берём первую непустую строку-объяснение.
            if not ok and not error and isinstance(result, dict):
                for key in ("error", "last_error", "message"):
                    value = result.get(key)
                    if isinstance(value, str) and value.strip():
                        error = value.strip()
                        break
        finished = self.fsm.now()
        self.fsm.action_result(kind, ok, now=finished)
        record: dict[str, Any] = {
            "kind": kind,
            "ok": bool(ok),
            "at": float(finished),
            "started": float(moment),
        }
        if error:
            record["error"] = error[:300]
        log.info("действие %s: %s", kind, "ok" if ok else f"ошибка ({error})")
        return record

    # --- быстрая локальная доступность ------------------------------------
    def _recovery_is_enabled(self, settings: dict[str, Any]) -> bool:
        """Opt-in: конструктор (тесты) главнее, иначе — ``settings.local_recovery``."""
        if self._recovery_override is not None:
            return bool(self._recovery_override)
        return bool(settings.get("local_recovery", False))

    def _recovery_action_for(self) -> Action | None:
        """Единственный разрешённый путь: ``vpn.on`` текущего профиля.

        Это ``actions["start"]`` из существующего набора — не ``heal`` и не
        ``switch_server``. ``vpn.on`` не подбирает сервер, не зовёт heal и не
        делает route scans: берёт текущие настройки. Внешние проверки внутри
        ``_cmd_on`` допустимы только после этой единичной opt-in операции, но
        не на 5-секундном тике.
        """
        if self._recovery_action is not None:
            return self._recovery_action
        return self.actions.get("start")

    def _recovery_view(
        self,
        enabled: bool,
        mono: float,
        moment: float,
        settings: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        """Стабильное представление для ``state.liveness.recovery``.

        Секунды и счётчик подтверждений сюда не попадают: иначе ``rev`` рос бы
        на каждой 5-секундной проверке. Меняются только состояние и причина.
        """
        live_vpn = (self._last_live or {}).get("vpn")
        session = (self._last_live or {}).get("session")
        session = session if isinstance(session, dict) else {}
        if not enabled:
            state, note = "disabled", "быстрое восстановление не включено"
        elif self.dry_run:
            state, note = "read-only", "read-only: действия запрещены"
        elif self.fsm.needs_privileges:
            state, note = "needs_privileges", "нужны права — автоматический старт не выполняю"
        elif self._recovery_action_for() is None:
            state, note = (
                "observe",
                "нет локального действия восстановления — только наблюдение",
            )
        elif live_vpn != "dead":
            state, note = "watching", "уверенной мёртвости нет"
        elif self._recovery_running:
            state, note = "running", "действие уже выполняется"
        elif self._recovery_fail_streak > 0 and mono < self._recovery_next_mono:
            # Фактическое ожидание важнее любого прошлого note.
            state, note = "backoff", "пауза после неудачной попытки"
        elif mono < self._recovery_next_mono:
            state, note = "cooldown", "пауза после предыдущей попытки"
        elif self._live_dead_streak < self.recovery_confirm:
            state, note = "confirming", "подтверждаю устойчивое отсутствие"
        elif settings is not None and not bool(settings.get("autoheal", True)):
            state, note = "blocked", "autoheal=false — только наблюдение"
        elif settings is not None and str(settings.get("desired_mode", "on")) != "on":
            state, note = "blocked", "намерение не on — не стартую"
        elif not (
            session.get("state") == "on"
            and str(session.get("generation") or "")
        ):
            state, note = (
                "no_session",
                "нет разрешённой сессии — только наблюдение до явного on",
            )
        elif settings is not None and (
            _as_int(session.get("profile_index"), -1)
            != _as_int(settings.get("profile_index"), 0)
            or _as_int(session.get("node_index"), -2)
            != _as_int(settings.get("node_index"), -1)
            or str(session.get("mode") or "") != str(settings.get("mode") or "tun")
        ):
            state, note = (
                "blocked",
                "профиль/нода/режим сессии не совпал — не стартую",
            )
        elif self.fsm.state != fsm.ON or self.fsm.pending_action:
            state, note = "blocked", "FSM занят или не в рабочем состоянии"
        elif self._recovery_note:
            # Note последнего гейта; сюда доходим только когда confirming/
            # backoff/cooldown уже показаны выше и не маскируются.
            state, note = "blocked", self._recovery_note
        else:
            state, note = "armed", "подтверждено — условный старт текущей сессии"
        next_at = 0.0
        if self._recovery_next_mono > mono:
            next_at = moment + (self._recovery_next_mono - mono)
        return {
            "enabled": bool(enabled),
            "state": state,
            "note": note,
            "last_at": float(self._recovery_last_wall),
            "next_at": float(next_at),
            "last_ok": (
                None
                if self._recovery_last_record is None
                else bool(self._recovery_last_record.get("ok"))
            ),
        }

    def _update_liveness(
        self,
        snapshot: dict[str, Any],
        settings: dict[str, Any],
        moment: float,
    ) -> None:
        """Дешёвый probe по монотонным часам. Никаких процессов и сети."""
        section = snapshot.get("liveness")
        if not isinstance(section, dict):
            section = state.initial_state()["liveness"]
        enabled = self._recovery_is_enabled(settings)
        if not self.liveness_enabled:
            section = dict(section)
            section["recovery"] = self._recovery_view(enabled, self._mono(), moment)
            snapshot["liveness"] = section
            return

        mono = self._mono()
        if self._next_liveness <= 0:
            offset = (
                self._rng.uniform(0.0, self.liveness_jitter)
                if self.liveness_jitter > 0
                else 0.0
            )
            self._next_liveness = mono + offset
        if mono < self._next_liveness:
            return
        self._next_liveness = mono + self.liveness_interval

        cached_age = (
            mono - self._last_status_mono if self._last_status_mono > 0 else None
        )
        try:
            fresh = self._probe(
                root=self.root,
                snapshot=snapshot,
                settings=settings,
                cached_age=cached_age,
                now_wall=moment,
                now_mono=mono,
            )
        except Exception:
            log.exception("локальная проверка доступности упала")
            return
        if not isinstance(fresh, dict):
            return
        self._last_live = fresh
        self._last_live_mono = mono
        self._liveness_probed_now = True

        session = fresh.get("session")
        generation = (
            str(session.get("generation") or "") if isinstance(session, dict) else ""
        )
        if generation and generation != self._notice_generation:
            # Новый явный on — это новый эпизод, даже если dead продолжается.
            self._live_notice_sent = False
            self._notice_generation = generation

        dead = fresh.get("vpn") == "dead" and bool(fresh.get("vpn_confident"))
        if dead:
            if self._live_dead_streak == 0:
                # Первое свежее измерение — уже 1, иначе четыре dead подряд
                # навсегда оставались бы нулём (старый баг).
                self._live_dead_streak = 1
                self._live_dead_since = mono
            elif mono - self._live_dead_last > 3 * self.liveness_interval:
                # Проверки не были непрерывными (сон/пауза) — начинаем заново.
                self._live_dead_streak = 1
                self._live_dead_since = mono
            else:
                self._live_dead_streak += 1
            self._live_dead_last = mono
        else:
            self._live_dead_streak = 0
            self._live_dead_since = 0.0
            self._live_dead_last = 0.0
            # Эпизод закончился (VPN снова жив) — следующее падение снова
            # получит одно уведомление.
            self._live_notice_sent = False
            self._notice_generation = ""
            self._recovery_note = ""

        view: dict[str, Any] = {
            "version": int(fresh.get("version", liveness.PROBE_VERSION)),
            "vpn": str(fresh.get("vpn", "unknown")),
            "vpn_reason": str(fresh.get("vpn_reason", "")),
            "vpn_confident": bool(fresh.get("vpn_confident")),
            "vpn_mode": str(fresh.get("vpn_mode", "tun")),
            "vpn_tun": bool(fresh.get("vpn_tun")),
            "zapret": str(fresh.get("zapret", "unknown")),
            "zapret_reason": str(fresh.get("zapret_reason", "")),
            "zapret_intent": str(fresh.get("zapret_intent", "unknown")),
            "recovery": self._recovery_view(enabled, mono, moment, settings),
            "checked": float(section.get("checked", 0) or 0),
        }
        previous = snapshot.get("liveness")
        if (
            not isinstance(previous, dict)
            or liveness.changed(previous, view)
            or previous.get("recovery") != view["recovery"]
        ):
            view["checked"] = moment
        snapshot["liveness"] = view

    def _emit_dead_notice(
        self, snapshot: dict[str, Any], enabled: bool
    ) -> None:
        """Одно уведомление на эпизод. Никаких скриптов и команд по событию."""
        residual = (
            "автоматический рестарт не подключён: безопасного чисто локального "
            "пути в omavpn нет (restart делает внешние curl-пробы)"
            if enabled
            else "быстрое восстановление выключено (settings.local_recovery=false)"
        )
        try:
            self.bus.emit(
                {
                    "type": "notice",
                    "level": "warn",
                    "source": "liveness",
                    "title": "VPN не отвечает локально",
                    "text": "процессы VPN отсутствуют несколько проверок подряд",
                    "residual": residual,
                    "vpn": str(snapshot.get("liveness", {}).get("vpn", "unknown")),
                }
            )
        except Exception:
            log.exception("не удалось отправить уведомление liveness")

    def _maybe_local_recovery(
        self,
        snapshot: dict[str, Any],
        settings: dict[str, Any],
        moment: float,
    ) -> None:
        """Подтверждённая мёртвость: уведомление и одна opt-in попытка.

        Разрешён только ``vpn.on`` текущего профиля (``actions["start"]``):
        без подбора сервера, ``heal`` и route scans. ``vpn.restart`` и
        ``actions["heal"]`` сюда намеренно не подключены: это более широкий
        путь. Встроенные проверки ``_cmd_on`` после подъёма допустимы один раз,
        но не на 5-секундном тике. Если ``start`` недоступен (read-only/нет
        callback) — только наблюдение и ``notice``.
        """
        # Только свежее измерение этого тика. Если probe не запускался (jitter,
        # редкий тик), серию и решение по старой записи не пересчитываем.
        if not self._liveness_probed_now:
            return
        live = self._last_live
        if not isinstance(live, dict):
            return
        if live.get("vpn") != "dead" or not live.get("vpn_confident"):
            return

        enabled = self._recovery_is_enabled(settings)
        if (
            self._live_dead_streak >= self.recovery_confirm
            and not self._live_notice_sent
        ):
            self._live_notice_sent = True
            session = live.get("session") if isinstance(live.get("session"), dict) else {}
            self._notice_generation = str(session.get("generation") or "")
            self._emit_dead_notice(snapshot, enabled)

        action = self._recovery_action_for()
        if not enabled or action is None:
            return

        mono = self._mono()
        reason = ""
        if self.dry_run:
            reason = "read-only: действия запрещены"
        elif not bool(settings.get("autoheal", True)):
            reason = "autoheal=false"
        elif str(snapshot.get("intent", {}).get("desired", "on")) != "on":
            reason = "намерение не on"
        elif self._live_dead_streak < self.recovery_confirm:
            reason = "мало подтверждений"
        elif mono < self._recovery_next_mono:
            reason = "пауза/backoff"
        elif self.fsm.needs_privileges:
            # Реальный гейт, не только рендер: без прав action не зовём.
            reason = "нужны права — автоматический старт не выполняю"
        elif self.fsm.state != fsm.ON or self.fsm.pending_action:
            reason = "FSM уже занят или не в рабочем состоянии"
        else:
            vpn_section = snapshot.get("vpn") if isinstance(snapshot.get("vpn"), dict) else {}
            if not vpn_section.get("installed"):
                reason = "VPN не установлен"
            elif str(vpn_section.get("settings_error", "") or ""):
                # Не даём vpn.on «починить» кривой индекс сменой профиля/ноды.
                reason = "settings_error: профиль/нода невалидны — не трогаю"
            # Старый vpn.state on/partial больше НЕ обязателен: после падения
            # collector мог записать off, но session-on + fresh dead — уже
            # доказательство. Явные переходы/FSM/права/off/intent проверены выше.
        if reason:
            self._recovery_note = reason
            return

        if self._recovery_running:
            return
        vpn_section = snapshot.get("vpn") if isinstance(snapshot.get("vpn"), dict) else {}
        if not vpn_section.get("installed"):
            return

        with liveness.guard_lock(self.root) as acquired:
            if not acquired:
                self._recovery_note = "занят обычный прогон guard (flock)"
                return
            # Намерение могло измениться, пока мы ждали лок/проверку.
            with config.settings_lock(self.root):
                fresh_settings = config.load_settings(self.root).data
            if (
                self._recovery_override is None
                and not bool(fresh_settings.get("local_recovery", False))
            ):
                self._recovery_note = "local_recovery выключили перед действием"
                return
            if not bool(fresh_settings.get("autoheal", True)) or str(
                fresh_settings.get("desired_mode", "on")
            ) != "on":
                self._recovery_note = "намерение изменилось перед действием"
                return
            # Доказательство сессии — отдельный файл CLI, не running/last_error
            # в общем state.json. Manual off переводит его в off; старые
            # установки без файла не получают автоматический старт.
            session = liveness.read_session(self.root)
            generation = str(session.get("generation") or "")
            if session.get("state") != "on" or not generation:
                self._recovery_note = (
                    "нет разрешённой сессии (manual off или старый запуск) — "
                    "только наблюдение до явного on"
                )
                return
            want_profile = _as_int(fresh_settings.get("profile_index"), 0)
            want_node = _as_int(fresh_settings.get("node_index"), -1)
            want_mode = str(fresh_settings.get("mode") or "tun")
            if (
                _as_int(session.get("profile_index"), -1) != want_profile
                or _as_int(session.get("node_index"), -2) != want_node
                or str(session.get("mode") or "") != want_mode
            ):
                self._recovery_note = "профиль/нода/режим сессии не совпал — не стартую"
                return

            if self._recovery_action is not None:
                action = self._recovery_action
            else:
                # Штатный условный старт текущей сессии. CLI под ctrl_lock ещё
                # раз проверит generation и неизменность профиля: manual off
                # до исполнения отменяет попытку, #0 не подставляется.
                from . import vpn

                action = lambda: vpn.on(  # noqa: E731
                    expect_session=generation,
                    expect_profile=want_profile,
                    expect_node=want_node,
                    expect_mode=want_mode,
                )
            self._run_recovery_action(snapshot, enabled, moment, mono, action)

    def _run_recovery_action(
        self,
        snapshot: dict[str, Any],
        enabled: bool,
        moment: float,
        mono: float,
        action: Action,
    ) -> None:
        """Один вызов заранее проверенного действия под тем же guard-lock."""
        if action is None:
            return
        self._recovery_running = True
        started_wall = float(moment)
        ok = False
        error = ""
        try:
            ok = action_ok(action())
        except Exception as exc:  # действие не должно ронять цикл
            error = f"{type(exc).__name__}: {exc}"
            log.exception("быстрое восстановление упало")
        finished_mono = self._mono()
        finished_wall = started_wall + max(0.0, finished_mono - mono)
        self._recovery_running = False

        if ok:
            self._recovery_fail_streak = 0
            delay = self.recovery_cooldown
        else:
            self._recovery_fail_streak += 1
            delay = min(
                self.recovery_backoff_base
                * (self.recovery_backoff_factor ** (self._recovery_fail_streak - 1)),
                self.recovery_backoff_cap,
            )
        self._recovery_last_mono = finished_mono
        self._recovery_last_wall = finished_wall
        self._recovery_next_mono = finished_mono + max(0.0, delay)
        self._recovery_last_record = {
            "kind": "local_recovery",
            "ok": bool(ok),
            "at": finished_wall,
            "started": started_wall,
            "duration": max(0.0, finished_mono - mono),
        }
        if error:
            self._recovery_last_record["error"] = error[:300]
        # После попытки серия сбрасывается: следующий раз — только после паузы.
        self._live_dead_streak = 0
        self._live_dead_since = 0.0
        self._live_dead_last = 0.0
        # notice НЕ перевзводим на попытке: иначе при продолжающемся dead он
        # повторялся бы каждые ~15 с во время cooldown/backoff. Эпизод
        # заканчивается здоровым probe или новой generation сессии.
        self._recovery_note = "попытка выполнена" if ok else "попытка не удалась"
        if isinstance(snapshot.get("liveness"), dict):
            snapshot["liveness"]["recovery"] = self._recovery_view(
                enabled, finished_mono, finished_wall
            )

    # --- память сети ------------------------------------------------------
    def _apply_net(self, snapshot: dict[str, Any], moment: float) -> None:
        """Обновить ``state.net``, не двигая ``rev`` из-за одного ``age``."""
        zapret = snapshot.get("zapret") if isinstance(snapshot.get("zapret"), dict) else {}
        key = str(zapret.get("net_key", "") or "").strip()
        iface = str(zapret.get("iface", "") or "").strip()
        try:
            fresh = self._net_snapshot(
                root=self.root,
                key=key or None,
                iface=iface or None,
                now=moment,
            )
        except Exception:
            log.exception("не удалось прочитать память сети")
            return
        if not isinstance(fresh, dict):
            return
        current = snapshot.get("net")
        if _net_signature(fresh) != _net_signature(current):
            snapshot["net"] = fresh

    # --- история и диагностика (Ф6) --------------------------------------
    def _apply_history(self, snapshot: dict[str, Any], moment: float) -> None:
        """Записать строку истории (дедуп по подписи) и обновить сводку."""
        try:
            history.append(snapshot, now=moment, root=self.root)
        except Exception:
            log.exception("не удалось обновить историю")

    def _apply_diagnose(self, snapshot: dict[str, Any], settings: dict[str, Any]) -> None:
        """Список проблем по фактам снапшота; сеть не трогается."""
        try:
            snapshot["diagnose"] = diagnose.diagnose(snapshot, settings)
        except Exception:
            log.exception("не удалось построить диагноз")

    def _apply_wizard(
        self,
        snapshot: dict[str, Any],
        settings: dict[str, Any],
        moment: float,
    ) -> None:
        """Нормализовать мастер и решить, звать ли его автоматически.

        ``needed`` остаётся честным признаком «мастер не пройден» — по нему
        работает «Пройти заново» в настройках. Панель же смотрит на
        ``suggested``: настроенному профилю или после «Позже» экран не
        навязывается.
        """
        try:
            report = wizard.status(snapshot)
            data = snapshot["wizard"]
            suggested = wizard.needs_run(settings, snapshot, moment)
            data["suggested"] = bool(suggested)
            data["snooze_until"] = report["snooze_until"]
        except Exception:
            log.exception("не удалось обновить состояние мастера")

    # --- цикл -------------------------------------------------------------
    def start(self) -> None:
        """Первый тик и фоновые потоки (основной + трафик)."""
        if self._thread is not None and self._thread.is_alive():
            return
        self._stop.clear()
        try:
            self.tick()
        except Exception as exc:  # первый тик не должен мешать подняться API
            self.last_error = f"{type(exc).__name__}: {exc}"
            log.exception("первый тик supervisor упал")
        if self.traffic_enabled and self._sampler is not None:
            self._traffic_thread = threading.Thread(
                target=self._traffic_loop, name="omavpn-traffic", daemon=True
            )
            self._traffic_thread.start()
        self._thread = threading.Thread(
            target=self._loop, name="omavpn-supervisor", daemon=True
        )
        self._thread.start()

    def stop(self, timeout: float = 2.0) -> None:
        self._stop.set()
        for thread in (self._thread, self._traffic_thread, self._health_thread):
            if thread is not None:
                thread.join(timeout=timeout)
        self._thread = None
        self._traffic_thread = None
        self._health_thread = None

    def _loop(self) -> None:
        while not self._stop.wait(self.refresh):
            try:
                self.tick()
            except Exception as exc:
                self.last_error = f"{type(exc).__name__}: {exc}"
                log.exception("тик supervisor упал")

    def _traffic_loop(self) -> None:
        """Раз в секунду снять точку и разослать событие ``traffic``."""
        sampler = self._sampler
        if sampler is None:
            return
        while not self._stop.wait(self.traffic_interval):
            try:
                point = sampler.sample()
            except Exception:
                log.exception("сэмплер трафика упал")
                continue
            try:
                self.bus.emit(
                    {
                        "type": "traffic",
                        "rx": point.get("rx", 0),
                        "tx": point.get("tx", 0),
                        "rx_total": point.get("rx_total", 0),
                        "tx_total": point.get("tx_total", 0),
                        "iface": point.get("iface", ""),
                        "updated": point.get("updated", 0),
                    }
                )
            except Exception:
                log.exception("не удалось отправить событие traffic")

    # --- health в фоне ----------------------------------------------------
    def _maybe_start_health(
        self, settings: dict, moment: float, level: str = "unknown"
    ) -> None:
        if not self.health_enabled:
            return
        thread = self._health_thread
        if thread is not None and thread.is_alive():
            return
        due = self._last_health <= 0 or moment - self._last_health >= self.health_interval
        if not due and level in ("down", "degraded"):
            # Плохой отчёт без подтверждения: перепроверяем раньше обычного
            # периода, чтобы не лечить по разовому флапу пробы.
            due = moment - self._last_health >= HEALTH_BAD_RECHECK
        if not due:
            return
        self._last_health = moment
        thread = threading.Thread(
            target=self._health_work,
            args=(settings,),
            name="omavpn-health",
            daemon=True,
        )
        self._health_thread = thread
        thread.start()

    def _health_work(self, settings: dict) -> None:
        try:
            fresh = self._safe_collect(settings, health=True)
        except Exception:
            log.exception("health-проба упала")
            return
        if not isinstance(fresh, dict):
            return
        health = fresh.get("health")
        if isinstance(health, dict):
            with self._lock:
                self._pending_health = health

    def _take_pending_health(self) -> dict | None:
        with self._lock:
            pending = self._pending_health
            self._pending_health = None
        return pending

    # --- безопасные обёртки ----------------------------------------------
    def _safe_collect(self, settings: dict, *, health: bool) -> dict | None:
        try:
            result = self._collector(settings, health=health)
        except Exception as exc:  # сбор статуса не должен ронять агент
            self.last_error = f"{type(exc).__name__}: {exc}"
            log.exception("сбор статуса упал")
            return None
        return result if isinstance(result, dict) else None

    def _safe_activity(self) -> list | None:
        try:
            return self._journal.collect()
        except Exception:
            log.exception("не удалось прочитать журнал действий")
            return None

    def _sync_jobs(self, snapshot: dict[str, Any]) -> None:
        if self.jobs is None:
            return
        try:
            snapshot["jobs"] = self.jobs.list(active_only=True)
        except Exception:  # не даём реестру задач уронить тик
            log.exception("не удалось прочитать список задач")

"""Guard-heal: политика эскалации VPN поверх доменного guard (5D.2, хвост D-033).

Сервис — машина состояния эскалации VPN-серверов: решения принимает домен
(``guard.py``, 4D: бэкоффы 15/30/60 мин, лимит серверов, сломанные
сервисы, срез), состояние — явное (замена модульных глобалов tray: докстринг
доменного guard «приложение управляет глобалами и передаёт их»), I/O —
швами: ``network_key_fn`` (tray ``_sync_network`` — networks.current),
``switch_server_fn`` (tray ``xray.switch_server``), ``tun_running_fn``
(``tun.status``), ``escalate_fn`` (``routes.enable_service_proxy``), порт
``clock``, ``on_event`` (tray ``_log_throttled`` — дроссель журнала политика
приложения, ядро событие отдаёт).

Шаги heal остальных сервисов (tgws/tun/zapret/routes — перезапуски) —
на внедрении собираются с адаптерами Services/Process (5B/5C): их доменное
содержание тонко (интервальная проверка + вызов перезапуска), полная
оркестрация — прикладная.
"""

from __future__ import annotations

from collections.abc import Callable

from bypass_manager.core.domain import guard as core_guard
from bypass_manager.core.services.ports import Clock

#: Вид сообщения/действия (форма tray ``_action``: ``{"kind", "text"}``).
KINDS = ("ok", "warn", "info")


class GuardHealPolicy:
    """Эскалация VPN-серверов: бэкофф, лимит, оверрайд маршрутов.

    Состояние (попытки/перебранные серверы/сеть/оверрайд/метка переключения)
    — явные поля экземпляра: замена глобалов tray, состояние принадлежит
    вызывающему (один экземпляр на приложение).
    """

    def __init__(self, *, clock: Clock,
                 network_key_fn: Callable[[], str] | None = None,
                 switch_server_fn: Callable[..., dict] | None = None,
                 tun_running_fn: Callable[[], bool] | None = None,
                 escalate_fn: Callable[[list, dict], dict] | None = None,
                 on_event: Callable[[str, str], None] | None = None) -> None:
        self._clock = clock
        self._network_key_fn = network_key_fn
        self._switch_server_fn = switch_server_fn
        self._tun_running_fn = tun_running_fn
        self._escalate_fn = escalate_fn
        self._on_event = on_event
        self._attempts = 0
        self._failed: list[str] = []
        self._network = ""
        self._override: set[str] = set()
        self._switch_at = 0.0

    # ------------------------------------------------------------ состояние

    def reset(self) -> None:
        """Счётчик серверов и бэкофф заново (успех или смена сети).

        Копия tray ``reset_escalation``.
        """
        self._attempts = 0
        self._failed = []
        self._switch_at = 0.0
        self._override = set()

    def snapshot(self) -> dict:
        """Срез эскалации — доменный ``escalation_snapshot`` (для панели)."""
        return core_guard.escalation_snapshot(self._attempts, self._failed,
                                              self._network, self._override,
                                              self._switch_at)

    def sync_network(self) -> bool:
        """Сброс эскалации при смене сети; ``True`` — сеть сменилась.

        Семантика tray ``_sync_network``: ошибка/пустой ключ НЕ сбрасывает
        счётчик (иначе каждый сбой определения сети обнулял бы бэкофф);
        смена — сброс и ``True``. Шов не задан — ``False`` (сеть неизвестна).
        """
        if self._network_key_fn is None:
            return False
        try:
            key = str(self._network_key_fn() or "")
        except Exception:  # noqa: BLE001 — ошибка сети не сбрасывает счётчик
            return False
        if not key:
            return False
        changed = bool(self._network) and key != self._network
        if changed:
            self.reset()
        self._network = key
        return changed

    # ---------------------------------------------------------------- heal

    def heal_vpn(self, proxy: dict | None, health: dict | None,
                 cfg: dict | None = None) -> list[dict]:
        """Лечит мёртвый VPN: меняет серверы, затем уводит сервисы через VPN.

        Копия решений tray ``_heal_vpn``: между попытками бэкофф 15/30/60
        минут; после пяти серверов эскалация переходит на оверрайд
        маршрута; под TUN сервер автоматически не меняется (switch не умеет
        пересчитывать антипетлю); VPN сам не выключается — намерение
        пользователя сохраняется. Действия — форма tray ``_action``.
        """
        proxy = proxy if isinstance(proxy, dict) else {}
        cfg = cfg if isinstance(cfg, dict) else {}
        if not proxy.get("running") or not isinstance(health, dict):
            return []
        self.sync_network()
        vpn = next((item for item in (health.get("items") or [])
                    if isinstance(item, dict) and item.get("id") == "vpn"),
                   None)
        if not vpn:
            return []
        state = str(vpn.get("state") or "")
        if state == "ok":
            # Сервер ответил — эскалация больше не нужна.
            if self._attempts:
                self.reset()
            return []
        if state != "bad":
            return []
        tun_state_error = False
        try:
            tun_running = bool(self._tun_running_fn()) \
                if self._tun_running_fn is not None else False
        except Exception:  # noqa: BLE001 — статус TUN недоступен
            tun_running = False
            tun_state_error = True
        # Аудит c2dbaa8, I10: различаем подтверждённое отключение TUN
        # (fn → False), отсутствие адаптера (fn → None) и временную ошибку
        # чтения (исключение). При ошибке состояние TUN НЕИЗВЕСТНО (мог
        # быть запущен), а переключение под активным TUN запрещено
        # (нужно пересчитать маршруты) — откладываем переключение с
        # понятной причиной, не предполагая «TUN выключен». Счётчик
        # попыток сохраняется.
        if tun_state_error:
            self._event("warn", "VPN: состояние TUN недоступно — "
                                "переключение сервера отложено")
            return []
        if tun_running or cfg.get("tun_enabled"):
            self._event("warn", "VPN: в режиме TUN сервер автоматически "
                                "не меняю")
            return []
        if self._attempts >= core_guard.VPN_MAX_SERVERS:
            return self._escalate(cfg, health)
        if not self._switch_allowed():
            self._event("warn", core_guard.VPN_HEAL_DELAY)
            return []
        current_ids = core_guard.server_ids({
            "host": proxy.get("host"), "name": proxy.get("server")})
        for ident in sorted(current_ids):
            if ident not in self._failed:
                self._failed.append(ident)
        self._switch_at = float(self._clock.now())
        if self._switch_server_fn is None:
            self._event("warn", "переключение серверов не подключено (шов)")
            return []
        try:
            result = self._switch_server_fn(exclude=set(self._failed),
                                            cfg=cfg)
        except Exception as exc:  # noqa: BLE001 — сбой переключения — отказ
            self._attempts += 1
            return [self._action("warn",
                                 f"переключение сервера не удалось: {exc}")]
        result = result if isinstance(result, dict) else {}
        if not result.get("ok"):
            self._attempts += 1
            return [self._action("warn", "не удалось переключить сервер: "
                                         + str(result.get("error") or "?"))]
        self._attempts += 1
        server = result.get("server") or {}
        name = server.get("name") or server.get("host") or "другой"
        for ident in sorted(core_guard.server_ids(server)):
            if ident not in self._failed:
                self._failed.append(ident)
        text = (f"переключил сервер ({self._attempts}/"
                f"{core_guard.VPN_MAX_SERVERS}): {name}")
        return [self._action("ok", text)]

    # ------------------------------------------------------------ эскалация

    def _switch_allowed(self) -> bool:
        """Прошла ли пауза с прошлой попытки (доменный бэкофф + шов Clock)."""
        return float(self._clock.now()) - self._switch_at \
            >= core_guard.vpn_backoff(self._attempts)

    def _escalate(self, cfg: dict, health: dict | None) -> list[dict]:
        """Серверы кончились: проблемные сервисы — через VPN.

        Копия решений tray ``_escalate_override``: оверрайд маршрутов пишется
        швом ``escalate_fn`` (приложение: routes.enable_service_proxy); сбой
        записи НЕ закрепляет оверрайд (следующая попытка будет); повторный
        вызов с тем же набором сервисов — пустой список.
        """
        broken = core_guard.broken_services(
            health if isinstance(health, dict) else None)
        if not broken:
            return [self._action(
                "warn",
                f"VPN: перебраны {core_guard.VPN_MAX_SERVERS} серверов, "
                "сломанных сервисов в отчёте нет")]
        key = ",".join(broken)
        if key in self._override:
            return []
        if self._escalate_fn is None:
            return [self._action("warn",
                                 "VPN: оверрайд маршрута не подключён (шов)")]
        try:
            result = self._escalate_fn(broken, cfg)
        except Exception as exc:  # noqa: BLE001 — сбой оверрайда — отказ
            return [self._action("warn",
                                 f"VPN: оверрайд маршрута не записан: {exc}")]
        result = result if isinstance(result, dict) else {}
        if not result.get("ok"):
            text = (f"VPN: оверрайд маршрута не записан "
                    f"({result.get('status') or 'error'}): "
                    f"{result.get('error') or 'неизвестная причина'}")
            self._event("warn", text)
            return [self._action("warn", text)]
        self._override.add(key)
        if result.get("changed"):
            text = (f"VPN: перебраны {core_guard.VPN_MAX_SERVERS} серверов — "
                    f"{key} переведены через VPN (маршруты)")
            kind = "ok"
        elif result.get("manual") or result.get("direct"):
            text = (f"VPN: перебраны {core_guard.VPN_MAX_SERVERS} серверов — "
                    f"{key}: маршрут уже задан вручную, не перебиваю")
            kind = "info"
        else:
            text = (f"VPN: перебраны {core_guard.VPN_MAX_SERVERS} серверов — "
                    f"{key} уже идут через VPN")
            kind = "info"
        self._event(kind, text)
        return [self._action(kind, text)]

    # -------------------------------------------------------------- утилиты

    def _event(self, kind: str, text: str) -> None:
        """Событие в журнал приложения (tray ``_log_throttled``/``activity.log``).

        Дроссель «раз в час» — политика приложения (шов ``on_event`` зовётся
        на каждое событие); баг приёмника не ломает лечение.
        """
        if self._on_event is None:
            return
        try:
            self._on_event(kind, text)
        except Exception:  # noqa: BLE001
            pass

    @staticmethod
    def _action(kind: str, text: str) -> dict:
        """Форма tray ``_action``: ``{"kind", "text"}``."""
        return {"kind": kind, "text": text}

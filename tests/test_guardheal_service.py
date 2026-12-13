"""Guard-heal: машина эскалации VPN (фаза 5, подшаг 5D.2, хвост D-033).

Тесты с фейковыми швами (PLAN §9): решения сверяются с доменом (guard.py,
4D goldens), поведение — с решениями tray ``_heal_vpn``/``_sync_network``/
``_escalate_override`` (тексты действий скопированы дословно).
"""

from __future__ import annotations

from bypass_manager.core.domain import guard as core_guard
from bypass_manager.core.services.guardheal import GuardHealPolicy

PROXY = {"running": True, "host": "1.2.3.4", "server": "Сервер A"}


class FakeClock:
    def __init__(self, start: float = 10000.0) -> None:
        self.t = start

    def now(self) -> float:
        return self.t

    def sleep(self, seconds: float) -> None:
        self.t += seconds

    def advance(self, seconds: float) -> None:
        self.t += seconds


def _health(vpn_state: str = "bad", broken: tuple[str, ...] = ()) -> dict:
    items: list[dict] = [{"id": "vpn", "state": vpn_state}]
    items.extend({"id": name, "state": "bad"} for name in broken)
    return {"items": items, "verdict": "fail"}


def _policy(clock: FakeClock | None = None, **seams) -> GuardHealPolicy:
    return GuardHealPolicy(clock=clock or FakeClock(), **seams)


def _record_switch(result: dict | None = None, error: str = "нет контактов",
                   kwargs_captured: list | None = None):
    def switch_server_fn(**kwargs):
        if kwargs_captured is not None:
            kwargs_captured.append(kwargs)
        if result is not None:
            return result
        return {"ok": False, "error": error}
    return switch_server_fn


# ------------------------------------------------------- состояние/срез

def test_snapshot_shape_and_reset() -> None:
    clock = FakeClock()
    policy = _policy(clock, network_key_fn=lambda: "net-1")
    policy.sync_network()
    snapshot = policy.snapshot()
    # доменный срез: backoff(0)=900, next_at = switch_at(0) + backoff
    assert snapshot == {
        "attempts": 0, "max": core_guard.VPN_MAX_SERVERS,
        "backoff": 900, "next_at": 900.0,
        "failed": [], "network": "net-1", "overridden": []}
    policy._attempts = 3  # внутреннее состояние для проверки reset
    policy.reset()
    assert policy.snapshot()["attempts"] == 0
    assert policy.snapshot()["failed"] == []


def test_sync_network_semantics() -> None:
    clock = FakeClock()
    # шов не задан — сеть неизвестна, сброса нет
    assert _policy(clock).sync_network() is False
    # ошибка шва НЕ сбрасывает счётчик (семантика tray)
    def broken_key():
        raise OSError("ipconfig упал")
    policy = _policy(clock, network_key_fn=broken_key)
    assert policy.sync_network() is False
    # пустой ключ — тоже нет
    policy_empty = _policy(clock, network_key_fn=lambda: "")
    assert policy_empty.sync_network() is False
    # первый ключ — устанавливается, «смены» нет
    keys = iter(["net-1", "net-1", "net-2"])
    policy_keys = _policy(clock, network_key_fn=lambda: next(keys))
    assert policy_keys.sync_network() is False
    assert policy_keys.snapshot()["network"] == "net-1"
    assert policy_keys.sync_network() is False
    # смена сети — сброс и True
    assert policy_keys.sync_network() is True
    assert policy_keys.snapshot()["network"] == "net-2"


def test_sync_network_change_resets_escalation() -> None:
    clock = FakeClock()
    # heal_vpn съест «net-1» (первый ключ), явный вызов — «net-2» (смена)
    keys = iter(["net-1", "net-2"])
    policy = _policy(clock, network_key_fn=lambda: next(keys),
                     switch_server_fn=_record_switch(
                         {"ok": True, "server": {"name": "B"}}))
    policy.heal_vpn(PROXY, _health())  # попытка 1
    assert policy.snapshot()["attempts"] == 1
    assert policy.snapshot()["network"] == "net-1"
    assert policy.sync_network() is True  # смена сети
    assert policy.snapshot()["attempts"] == 0  # эскалация обнулена
    assert policy.snapshot()["failed"] == []
    assert policy.snapshot()["network"] == "net-2"


# ------------------------------------------------------------- гейты heal

def test_heal_vpn_gates() -> None:
    clock = FakeClock()
    policy = _policy(clock)
    # VPN не запущен — нечего лечить
    assert policy.heal_vpn({"running": False}, _health()) == []
    # нет отчёта — нечего лечить
    assert policy.heal_vpn(PROXY, None) == []
    # нет пункта vpn в отчёте
    assert policy.heal_vpn(PROXY, {"items": [{"id": "youtube",
                                              "state": "bad"}]}) == []
    # vpn ok — эскалация не нужна (и сбрасывается)
    policy._attempts = 2
    assert policy.heal_vpn(PROXY, _health("ok")) == []
    assert policy.snapshot()["attempts"] == 0
    # vpn warn (не bad) — не лечим
    assert policy.heal_vpn(PROXY, _health("warn")) == []


def test_heal_vpn_tun_guard() -> None:
    clock = FakeClock()
    events: list[tuple[str, str]] = []
    policy = _policy(clock, tun_running_fn=lambda: True,
                     switch_server_fn=_record_switch(
                         {"ok": True, "server": {"name": "B"}}),
                     on_event=lambda kind, text: events.append((kind, text)))
    assert policy.heal_vpn(PROXY, _health()) == []
    assert events == [("warn", "VPN: в режиме TUN сервер автоматически "
                               "не меняю")]
    # tun_enabled в конфиге — то же правило
    events.clear()
    assert policy.heal_vpn(PROXY, _health(), {"tun_enabled": True}) == []
    assert len(events) == 1


def test_heal_vpn_tun_status_error_defers() -> None:
    # Аудит c2dbaa8, I10: ошибка чтения состояния TUN — состояние
    # НЕИЗВЕСТНО (мог быть запущен), а переключение под активным TUN
    # запрещено. Раньше исключение трактовалось как «TUN выключен» и
    # переключение выполнялось; теперь — откладывается с понятной
    # причиной, счётчик попыток сохраняется.
    clock = FakeClock()
    events: list[tuple[str, str]] = []

    def broken_tun():
        raise OSError("tun.status упал")

    policy = _policy(clock, tun_running_fn=broken_tun,
                     switch_server_fn=_record_switch(
                         {"ok": True, "server": {"name": "B"}}),
                     on_event=lambda kind, text: events.append((kind, text)))
    actions = policy.heal_vpn(PROXY, _health())
    # Переключение НЕ вызвано — отложено.
    assert actions == []
    assert events == [("warn", "VPN: состояние TUN недоступно — "
                               "переключение сервера отложено")]
    # Счётчик попыток сохранён (отложенная попытка не считается).
    assert policy.snapshot()["attempts"] == 0


def test_heal_vpn_tun_adapter_absent_switches() -> None:
    # Аудит c2dbaa8, I10: отсутствие адаптера TUN (шов не задан) — TUN
    # заведомо не работает, переключение допустимо (в отличие от ошибки
    # чтения состояния).
    clock = FakeClock()
    policy = _policy(clock, tun_running_fn=None,
                     switch_server_fn=_record_switch(
                         {"ok": True, "server": {"name": "B"}}))
    actions = policy.heal_vpn(PROXY, _health())
    assert len(actions) == 1 and actions[0]["kind"] == "ok"


# ---------------------------------------------------------------- бэкофф

def test_backoff_delays_switch() -> None:
    clock = FakeClock()
    events: list[tuple[str, str]] = []
    policy = _policy(clock, switch_server_fn=_record_switch(
        {"ok": True, "server": {"name": "Сервер B"}}),
        on_event=lambda kind, text: events.append((kind, text)))
    # первая попытка разрешена (switch_at=0)
    actions = policy.heal_vpn(PROXY, _health())
    assert actions[0]["kind"] == "ok"
    # бэкофф 15 мин: раньше — отложено (событие, без действий)
    clock.advance(899)
    assert policy.heal_vpn(PROXY, _health()) == []
    assert events == [("warn", core_guard.VPN_HEAL_DELAY)]
    # ровно 900 с — разрешено
    clock.advance(1)
    actions = policy.heal_vpn(PROXY, _health())
    assert actions[0]["kind"] == "ok"
    assert "переключил сервер (2/5)" in actions[0]["text"]


def test_backoff_sequence_15_30_60() -> None:
    # доменная последовательность бэкоффов (4D golden) сервис наследует
    assert core_guard.vpn_backoff(1) == 900.0
    assert core_guard.vpn_backoff(2) == 1800.0
    assert core_guard.vpn_backoff(3) == 3600.0
    assert core_guard.vpn_backoff(9) == 3600.0  # верхний индекс


# ----------------------------------------------------------- переclusion

def test_switch_success_details() -> None:
    clock = FakeClock()
    captured: list[dict] = []
    policy = _policy(
        clock,
        switch_server_fn=_record_switch(
            {"ok": True, "server": {"name": "Сервер B", "host": "5.6.7.8"}},
            kwargs_captured=captured))
    actions = policy.heal_vpn(PROXY, _health())
    # тексты — копия tray
    assert actions == [{"kind": "ok",
                        "text": "переключил сервер (1/5): Сервер B"}]
    # exclude — текущие идентификаторы сервера (host и name)
    assert captured[0]["exclude"] == {"1.2.3.4", "Сервер A"}
    assert captured[0]["cfg"] == {}  # cfg проброшен (семантика tray)
    snapshot = policy.snapshot()
    # перебранные: текущий + новый сервер (host и name)
    assert set(snapshot["failed"]) == {"1.2.3.4", "Сервер A",
                                       "5.6.7.8", "Сервер B"}
    assert snapshot["attempts"] == 1


def test_switch_failure_dict() -> None:
    policy = _policy(FakeClock(), switch_server_fn=_record_switch(
        {"ok": False, "error": "нет контактов"}))
    actions = policy.heal_vpn(PROXY, _health())
    assert actions == [{"kind": "warn",
                        "text": "не удалось переключить сервер: нет контактов"}]
    assert policy.snapshot()["attempts"] == 1  # неудача тоже attempt


def test_switch_exception_counts_as_attempt() -> None:
    def boom(**kwargs):
        raise RuntimeError("соединение оборвалось")
    policy = _policy(FakeClock(), switch_server_fn=boom)
    actions = policy.heal_vpn(PROXY, _health())
    assert actions[0]["kind"] == "warn"
    # формат tray: только сообщение исключения (без имени типа)
    assert actions[0]["text"] == \
        "переключение сервера не удалось: соединение оборвалось"
    assert policy.snapshot()["attempts"] == 1


def test_switch_seam_missing_is_honest() -> None:
    events: list[tuple[str, str]] = []
    policy = _policy(FakeClock(), on_event=lambda k, t: events.append((k, t)))
    assert policy.heal_vpn(PROXY, _health()) == []
    assert events == [("warn", "переключение серверов не подключено (шов)")]
    assert policy.snapshot()["attempts"] == 0  # попытка не засчитана


# ------------------------------------------------------------ эскалация

def _max_escalation_policy(clock, broken=("youtube",), result=None,
                           captured=None):
    """Политика с загнанными 5 попытками (бэкофф выдерживается часом)."""
    policy = _policy(clock, switch_server_fn=_record_switch(
        {"ok": True, "server": {"name": "X"}}, kwargs_captured=captured),
        escalate_fn=_record_escalate(result, captured))
    for _ in range(core_guard.VPN_MAX_SERVERS):
        policy.heal_vpn(PROXY, _health(broken=broken))
        clock.advance(3600)
    return policy


def _record_escalate(result=None, kwargs_captured=None):
    def escalate_fn(broken, cfg):
        if kwargs_captured is not None:
            kwargs_captured.append((broken, cfg))
        return result if result is not None else {"ok": True, "changed": []}
    return escalate_fn


def test_escalate_after_max_servers_changed() -> None:
    clock = FakeClock()
    captured: list = []
    policy = _max_escalation_policy(
        clock, broken=("youtube", "discord"),
        result={"ok": True, "changed": ["youtube", "discord"]},
        captured=captured)
    actions = policy.heal_vpn(PROXY, _health(broken=("youtube", "discord")))
    # текст — копия tray; ключ — доменный порядок broken_services
    assert actions == [{"kind": "ok",
                        "text": "VPN: перебраны 5 серверов — youtube,discord "
                                "переведены через VPN (маршруты)"}]
    assert captured[-1][0] == ["youtube", "discord"]  # escalate_fn вызван
    # повторный вызов с тем же ключом — оверрайд уже закреплён
    assert policy.heal_vpn(PROXY, _health(broken=("youtube", "discord"))) == []


def test_escalate_manual_and_already_routes() -> None:
    clock = FakeClock()
    policy = _max_escalation_policy(clock, broken=("telegram",),
                                    result={"ok": True, "manual": True})
    actions = policy.heal_vpn(PROXY, _health(broken=("telegram",)))
    assert actions[0]["kind"] == "info"
    assert "маршрут уже задан вручную, не перебиваю" in actions[0]["text"]
    # «уже идут через VPN» (нет changed/manual/direct)
    clock2 = FakeClock()
    policy2 = _max_escalation_policy(clock2, broken=("youtube",),
                                     result={"ok": True})
    actions2 = policy2.heal_vpn(PROXY, _health(broken=("youtube",)))
    assert actions2[0]["kind"] == "info"
    assert "уже идут через VPN" in actions2[0]["text"]


def test_escalate_failure_does_not_pin_override() -> None:
    clock = FakeClock()
    policy = _max_escalation_policy(
        clock, broken=("youtube",),
        result={"ok": False, "status": "read-only", "error": "файл"})
    actions = policy.heal_vpn(PROXY, _health(broken=("youtube",)))
    assert actions == [{"kind": "warn",
                        "text": "VPN: оверрайд маршрута не записан "
                                "(read-only): файл"}]
    assert policy.snapshot()["overridden"] == []  # сбой — не закрепляем
    # следующая попытка — снова зовём шов (оверрайд не закреплён)
    assert policy.heal_vpn(PROXY, _health(broken=("youtube",)))[0]["kind"] \
        == "warn"


def test_escalate_no_broken_services() -> None:
    clock = FakeClock()
    policy = _max_escalation_policy(clock, broken=())
    actions = policy.heal_vpn(PROXY, _health())  # vpn bad, broken нет
    assert actions == [{"kind": "warn",
                        "text": "VPN: перебраны 5 серверов, "
                                "сломанных сервисов в отчёте нет"}]


def test_escalate_seam_missing_is_honest() -> None:
    clock = FakeClock()
    policy = _policy(clock, switch_server_fn=_record_switch(
        {"ok": True, "server": {"name": "X"}}))
    for _ in range(core_guard.VPN_MAX_SERVERS):
        policy.heal_vpn(PROXY, _health(broken=("youtube",)))
        clock.advance(3600)
    actions = policy.heal_vpn(PROXY, _health(broken=("youtube",)))
    assert actions == [{"kind": "warn",
                        "text": "VPN: оверрайд маршрута не подключён (шов)"}]


# -------------------------------------------------------------- события

def test_heal_vpn_garbage_inputs_are_honest() -> None:
    clock = FakeClock()
    policy = _policy(clock, switch_server_fn=_record_switch(
        {"ok": True, "server": {"name": "B"}}))
    health = _health()
    # мусорный вход — как «нечего лечить», без падения
    assert policy.heal_vpn("мусор", health) == []
    assert policy.heal_vpn(PROXY, "мусор") == []
    # cfg-мусор игнорируется: лечение продолжается
    clock.advance(3600)  # бэкофф между попытками
    actions = policy.heal_vpn(PROXY, health, "мусор")
    assert len(actions) == 1 and actions[0]["kind"] == "ok"
    # не-словари среди пунктов отчёта — пропускаются, vpn находится
    clock.advance(3600)
    items_health = {"items": ["мусор", 42, {"id": "vpn", "state": "bad"}]}
    actions = policy.heal_vpn(PROXY, items_health)
    assert len(actions) == 1 and actions[0]["kind"] == "ok"


def test_switch_seam_non_dict_is_honest() -> None:
    # шов вернул не-словарь (устаревший список) — честный отказ;
    # легаси-совместимость tray (список → ok+changed) — дело приложения
    def legacy_switch(**kwargs):
        return ["домен1"]
    policy = _policy(FakeClock(), switch_server_fn=legacy_switch)
    actions = policy.heal_vpn(PROXY, _health())
    assert actions == [{"kind": "warn",
                        "text": "не удалось переключить сервер: ?"}]
    assert policy.snapshot()["attempts"] == 1


def test_escalate_seam_non_dict_is_honest() -> None:
    clock = FakeClock()
    policy = _policy(
        clock,
        switch_server_fn=_record_switch({"ok": True, "server": {"name": "X"}}),
        escalate_fn=lambda broken, cfg: "мусор")
    for _ in range(core_guard.VPN_MAX_SERVERS):
        policy.heal_vpn(PROXY, _health(broken=("youtube",)))
        clock.advance(3600)
    actions = policy.heal_vpn(PROXY, _health(broken=("youtube",)))
    assert actions[0]["kind"] == "warn"
    assert "оверрайд маршрута не записан" in actions[0]["text"]
    assert policy.snapshot()["overridden"] == []


def test_on_event_exception_swallowed() -> None:
    def bad_event(kind, text):
        raise RuntimeError("журнал лёг")
    clock = FakeClock()
    # эскалация с записью оверрайда вызывает _event — приёмник мёртв,
    # но лечение не падает и действие возвращается
    policy = _policy(
        clock,
        switch_server_fn=_record_switch({"ok": True, "server": {"name": "X"}}),
        escalate_fn=lambda broken, cfg: {"ok": True, "changed": list(broken)},
        on_event=bad_event)
    for _ in range(core_guard.VPN_MAX_SERVERS):
        policy.heal_vpn(PROXY, _health(broken=("youtube",)))
        clock.advance(3600)
    actions = policy.heal_vpn(PROXY, _health(broken=("youtube",)))
    assert actions[0]["kind"] == "ok"
    assert "переведены через VPN" in actions[0]["text"]

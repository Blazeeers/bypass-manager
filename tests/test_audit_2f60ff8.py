"""Регрессии аудита 2f60ff8 (повторная проверка готовности к релизу).

Сценарии из отчёта: U05/U03 (P0 — обновлятор), N05/U07 (P1 — демон),
N09 (P1 — маршруты), U09/U11 (P1 — граничные случаи). Аварии моделируются
BaseException в точке фиксации (состояние на диске = состояние после
«смерти» процесса), затем каталог переоткрывается.

Запуск из корня репозитория: ``python -m pytest tests/test_audit_2f60ff8.py``.
"""

from __future__ import annotations

import json
import socket
import threading
from pathlib import Path

import pytest
from bypass_manager_updater import (
    NullCoordinator,
    SimulatedReleaseSource,
    UpdateError,
    Updater,
)
from bypass_manager_updater.server import UpdaterServer, _encode

from bypass_manager.core.domain import xrayconfig
from bypass_manager.daemon.context import DaemonCore
from bypass_manager.daemon.errors import IpcError


class Crash(BaseException):
    """«Смерть» процесса: не перехватывается except Exception."""


def make_release(releases_dir: Path, rid: str, version: str,
                 payload: dict[str, str]) -> None:
    d = releases_dir / rid
    d.mkdir(parents=True, exist_ok=True)
    (d / "meta.json").write_text(json.dumps(
        {"release_id": rid, "version": version, "channel": "stable",
         "payload": payload}), encoding="utf-8")


def make_updater(root: Path, active: str = "1.0.0",
                 coord=None) -> Updater:
    for name, ver in (("rel-b", "2.0.0"), ("rel-c", "3.0.0")):
        make_release(root / "releases", name, ver,
                     {"app.txt": name[-1].upper()})
    install = root / "install"
    install.mkdir(parents=True, exist_ok=True)
    (install / "app.txt").write_text("A", encoding="utf-8")
    return Updater(data_dir=root, active_version=active,
                   coordinator=coord if coord is not None
                   else NullCoordinator(),
                   release_source=SimulatedReleaseSource(root / "releases"))


def marker(root: Path) -> str:
    return (root / "install" / "app.txt").read_text(encoding="utf-8")


# ---------------------------------------------------------------------------
# P0 · U05 — поколения копии и запись об установке
# ---------------------------------------------------------------------------

def test_backup_generation_after_commit(tmp_path: Path) -> None:
    """Авария после записи committed в transaction.json, до переноса копии:
    после перезапуска откат возвращает B (файлы B, статус 2.0.0)."""
    import bypass_manager_updater.updater as upmod
    u = make_updater(tmp_path)
    u.install("ab", "rel-b", "1.0.0")
    orig = upmod.Updater._promote_attempt_backup
    upmod.Updater._promote_attempt_backup = lambda self, tx: (_ for _ in ()
                                                              ).throw(
        Crash("авария после записи журнала"))
    try:
        u.install("ac", "rel-c", "2.0.0")
    except Crash:
        pass
    finally:
        upmod.Updater._promote_attempt_backup = orig
    # Переоткрытие каталога (перезапуск): статус и откат согласованы.
    u2 = make_updater(tmp_path)
    assert u2.status()["active_version"] == "3.0.0"
    rb = u2.rollback("rb")
    assert rb["phase"] == "rolled_back"
    assert marker(tmp_path) == "B"
    assert u2.status()["active_version"] == "2.0.0"


def test_backup_generation_after_move(tmp_path: Path) -> None:
    """Авария после переноса копии, до записи committed.json: откат даёт
    файлы B и статус B (раньше — файлы B, статус A)."""
    import bypass_manager_updater.updater as upmod
    u = make_updater(tmp_path)
    u.install("ab", "rel-b", "1.0.0")
    orig = upmod.Updater._save_committed
    upmod.Updater._save_committed = lambda self, tx: (_ for _ in ()
                                                      ).throw(
        Crash("авария после переноса копии"))
    try:
        u.install("ac", "rel-c", "2.0.0")
    except Crash:
        pass
    finally:
        upmod.Updater._save_committed = orig
    u2 = make_updater(tmp_path)
    rb = u2.rollback("rb")
    assert rb["phase"] == "rolled_back"
    assert marker(tmp_path) == "B"
    assert u2.status()["active_version"] == "2.0.0"


def test_promote_crash_before_move_repromotes(tmp_path: Path,
                                              monkeypatch) -> None:
    """Свежая ревизия U05: авария ПРИ переносе копии (манифест уже записан,
    файлы старые, попытка на месте) — переоткрытие повторяет promotion,
    откат возвращает B со статусом B."""
    import bypass_manager_updater.updater as upmod
    u = make_updater(tmp_path)
    u.install("ab", "rel-b", "1.0.0")
    real_move = upmod.shutil.move
    calls = {"n": 0}

    def flaky_move(src, dst):
        calls["n"] += 1
        if calls["n"] == 2:  # перенос при коммите второй установки
            raise Crash("авария при переносе копии")
        return real_move(src, dst)

    monkeypatch.setattr(upmod.shutil, "move", flaky_move)
    try:
        u.install("ac", "rel-c", "2.0.0")
    except Crash:
        pass
    u2 = make_updater(tmp_path)
    rb = u2.rollback("rb")
    assert rb["phase"] == "rolled_back"
    assert marker(tmp_path) == "B"
    assert u2.status()["active_version"] == "2.0.0"


def test_retry_rollback_after_checksum_restored(tmp_path: Path) -> None:
    """Потеря файла контрольной суммы: первый откат корректно оставляет B;
    после восстановления суммы и перезапуска повтор отката работает
    (раньше — «нет транзакции для отката»: запись удалялась и при сбое)."""
    u = make_updater(tmp_path)
    u.install("ab", "rel-b", "1.0.0")
    checksum = tmp_path / "backup.sha256"
    saved = checksum.read_bytes()
    checksum.unlink()
    rb1 = u.rollback("rb1")
    assert rb1["phase"] == "failed"
    assert marker(tmp_path) == "B"
    checksum.write_bytes(saved)
    u2 = make_updater(tmp_path)  # переоткрытие каталога
    rb2 = u2.rollback("rb2")
    assert rb2["phase"] == "rolled_back"
    assert marker(tmp_path) == "A"


# ---------------------------------------------------------------------------
# P0 · U03 — устаревшее условие установки
# ---------------------------------------------------------------------------

def test_stale_writer_after_failed_install_rejected(tmp_path: Path) -> None:
    """Владелец ставит B (committed), затем получает failed для отсутствующего
    релиза; второй объект со старым ожиданием A ставит C — отказ (реальная
    версия B, провал попытки версию не меняет)."""
    owner = make_updater(tmp_path)
    stale = make_updater(tmp_path)
    assert owner.install("op-b", "rel-b", "1.0.0")["phase"] == "committed"
    assert owner.install("op-miss", "rel-absent",
                         "2.0.0")["phase"] == "failed"
    with pytest.raises(UpdateError) as exc:
        stale.install("op-c", "rel-c", "1.0.0")
    assert exc.value.kind == "DATA_INCOMPATIBLE"
    assert marker(tmp_path) == "B"


def test_stale_writer_after_rollback_rejected(tmp_path: Path) -> None:
    """Объект запомнил B; владелец откатил B → A; объект ставит C с ожиданием
    B — отказ (реальная версия — итог отката A)."""
    owner = make_updater(tmp_path)
    stale = make_updater(tmp_path)
    owner.install("op-b", "rel-b", "1.0.0")
    try:
        stale.install("op-x", "rel-c", "1.0.0")  # перечитывание → B
    except UpdateError:
        pass
    assert stale.status()["active_version"] == "2.0.0"
    owner.rollback("op-rb")
    with pytest.raises(UpdateError) as exc:
        stale.install("op-c", "rel-c", "2.0.0")
    assert exc.value.kind == "DATA_INCOMPATIBLE"
    assert marker(tmp_path) == "A"


# ---------------------------------------------------------------------------
# P1 · N05 — пауза не переживает прерванную установку
# ---------------------------------------------------------------------------

def test_restart_both_services_prepared(tmp_path: Path) -> None:
    """[prepared]: обновлятор не успел сохранить запись, демон перезапущен —
    пауза не переживает перезапуск, следующая установка возможна."""
    core = DaemonCore(data_dir=tmp_path, instance_id="n05a", simulate=True)
    try:
        assert core.backend.start()
        core.state.set_desired("on")
        assert core.update_guard.prepare("tx", True)["paused"]
        # Обновлятор «умер» до записи своей транзакции; службы перезапущены.
    finally:
        core.close()
    cold = DaemonCore(data_dir=tmp_path, instance_id="n05b", simulate=True)
    try:
        assert not cold.update_guard.has_active()
        # Намерение восстановлено (прерванной установки уже нет).
        assert cold.state.connection_intent()["desired"] == "on"
        # Следующая установка возможна.
        assert cold.update_guard.prepare("tx2", True)["paused"]
        cold.update_guard.abort("tx2")
        assert cold.state.connection_intent()["desired"] == "on"
    finally:
        cold.close()


def test_guard_before_save_aborts_preparation(tmp_path: Path,
                                              monkeypatch) -> None:
    """Отказ записи состояния защиты — подготовка прекращена: пауза не
    поставлена, намерение не изменено, записи нет."""
    core = DaemonCore(data_dir=tmp_path, instance_id="n05g", simulate=True)
    try:
        assert core.backend.start()
        core.state.set_desired("on")
        monkeypatch.setattr(core.update_guard, "_save_tx", lambda: False)
        with pytest.raises(IpcError):
            core.update_guard.prepare("tx", True)
        assert not core.update_guard.has_active()
        assert core.state.connection_intent()["desired"] == "on"
        assert core.backend.actual() == "running"
    finally:
        core.close()


def test_reconcile_survives_restore_failure(tmp_path: Path,
                                            monkeypatch) -> None:
    """Свежая ревизия N05: сбой восстановления намерения при стартовой
    сверке не роняет запуск — транзакция завершена (aborted), сбой
    зафиксирован в записи (restore_error), пауза снята."""
    from bypass_manager.daemon.state import DaemonState
    core = DaemonCore(data_dir=tmp_path, instance_id="n05r", simulate=True)
    try:
        assert core.backend.start()
        core.state.set_desired("on")
        assert core.update_guard.prepare("tx", True)["paused"]
    finally:
        core.close()

    def boom(self, desired):
        raise OSError("сбой записи намерения")

    with monkeypatch.context() as m:
        m.setattr(DaemonState, "set_desired", boom)
        cold = DaemonCore(data_dir=tmp_path, instance_id="n05r2",
                          simulate=True)
        try:
            assert not cold.update_guard.has_active()
            guard = json.loads((tmp_path / "update_guard.json").read_text(
                encoding="utf-8"))
            assert guard["tx"]["state"] == "aborted"
            assert "restore_error" in guard["tx"]
        finally:
            cold.close()
    # После восстановления set_desired следующая установка возможна.
    cold2 = DaemonCore(data_dir=tmp_path, instance_id="n05r3", simulate=True)
    try:
        assert cold2.update_guard.prepare("tx2", True)["paused"]
        cold2.update_guard.abort("tx2")
    finally:
        cold2.close()


def test_abort_visible_to_event_clients(tmp_path: Path) -> None:
    """Откат, изменивший ревизию, виден подписчикам событий (раньше ревизия
    менялась, а последовательность событий оставалась 0)."""
    core = DaemonCore(data_dir=tmp_path, instance_id="n05v", simulate=True)
    try:
        assert core.backend.start()
        core.state.set_desired("on")
        core.update_guard.prepare("tx", True)
        seq_before = core.bus.current_seq()
        core.update_guard.abort("tx")
        assert core.bus.current_seq() > seq_before
    finally:
        core.close()


# ---------------------------------------------------------------------------
# P1 · U07 — отказ возобновления виден, а не скрыт коммитом
# ---------------------------------------------------------------------------

class _ResumeFailCoordinator(NullCoordinator):
    def commit_update(self, tx: str) -> dict:
        return {"transaction_id": tx, "state": "committed",
                "error": "Соединение не возобновлено после обновления"}


def test_resume_result_at_updater(tmp_path: Path) -> None:
    """Коммит с отказом возобновления: диагностический результат сохранён в
    транзакции (виден в статусе), а не потерян внутри ответа координатора."""
    u = make_updater(tmp_path, coord=_ResumeFailCoordinator())
    res = u.install("ab", "rel-b", "1.0.0")
    assert res["phase"] == "committed"
    assert res["resume_error"] and "не возобновлено" in res["resume_error"]
    assert u.status()["transaction"]["resume_error"]


class _LyingBackend:
    """start возвращает true, не переводя исполнителя в running."""

    def __init__(self) -> None:
        self.start_calls = 0

    def stop(self) -> bool:
        return True

    def start(self) -> bool:
        self.start_calls += 1
        return True

    def actual(self) -> str:
        return "stopped"


def test_resume_true_without_running_marks_failed(tmp_path: Path) -> None:
    """start=true без перехода в running — resume_failed виден в результате
    коммита и в событии."""
    backend = _LyingBackend()
    core = DaemonCore(data_dir=tmp_path, instance_id="u07", simulate=False,
                      backend=backend)
    try:
        core.state.set_desired("on")
        core.update_guard.prepare("tx", True)
        seq_before = core.bus.current_seq()
        result = core.update_guard.commit("tx")
        assert result.get("error")
        assert core.bus.current_seq() > seq_before  # событие отказа
    finally:
        core.close()


def test_panic_resume_not_attempted(tmp_path: Path) -> None:
    """Panic — запуск недопустим: resume_failed не выставляется (осознанное
    выключение пользователем уважается)."""
    backend = _LyingBackend()
    core = DaemonCore(data_dir=tmp_path, instance_id="u07p", simulate=False,
                      backend=backend)
    try:
        core.state.set_desired("on")
        core.update_guard.prepare("tx", True)
        core.update_guard.note_panic()
        result = core.update_guard.commit("tx")
        assert not result.get("error")
        assert backend.start_calls == 0
    finally:
        core.close()


# ---------------------------------------------------------------------------
# P1 · N09 — шаблон b? / точная запись не затягивает лишнюю ноду
# ---------------------------------------------------------------------------

def _captured_nodes(out: dict, selector_key: str = "selector") -> set[str]:
    """Полное множество адресатов группы по ПРЕФИКСНОЙ семантике Xray."""
    tags = [str(o["tag"]) for o in out["outbounds"]
            if isinstance(o, dict) and o.get("tag")]
    captured: set[str] = set()
    for bal in out["routing"].get("balancers") or []:
        if isinstance(bal, dict):
            captured.update(t for t in tags
                            if any(t.startswith(str(s))
                                   for s in bal.get(selector_key, [])))
    return captured


def test_glob_membership_b1_does_not_capture_b10() -> None:
    """Запись селектора «b1» (точная нода) не должна затягивать «b10»
    префиксной семантикой Xray — ни в балансировщике, ни у наблюдателя."""
    source = {
        "outbounds": [{"tag": "b1", "protocol": "vless"},
                      {"tag": "b10", "protocol": "vless"}],
        "routing": {
            "rules": [{"balancerTag": "pool", "network": "tcp,udp"}],
            "balancers": [{"tag": "pool", "selector": ["b1"]}],
        },
        "observatory": {"subjectSelector": ["b1"]},
    }
    out, warnings = xrayconfig.transform_subscription_config(
        source, ["b1", "b10"], node_index=-1)
    assert _captured_nodes(out) == {"b1"}
    # Наблюдатель: явные теги совпавших нод (префиксная семантика).
    obs = out.get("observatory", {})
    tags = {str(o["tag"]) for o in out["outbounds"]}
    obs_captured = {t for t in tags
                    if any(t.startswith(str(s))
                           for s in obs.get("subjectSelector", []))}
    assert obs_captured == {"b1"}
    assert any("внутренний тег" in w for w in warnings), warnings


def test_no_false_rename_when_prefix_is_intentional() -> None:
    """Контроль: селектор «b» (не точная нода) — намеренный префикс,
    переименований нет."""
    source = {
        "outbounds": [{"tag": "b1", "protocol": "vless"},
                      {"tag": "b10", "protocol": "vless"}],
        "routing": {
            "rules": [{"balancerTag": "pool", "network": "tcp,udp"}],
            "balancers": [{"tag": "pool", "selector": ["b"]}],
        },
    }
    out, warnings = xrayconfig.transform_subscription_config(
        source, ["b1", "b10"], node_index=-1)
    assert _captured_nodes(out) == {"b1", "b10"}
    assert not warnings


# ---------------------------------------------------------------------------
# P1 · U09 — запоздалый повтор после промежуточного отказа
# ---------------------------------------------------------------------------

def test_late_repeat_after_intermediate_failure(tmp_path: Path) -> None:
    """Установка ab → откат → неуспешный поиск другого релиза → повтор
    исходной ab: сохранённый результат, файлы остаются A."""
    u = make_updater(tmp_path)
    assert u.install("ab", "rel-b", "1.0.0")["phase"] == "committed"
    assert u.rollback("undo")["phase"] == "rolled_back"
    assert u.install("bad", "rel-absent", "1.0.0")["phase"] == "failed"
    res = u.install("ab", "rel-b", "1.0.0")
    assert res["phase"] == "committed"  # сохранённый итог установки
    assert marker(tmp_path) == "A"


def test_late_repeat_conflict_different_release(tmp_path: Path) -> None:
    """Тот же operation_id с другим выпуском после промежуточного отказа —
    конфликт, а не повтор."""
    u = make_updater(tmp_path)
    u.install("ab", "rel-b", "1.0.0")
    u.rollback("undo")
    u.install("bad", "rel-absent", "1.0.0")
    with pytest.raises(UpdateError) as exc:
        u.install("ab", "rel-c", "1.0.0")
    assert exc.value.kind == "OPERATION_CONFLICT"
    assert marker(tmp_path) == "A"


# ---------------------------------------------------------------------------
# P1 · U11 — тип required в updater.hello
# ---------------------------------------------------------------------------

@pytest.fixture
def server(tmp_path: Path):
    releases = tmp_path / "releases"
    releases.mkdir()
    make_release(releases, "rel-b", "2.0.0", {"app.txt": "B"})
    updater = Updater(data_dir=tmp_path / "updater",
                      release_source=SimulatedReleaseSource(releases),
                      coordinator=NullCoordinator(), active_version="0.1.0")
    return UpdaterServer(updater, tmp_path / "data")


def _hello(server: UpdaterServer, params: dict) -> dict:
    sock_a, sock_b = socket.socketpair()
    try:
        thread = threading.Thread(target=server._handle, args=(sock_a,),
                                  daemon=True)
        thread.start()
        sock_b.sendall(_encode({"jsonrpc": "2.0", "id": 1,
                                "method": "updater.hello",
                                "params": params}))
        sock_b.settimeout(2.0)
        raw = b""
        while b"\n" not in raw:
            chunk = sock_b.recv(65536)
            if not chunk:
                break
            raw += chunk
        return json.loads(raw.decode().split("\n")[0])
    finally:
        sock_b.close()
        sock_a.close()


_BASE_HELLO = {"client": "t", "client_version": "1", "api_versions": [1],
               "channel": "stable"}


@pytest.mark.parametrize("required", [False, {}, 0, "", None])
def test_required_wrong_type_rejected(server: UpdaterServer,
                                      required) -> None:
    """Неверный тип required (в т.ч. falsy-значения, которые
    ``params.get("required") or []`` стирал в пустой массив) — отказ."""
    params = dict(_BASE_HELLO)
    if required is None:
        params.pop("required", None)  # отсутствие поля — тоже отказ (реестр)
    else:
        params["required"] = required
    resp = _hello(server, params)
    assert resp["error"]["data"]["kind"] == "INVALID_PARAMS"


def test_required_empty_array_accepted(server: UpdaterServer) -> None:
    """Положительный случай: required=[] — рукопожатие succeeds."""
    resp = _hello(server, dict(_BASE_HELLO, required=[]))
    assert resp["result"]["api_version"] == 1

"""Регрессии для bypass-manager 57cf174. Запуск из корня репозитория.

Укажите src и оба каталога пакетов в PYTHONPATH. Запустите python -m pytest -q.
Ожидаемое поведение зафиксировано обычными assert, без xfail.
Нужны pytest и jsonschema. Реальные установки и сетевые настройки не меняются.
"""

from __future__ import annotations

import json
import multiprocessing as mp
import os
import shutil
import socket
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Barrier, BrokenBarrierError
from unittest.mock import Mock, patch

import pytest
from bypass_manager_updater import NullCoordinator, SimulatedReleaseSource, Updater
from bypass_manager_updater.server import UpdaterServer
from bypass_manager_updater.updater import UpdateError
from jsonschema import Draft202012Validator

from bypass_manager.core.domain.xrayconfig import transform_subscription_config
from bypass_manager.daemon import protocol
from bypass_manager.daemon.context import DaemonCore
from bypass_manager.daemon.dispatcher import Dispatcher
from bypass_manager.daemon.errors import IpcError
from bypass_manager.daemon.handlers import HANDLERS
from bypass_manager.daemon.jsonrpc import encode_message
from bypass_manager.platforms.common import FileSecretsStore, LocalFs

A, B = "1.0.0", "2.0.0"


def reopen(root):
    return Updater(
        data_dir=root,
        active_version=A,
        coordinator=NullCoordinator(),
        release_source=SimulatedReleaseSource(root / "releases"),
    )


def initial(root):
    for name, v in (("B", B), ("C", "3.0.0")):
        d = root / "releases" / name
        d.mkdir(parents=True)
        (d / "meta.json").write_text(
            json.dumps({"version": v, "payload": {"marker": name, "other": "ok"}})
        )
    (root / "install").mkdir()
    (root / "install/marker").write_text("A")
    return reopen(root)


def with_b(root):
    u = initial(root)
    assert u.install("ab", "B", A)["phase"] == "committed"
    assert (root / "install/marker").read_text() == "B"
    return u


def interrupt_child(root, step):
    u = reopen(root)
    copy = shutil.copytree
    rename = Path.rename

    def stop_copy(src, dst, *args, **kwargs):
        if Path(dst) == root / "install":
            if step == "partial":
                Path(dst).mkdir()
                shutil.copyfile(Path(src) / "other", Path(dst) / "other")
            os._exit(73)
        return copy(src, dst, *args, **kwargs)

    def stop_rename(src, dst):
        if src == root / "restore" and Path(dst) == root / "install":
            os._exit(73)
        return rename(src, dst)

    if step == "rollback":
        with patch.object(Path, "rename", stop_rename):
            u.rollback("undo")
    else:
        with patch("shutil.copytree", stop_copy):
            u.install("ab", "B", A)


def crash(root, step):
    p = mp.get_context("spawn").Process(target=interrupt_child, args=(root, step))
    p.start()
    p.join(15)
    if p.is_alive():
        p.terminate()
        p.join()
    assert p.exitcode == 73
    return reopen(root)


def check_consistency(root, u):
    expected = {A: "A", B: "B", "3.0.0": "C"}
    version = u.status()["active_version"]
    marker = root / "install/marker"
    assert marker.is_file(), sorted(str(p.relative_to(root)) for p in root.rglob("*"))
    assert marker.read_text() == expected[version], (version, marker.read_text())


@pytest.mark.parametrize("step", ["empty", "partial", "rollback"])
def test_restart_after_kill(tmp_path, step):
    if step == "rollback":
        with_b(tmp_path)
    else:
        initial(tmp_path)
    u = crash(tmp_path, step)
    check_consistency(tmp_path, u)
    assert u.status()["transaction"]["phase"] not in {"switching", "verifying"}
    if u.status()["active_version"] == A:
        assert u.install("retry", "B", A)["phase"] == "committed"


def test_normal_reboot_control(tmp_path):
    with_b(tmp_path)
    u = reopen(tmp_path)
    assert u.status()["active_version"] == B
    assert u.rollback("undo")["phase"] == "rolled_back"
    check_consistency(tmp_path, u)


def test_second_owner_rechecks_version(tmp_path):
    u = initial(tmp_path)
    stale = reopen(tmp_path)
    assert u.install("ab", "B", A)["phase"] == "committed"
    try:
        result = stale.install("ac", "C", A)
    except UpdateError:
        assert (tmp_path / "install/marker").read_text() == "B"
        return
    assert result["phase"] != "committed", result
    assert (tmp_path / "install/marker").read_text() == "B"


def test_failed_verification_preserves_previous_backup(tmp_path):
    u = with_b(tmp_path)
    with patch.object(u, "_verifying", side_effect=UpdateError("test verification")):
        failed = u.install("bc", "C", B)
    assert failed["phase"] != "committed"
    check_consistency(tmp_path, u)
    assert u.rollback("undo")["phase"] == "rolled_back"
    check_consistency(tmp_path, u)
    assert (tmp_path / "install/marker").read_text() == "A"


def test_failed_lookup_then_reboot(tmp_path):
    u = with_b(tmp_path)
    assert u.install("bc", "missing", B)["phase"] == "failed"
    cold = reopen(tmp_path)
    check_consistency(tmp_path, cold)
    assert cold.rollback("undo")["phase"] == "rolled_back"
    assert (tmp_path / "install/marker").read_text() == "A"


def test_rollback_id(tmp_path):
    u = with_b(tmp_path)
    assert u.rollback("undo")["operation_id"] == "undo"


def test_interrupt_part_of_fingerprint(tmp_path):
    u = with_b(tmp_path)
    with pytest.raises(UpdateError) as err:
        u.install("ab", "B", A, allow_interrupt=True)
    assert err.value.kind == "OPERATION_CONFLICT"


def test_no_version(tmp_path):
    u = initial(tmp_path)
    (tmp_path / "releases/B/meta.json").write_text('{"payload":{"marker":"B"}}')
    try:
        result = u.install("ab", "B", A)
    except UpdateError:
        result = {"phase": "failed"}
    assert result["phase"] != "committed", result
    assert (tmp_path / "install/marker").read_text() == "A"


def test_consent_type(tmp_path):
    updater = Mock()
    server = UpdaterServer(updater, tmp_path)
    with pytest.raises(UpdateError) as err:
        server._call(
            "updater.install",
            {
                "operation_id": "ab",
                "release_id": "B",
                "expected_active_version": A,
                "allow_interrupt": "false",
            },
        )
    assert err.value.kind == "INVALID_PARAMS"
    updater.install.assert_not_called()


@pytest.fixture
def core(tmp_path):
    c = DaemonCore(data_dir=tmp_path, instance_id="checks", simulate=True)
    try:
        yield c
    finally:
        c.close()


def start(core):
    assert core.backend.start()
    core.state.set_desired("on")


def test_stop_still_running(core):
    start(core)
    with patch.object(core.backend, "stop", return_value=True):
        try:
            result = core.update_guard.prepare("tx", True)
        except IpcError:
            return
    assert not result.get("paused") or core.backend.actual() != "running"


def test_failed_resume(core):
    start(core)
    assert core.update_guard.prepare("tx", True)["paused"]
    with patch.object(core.backend, "start", return_value=False):
        try:
            result = core.update_guard.commit("tx")
        except IpcError:
            return
    assert (
        result["state"] != "committed"
        or core.backend.actual() == "running"
        or result.get("error")
    ), (result, core.snapshot()["connection"])


def test_refuse_interrupt_control(core):
    start(core)
    before = core.snapshot()
    with pytest.raises(IpcError):
        core.update_guard.prepare("tx", False)
    assert core.snapshot() == before


def test_cancel_id_conflict(core):
    t = HANDLERS["checks.run"](core, {"operation_id": "one"})
    for _ in range(250):
        if core.operation_result("one")["status"] == "completed":
            break
        time.sleep(0.01)
    before = core.operation_result("one")
    assert before["status"] == "completed"
    try:
        HANDLERS["jobs.cancel"](core, {"job_id": t["job_id"], "operation_id": "one"})
    except IpcError as exc:
        assert exc.kind == "OPERATION_CONFLICT"
    assert core.operation_result("one") == before


def test_oversize_matches_schema(core, monkeypatch):
    schema = json.loads(
        Path("contracts/ipc/v1/error.schema.json").read_text(encoding="utf-8")
    )
    monkeypatch.setitem(
        HANDLERS,
        "connection.nodes",
        lambda c, p: {"pad": "x" * (protocol.MAX_MESSAGE_BYTES + 16)},
    )
    request = encode_message(
        {"jsonrpc": "2.0", "id": 1, "method": "connection.nodes", "params": {}}
    )
    left, right = socket.socketpair()
    with left, right, right.makefile("rb") as stream:
        left.settimeout(2)
        right.settimeout(2)
        Dispatcher(core)._handle_request(left, request)
        answer = json.loads(stream.readline())
    assert answer["error"]["data"]["kind"] == "RESPONSE_TOO_LARGE"
    errors = [e.message for e in Draft202012Validator(schema).iter_errors(answer)]
    assert not errors, errors


def test_two_stores(tmp_path, monkeypatch):
    both = [FileSecretsStore(LocalFs(), tmp_path / "values") for _ in range(2)]
    barrier = Barrier(2, timeout=1)

    def together(load):
        def read():
            data = load()
            try:
                barrier.wait()
            except BrokenBarrierError:
                pass
            return data

        return read

    with monkeypatch.context() as m, ThreadPoolExecutor(2) as pool:
        for obj in both:
            m.setattr(obj, "_load", together(obj._load))
        futures = [
            pool.submit(obj.put, key, "DEMO")
            for obj, key in zip(both, ("one", "two"), strict=True)
        ]
        for f in futures:
            f.result(timeout=5)
    assert set(both[0]._load()) == {"one", "two"}


@pytest.mark.parametrize("selector", ["b?", "b"])
def test_selector_service_isolation(selector):
    source = {
        "outbounds": [
            {"tag": "a", "protocol": "vless"},
            {"tag": "b1-direct", "protocol": "freedom"},
            {"tag": "b1", "protocol": "vless"},
        ],
        "routing": {
            "rules": [{"balancerTag": "pool", "network": "tcp,udp"}],
            "balancers": [{"tag": "pool", "selector": [selector]}],
        },
    }
    out, _ = transform_subscription_config(source, ["a", "b1"], node_index=-1)
    for group in out["routing"].get("balancers", []):
        assert not any(
            o["tag"].startswith(s)
            for s in group["selector"]
            for o in out["outbounds"]
            if o["protocol"] == "freedom"
        ), group


def test_guard_survives_restart(tmp_path):
    c = DaemonCore(data_dir=tmp_path, instance_id="a", simulate=True)
    try:
        start(c)
        assert c.update_guard.prepare("tx", True)["paused"]
    finally:
        c.close()
    cold = DaemonCore(data_dir=tmp_path, instance_id="b", simulate=True)
    try:
        if cold.update_guard.has_active():
            cold.update_guard.abort("tx")
        assert cold.state.connection_intent()["desired"] == "on"
    finally:
        cold.close()


def test_pause_visible_to_event_client(core):
    start(core)
    before = core.snapshot()
    core.update_guard.prepare("tx", True)
    core.update_guard.commit("tx")
    after = core.snapshot()
    assert after["config_rev"] == before["config_rev"] or after["seq"] > before["seq"]


def test_updater_single_owner(tmp_path, monkeypatch):
    # Выбор встроенного TCP-транспорта, без подключения к внешней сети.
    monkeypatch.delattr(socket, "AF_UNIX", raising=False)
    first = UpdaterServer(initial(tmp_path), tmp_path)
    first.start()
    try:
        endpoint = (tmp_path / "endpoint.json").read_bytes()
        try:
            second = UpdaterServer(reopen(tmp_path), tmp_path)
            second.start()
        except (UpdateError, RuntimeError, OSError):
            assert (tmp_path / "endpoint.json").read_bytes() == endpoint
        else:
            second.stop()
            pytest.fail("second updater started on the same profile")
    finally:
        first.stop()


def test_no_oversized_error(core, monkeypatch):
    def fail(c, params):
        raise IpcError("INVALID_PARAMS", "x" * (protocol.MAX_MESSAGE_BYTES + 10))

    monkeypatch.setitem(HANDLERS, "connection.nodes", fail)
    conn = Mock()
    request = encode_message(
        {"jsonrpc": "2.0", "id": 1, "method": "connection.nodes", "params": {}}
    )
    Dispatcher(core)._handle_request(conn, request)
    size = len(conn.send.call_args.args[0])
    assert size <= protocol.MAX_MESSAGE_BYTES


def test_old_owner_after_rollback(tmp_path):
    first = with_b(tmp_path)
    second = reopen(tmp_path)
    assert first.rollback("one")["phase"] == "rolled_back"
    try:
        result = second.rollback("two")
    except UpdateError:
        return
    assert result["phase"] != "rolled_back", result


@pytest.mark.parametrize("key, value", [("desired", None), ("selected", 123)])
def test_bad_connection_data(tmp_path, key, value):
    path = tmp_path / "config.json"
    original = json.dumps({"connection": {key: value}})
    path.write_text(original)
    try:
        c = DaemonCore(data_dir=tmp_path, instance_id="invalid", simulate=True)
    except IpcError as e:
        assert e.kind == "DATA_INCOMPATIBLE"
        assert path.read_text() == original
        return
    try:
        schema = json.loads(
            Path("contracts/ipc/v1/snapshot.schema.json").read_text(encoding="utf-8")
        )
        Draft202012Validator(schema).validate(c.snapshot())
    finally:
        c.close()


def test_updater_does_not_apply_notification(tmp_path):
    u = initial(tmp_path)
    server = UpdaterServer(u, tmp_path)
    request = {
        "jsonrpc": "2.0",
        "method": "updater.policy.set",
        "params": {"policy": {"auto_update": True}},
    }
    before = u.policy_get()
    server._dispatch(Mock(), encode_message(request))
    assert u.policy_get() == before


def test_malformed_metadata_isolation_control(tmp_path):
    u = initial(tmp_path)
    (tmp_path / "releases/C/meta.json").write_text("[]")
    assert [r["release_id"] for r in u.check()["candidates"]] == ["B"]

"""Адаптеры Linux (фаза 5, подшаг 5B, D-042).

Контрактные тесты с фейковой платформой (PLAN §9: «контрактные тесты
адаптеров с фейковой платформой»): реальные systemctl/sing-box/pkexec не
зовутся — швы ``runner``/``popen``/``terminate``/``environ``/``reload_fn``/
``gateway_fn`` подставляются фейками. Исключение — pid-файловый сценарий
``SingBoxTun`` с настоящим дочерним процессом (``sleep``): /proc-жизнь
проверяется честно, процесс убирается за тестом.

Паттерны-источники (вендоренный omarchy 4.1.2): systemctl-вызовы и маркеры
прав — ``actions.py``; выбор юнита — ``_zapret_unit``; стратегия —
``zapret_set``; pid-файл — ``bin/omavpn``/``omavpn-guard``.
"""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import threading
import time
from pathlib import Path

import pytest

from bypass_manager.core.services import ports
from bypass_manager.platforms import base
from bypass_manager.platforms.common import LocalFs
from bypass_manager.platforms.linux import (
    GatewayPollingWatch,
    LinuxProcesses,
    ManifestComponentInstaller,
    NoopSystemProxy,
    PkexecElevation,
    SingBoxTun,
    SystemdServices,
    Zapret2DpiBypass,
)

PAYLOAD = b"payload-bytes"
PAYLOAD_SHA = hashlib.sha256(PAYLOAD).hexdigest()

# Тесты Linux-адаптера с живой проверкой через /proc (свой pid/дочерний
# процесс) имеют смысл только на POSIX — на nt /proc нет, и «живость»
# всегда читается как «мертвая» (урок CI 12.12.2026: матрица windows).
POSIX = os.name != "nt"
_LIVENESS_SKIP = pytest.mark.skipif(
    not POSIX, reason="Linux-адаптер: проверка жизни через /proc")


class FakeCompleted:
    def __init__(self, returncode: int = 0, stdout: str = "",
                 stderr: str = "") -> None:
        self.returncode = returncode
        self.stdout = stdout
        self.stderr = stderr


class RecordingRunner:
    """Шов runner: пишет команды, возвращает заготовленный результат."""

    def __init__(self, result=None) -> None:
        self.calls: list[tuple[list, float]] = []
        self._result = result if result is not None else FakeCompleted()

    def __call__(self, command, timeout):
        self.calls.append(([str(item) for item in command], timeout))
        return self._result


class FakeServices:
    """Шов сервисов DpiBypass: пишет вызовы start/stop."""

    def __init__(self, ok: bool = True) -> None:
        self.calls: list[tuple[str, str]] = []
        self.ok = ok

    def start(self, name):
        self.calls.append(("start", name))
        return self.ok

    def stop(self, name):
        self.calls.append(("stop", name))
        return self.ok


# ---------------------------------------------------------------- контракт

def test_adapters_satisfy_platform_protocols() -> None:
    assert isinstance(SystemdServices(), base.Services)
    assert isinstance(Zapret2DpiBypass(), base.DpiBypass)
    assert isinstance(SingBoxTun(config_path=Path("/tmp/x.json")), base.Tun)
    assert isinstance(NoopSystemProxy(), base.SystemProxy)
    assert isinstance(PkexecElevation(), base.Elevation)
    assert isinstance(GatewayPollingWatch(), base.NetworkWatch)
    assert isinstance(LinuxProcesses(), base.Processes)
    assert isinstance(LinuxProcesses(), ports.Process)


def test_installer_satisfies_protocol(tmp_path: Path) -> None:
    installer = ManifestComponentInstaller(
        {"components": {}}, http=FakeHttp(), fs=LocalFs(),
        locks=FakeLocks(), target_dir=tmp_path, platform_key="linux-amd64")
    assert isinstance(installer, base.Installer)


# ------------------------------------------------------- SystemdServices

def test_systemd_command_construction() -> None:
    runner = RecordingRunner()
    services = SystemdServices(runner=runner)
    services.start("zapret.service")
    services.stop("zapret.service")
    services.restart("zapret.service")
    assert [call[0] for call in runner.calls] == [
        ["systemctl", "start", "zapret.service"],
        ["systemctl", "stop", "zapret.service"],
        ["systemctl", "restart", "zapret.service"],
    ]


def test_systemd_user_scope_and_autostart() -> None:
    runner = RecordingRunner()
    SystemdServices(user=True, runner=runner).start("tg-ws-proxy.service")
    assert runner.calls[0][0] == ["systemctl", "--user", "start",
                                  "tg-ws-proxy.service"]
    autostart = RecordingRunner()
    services = SystemdServices(autostart=True, runner=autostart)
    services.start("zapret2.service")
    services.stop("zapret2.service")
    services.restart("zapret2.service")  # restart автозапуск не меняет
    assert [call[0] for call in autostart.calls] == [
        ["systemctl", "enable", "--now", "zapret2.service"],
        ["systemctl", "disable", "--now", "zapret2.service"],
        ["systemctl", "restart", "zapret2.service"],
    ]


def test_systemd_bool_and_privilege_detail() -> None:
    runner = RecordingRunner(FakeCompleted(1, stderr=(
        "Interactive authentication required.\n")))
    services = SystemdServices(runner=runner)
    assert services.start("zapret.service") is False
    detail = services.run_op("start", "zapret.service")
    assert detail["ok"] is False
    assert detail["error"] == "needs_privileges"  # честное различение прав
    assert "authentication" in detail["reason"]


def test_systemd_plain_failure_reason() -> None:
    runner = RecordingRunner(FakeCompleted(5, stderr="Unit not found.\n"))
    detail = SystemdServices(runner=runner).run_op("start", "x.service")
    assert detail == {"ok": False, "reason": "Unit not found."}


def test_systemd_invalid_unit_name_never_reaches_runner() -> None:
    runner = RecordingRunner()
    services = SystemdServices(runner=runner)
    for bad in ("-x", "a b", "", "unit\nservice"):
        assert services.start(bad) is False
    assert runner.calls == []


def test_systemd_unknown_op() -> None:
    runner = RecordingRunner()
    detail = SystemdServices(runner=runner).run_op("reload", "x.service")
    assert detail["ok"] is False and "допустимо" in detail["error"]
    assert runner.calls == []


def test_systemd_state_parsing() -> None:
    cases = [("active\n", "running"), ("inactive\n", "stopped"),
             ("failed\n", "stopped"), ("activating\n", "unknown"),
             ("unknown\n", "unknown"), ("", "unknown")]
    for stdout, expected in cases:
        runner = RecordingRunner(FakeCompleted(0, stdout=stdout))
        assert SystemdServices(runner=runner).state("x.service") == expected
    # ошибка запуска — unknown, а не падение
    def boom(command, timeout):
        raise OSError("no systemctl")
    assert SystemdServices(runner=boom).state("x.service") == "unknown"
    assert SystemdServices().state("-bad") == "unknown"


def test_systemd_timeout_passed_to_runner() -> None:
    runner = RecordingRunner()
    SystemdServices(timeout=7.5, runner=runner).restart("x.service")
    assert runner.calls[0][1] == 7.5


def test_systemd_runner_exception_is_reason() -> None:
    def boom(command, timeout):
        raise FileNotFoundError("systemctl")
    detail = SystemdServices(runner=boom).run_op("start", "x.service")
    assert detail["ok"] is False and "FileNotFoundError" in detail["reason"]


# ------------------------------------------------------ Zapret2DpiBypass

def test_zapret_unit_selection(tmp_path: Path) -> None:
    # override-переменная окружения
    bypass = Zapret2DpiBypass(environ={"OMAVPN_ZAPRET_UNIT": "custom.service"},
                              unit_dirs=())
    assert bypass.unit() == "custom.service"
    # zapret2.service есть в каталогах юнитов — он и целевой
    dirs = tmp_path / "system"
    dirs.mkdir()
    (dirs / "zapret2.service").write_text("")
    assert Zapret2DpiBypass(unit_dirs=(str(dirs),)).unit() == "zapret2.service"
    # нет файла — откат на zapret1
    assert Zapret2DpiBypass(unit_dirs=()).unit() == "zapret.service"


def test_zapret_start_stop_use_unit() -> None:
    services = FakeServices()
    bypass = Zapret2DpiBypass(services=services, unit_dirs=())
    assert bypass.start("") is True
    assert bypass.stop() is True
    assert services.calls == [("start", "zapret.service"),
                              ("stop", "zapret.service")]


def test_zapret_start_with_strategy_writes_file(tmp_path: Path) -> None:
    services = FakeServices()
    strategy_path = tmp_path / "state" / "zapret-strategy.json"
    bypass = Zapret2DpiBypass(services=services, unit_dirs=(),
                              strategy_path=strategy_path)
    assert bypass.start("tlsrecord") is True
    assert services.calls == [("start", "zapret.service")]
    data = json.loads(strategy_path.read_text(encoding="utf-8"))
    assert data["strategy"] == "tlsrecord"
    assert bypass.strategy() == "tlsrecord"


def test_zapret_strategy_validation() -> None:
    services = FakeServices()
    bypass = Zapret2DpiBypass(services=services, unit_dirs=(),
                              strategy_path=None)
    # путь не задан — непустая стратегия не сохраняется: честный отказ
    assert bypass.start("tlsrecord") is False
    assert services.calls == []
    path = Path("/tmp/bm-test-strategy.json")
    with_path = Zapret2DpiBypass(services=services, unit_dirs=(),
                                 strategy_path=path)
    assert with_path.start("x" * 121) is False   # длиннее 120
    assert with_path.start("a\nb") is False       # управляющий символ
    assert services.calls == []


def test_zapret_strategy_read_broken_empty(tmp_path: Path) -> None:
    strategy_path = tmp_path / "zapret-strategy.json"
    bypass = Zapret2DpiBypass(unit_dirs=(), strategy_path=strategy_path)
    assert bypass.strategy() == ""
    strategy_path.write_text("{битый json", encoding="utf-8")
    assert bypass.strategy() == ""
    strategy_path.write_text("[1,2]", encoding="utf-8")
    assert bypass.strategy() == ""
    assert Zapret2DpiBypass(unit_dirs=()).strategy() == ""  # пути нет


def test_zapret_install_default_honest() -> None:
    ok, message = Zapret2DpiBypass(unit_dirs=()).install()
    assert ok is False
    assert "install.sh" in message and "root" in message


def test_zapret_install_command_runner() -> None:
    ok_runner = RecordingRunner(FakeCompleted(0))
    bypass = Zapret2DpiBypass(unit_dirs=(),
                              install_command=["bash", "/usr/bin/install.sh"],
                              runner=ok_runner)
    assert bypass.install() == (True, "установка zapret2 выполнена")
    assert ok_runner.calls[0][0] == ["bash", "/usr/bin/install.sh"]
    bad_runner = RecordingRunner(FakeCompleted(1, stderr="paru: ошибка\n"))
    bypass_bad = Zapret2DpiBypass(unit_dirs=(),
                                  install_command=["bash", "/usr/bin/i.sh"],
                                  runner=bad_runner)
    ok, message = bypass_bad.install()
    assert ok is False and "paru: ошибка" in message


def test_zapret_install_command_exception() -> None:
    def boom(command, timeout):
        raise OSError("нет прав")
    bypass = Zapret2DpiBypass(unit_dirs=(), install_command=["x"],
                              runner=boom)
    ok, message = bypass.install()
    assert ok is False and "OSError" in message


# ----------------------------------------------------------- SingBoxTun

@_LIVENESS_SKIP
def test_tun_start_argv_and_pid_file(tmp_path: Path) -> None:
    config = tmp_path / "singbox.json"
    config.write_text("{}")
    pid_path = tmp_path / "singbox.pid"
    captured: list[list] = []

    class FakeProcess:
        pid = os.getpid()  # свой же процесс — точно жив (детерминированно)

    def fake_popen(argv):
        captured.append(list(argv))
        return FakeProcess()

    tun = SingBoxTun(config_path=config, pid_path=pid_path,
                     popen=fake_popen)
    assert tun.start() is True
    assert captured == [["sing-box", "run", "-c", str(config)]]
    assert pid_path.read_text().strip() == str(os.getpid())
    assert tun.status() == {"running": True, "pid": os.getpid(),
                            "config": str(config)}


def test_tun_custom_argv(tmp_path: Path) -> None:
    captured: list[list] = []

    class FakeProcess:
        pid = 1

    tun = SingBoxTun(config_path=tmp_path / "c.json",
                     run_argv=["sing-box", "run", "--check"],
                     popen=lambda argv: captured.append(list(argv))
                     or FakeProcess())
    tun.start()
    assert captured == [["sing-box", "run", "--check"]]


@_LIVENESS_SKIP
def test_tun_start_idempotent_when_alive(tmp_path: Path) -> None:
    pid_path = tmp_path / "singbox.pid"
    pid_path.write_text(f"{os.getpid()}\n")  # свой же pid — точно жив

    def forbidden_popen(argv):
        raise AssertionError("popen не должен вызываться")

    tun = SingBoxTun(config_path=tmp_path / "c.json", pid_path=pid_path,
                     popen=forbidden_popen)
    assert tun.start() is True  # уже работает — идемпотентный успех


def test_tun_start_popen_failure(tmp_path: Path) -> None:
    def bad_popen(argv):
        raise OSError("sing-box не найден")
    tun = SingBoxTun(config_path=tmp_path / "c.json", popen=bad_popen)
    assert tun.start() is False


def test_tun_stop_no_pid_is_success(tmp_path: Path) -> None:
    tun = SingBoxTun(config_path=tmp_path / "c.json",
                     pid_path=tmp_path / "absent.pid")
    assert tun.stop() is True  # не работает — цель достигнута


def test_tun_stop_dead_pid_cleans_file(tmp_path: Path) -> None:
    pid_path = tmp_path / "singbox.pid"
    pid_path.write_text("99999999\n")  # выше pid_max — заведомо мёртв
    terminated: list[int] = []
    tun = SingBoxTun(config_path=tmp_path / "c.json", pid_path=pid_path,
                     terminate=terminated.append)
    assert tun.stop() is True
    assert terminated == []  # мёртвый pid не сигналим
    assert not pid_path.exists()


@_LIVENESS_SKIP
def test_tun_real_child_lifecycle(tmp_path: Path) -> None:
    # настоящий дочерний процесс: /proc-жизнь проверяется честно
    config = tmp_path / "singbox.json"
    config.write_text("{}")
    pid_path = tmp_path / "singbox.pid"
    children: list[subprocess.Popen] = []

    def popen_sleep(argv):
        child = subprocess.Popen(["sleep", "5"])
        children.append(child)
        return child

    tun = SingBoxTun(config_path=config, pid_path=pid_path,
                     popen=popen_sleep)
    try:
        assert tun.start() is True
        status = tun.status()
        assert status["running"] is True
        assert status["pid"] == int(pid_path.read_text())
        assert tun.stop() is True
        for child in children:
            child.wait(timeout=5)  # сородич-родитель убирает зомби
        assert tun.status()["running"] is False
        assert not pid_path.exists()
    finally:
        for child in children:
            try:
                child.kill()
                child.wait(timeout=2)
            except Exception:  # noqa: BLE001
                pass


def test_tun_broken_pid_file_is_no_process(tmp_path: Path) -> None:
    # мусор в pid-файле — «процесса нет», а не падение (образец liveness)
    pid_path = tmp_path / "singbox.pid"
    pid_path.write_text("abc\n", encoding="utf-8")
    tun = SingBoxTun(config_path=tmp_path / "c.json", pid_path=pid_path)
    assert tun.status()["running"] is False
    assert tun.stop() is True


def test_tun_start_without_recorded_pid(tmp_path: Path) -> None:
    # popen вернул pid=0 — процесс запущен, но pid-файл не записан
    class ZeroPid:
        pid = 0

    tun = SingBoxTun(config_path=tmp_path / "c.json",
                     pid_path=tmp_path / "singbox.pid",
                     popen=lambda argv: ZeroPid())
    assert tun.start() is True
    assert not (tmp_path / "singbox.pid").exists()


@_LIVENESS_SKIP
def test_tun_no_pid_path_keeps_controllability(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F06: SingBoxTun без pid_path — in-memory дескриптор не
    # даёт потерять процесс: статус точный, повторный старт не дублирует
    # запуск, остановка наблюдаема.
    config = tmp_path / "singbox.json"
    config.write_text("{}")
    launched: list[list] = []

    class FakeProcess:
        pid = os.getpid()  # свой же процесс — точно жив (/proc)

    def fake_popen(argv):
        launched.append(list(argv))
        return FakeProcess()

    terminated: list[int] = []
    tun = SingBoxTun(config_path=config, popen=fake_popen,
                     terminate=terminated.append)
    assert tun.start() is True
    status = tun.status()
    assert status["running"] is True and status["pid"] == os.getpid()
    # Повторный старт — без второго запуска (один процесс).
    assert tun.start() is True
    assert len(launched) == 1
    # Остановка наблюдаема: terminate вызван (шов — не сигналим сами себе).
    assert tun.stop() is True
    assert terminated == [os.getpid()]


@_LIVENESS_SKIP
def test_tun_stop_reused_pid_not_terminated(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F07: pid-файловый PID переустановлен — время создания
    # расходится с моментом записи файла — чужой процесс не сигналим.
    pid_path = tmp_path / "singbox.pid"
    pid_path.write_text(f"{os.getpid()}\n")
    old = time.time() - 100
    os.utime(pid_path, (old, old))  # файл записан «давным-давно»
    terminated: list[int] = []
    # Процесс (свой же) «создан» только что — расхождение больше допуска.
    tun = SingBoxTun(config_path=tmp_path / "c.json", pid_path=pid_path,
                     terminate=terminated.append,
                     started_fn=lambda pid: time.time())
    assert tun.stop() is True
    assert terminated == []  # чужой процесс не тронут


def test_elevation_empty_command_is_false() -> None:
    runner = RecordingRunner()
    elevation = PkexecElevation({"act": []}, runner=runner)
    assert elevation.elevate("act") is False
    assert runner.calls == []


def test_installer_remove_platform_form_is_false(tmp_path: Path) -> None:
    # «платформенная» форма (без file/assets) — имя не разрешить, shell-часть
    manifest = {"components": {"zapret2": {"windows": {"repo": "a/b"}}}}
    installer = _installer(tmp_path, manifest)
    assert installer.remove_component("zapret2") is False


def test_tun_refresh_anti_loop() -> None:
    calls: list[int] = []
    tun = SingBoxTun(config_path=Path("/tmp/x.json"),
                     reload_fn=lambda: calls.append(1))
    tun.refresh_anti_loop()
    assert calls == [1]
    quiet = SingBoxTun(config_path=Path("/tmp/x.json"))
    quiet.refresh_anti_loop()  # без шва — no-op, без падения


# ------------------------------------------------------- NoopSystemProxy

def test_noop_system_proxy_not_applicable() -> None:
    proxy = NoopSystemProxy()
    assert proxy.enable("127.0.0.1", 8080) is False
    assert proxy.disable() is False
    assert proxy.is_ours() is False


# ------------------------------------------------------ PkexecElevation

def test_elevation_pkexec_command_map() -> None:
    runner = RecordingRunner(FakeCompleted(0))
    elevation = PkexecElevation(
        {"install-zapret": ["bash", "/usr/bin/inst.sh"]}, runner=runner)
    assert elevation.elevate("install-zapret") is True
    assert runner.calls[0][0] == ["pkexec", "bash", "/usr/bin/inst.sh"]


def test_elevation_sudo_mode_and_failures() -> None:
    runner = RecordingRunner(FakeCompleted(0))
    elevation = PkexecElevation({"act": ["true"]}, sudo_mode=True,
                                runner=runner)
    assert elevation.elevate("act") is True
    assert runner.calls[0][0] == ["sudo", "-n", "true"]
    denied = PkexecElevation({"act": ["true"]},
                             runner=RecordingRunner(FakeCompleted(1)))
    assert denied.elevate("act") is False

    def boom(command, timeout):
        raise OSError("нет pkexec")
    broken = PkexecElevation({"act": ["true"]}, runner=boom)
    assert broken.elevate("act") is False


def test_elevation_unknown_action_never_runs() -> None:
    runner = RecordingRunner()
    elevation = PkexecElevation({"act": ["true"]}, runner=runner)
    assert elevation.elevate("чего-не-знаю") is False
    assert elevation.elevate("") is False
    assert elevation.elevate(None) is False
    assert runner.calls == []


# --------------------------------------------------- GatewayPollingWatch

def test_network_watch_fires_on_change_then_stabilizes() -> None:
    # смена шлюза — изнутри колбэка: гонки с тиками нет
    state = {"gw": "net-a"}
    seen: list[str | None] = []
    switched = {"done": False}
    second = threading.Event()

    def callback(value):
        seen.append(value)
        if not switched["done"]:
            switched["done"] = True
            state["gw"] = "net-b"
        elif len(seen) == 2:
            second.set()

    watch = GatewayPollingWatch(gateway_fn=lambda: state["gw"],
                                interval=0.01)
    watch.on_change(callback)
    assert second.wait(timeout=3), "смена шлюза не дошла"
    # стабилизация: шлюз больше не меняется — новых вызовов быть не должно
    # (мутация «тик всегда» за эти ~20 тиков наплодила бы повторов)
    time.sleep(0.2)
    watch.stop()
    assert seen == ["net-a", "net-b"]


def test_network_watch_survives_probe_and_callback_errors() -> None:
    state = {"gw": "net-a", "fail": True}
    seen: list[str | None] = []
    calls = {"n": 0}
    done = threading.Event()

    def callback(value):
        calls["n"] += 1
        seen.append(value)
        if calls["n"] == 1:
            raise RuntimeError("баг подписчика")  # первый — падает
        done.set()

    def probe():
        if state["fail"]:
            raise OSError("сеть недоступна")
        return state["gw"]

    watch = GatewayPollingWatch(gateway_fn=probe, interval=0.01)
    watch.on_change(callback)
    time.sleep(0.05)  # тики с ошибкой пробы пропущены, поток жив
    state["fail"] = False
    # ждём первый успешный вызов (он падает — поток должен выжить),
    # и только потом создаём изменение: гонки с тиками нет
    deadline = time.time() + 3
    while calls["n"] == 0 and time.time() < deadline:
        time.sleep(0.005)
    assert calls["n"] >= 1
    state["gw"] = "net-b"
    assert done.wait(timeout=3), "поток не выжил после исключения"
    watch.stop()
    assert seen == ["net-a", "net-b"]


def test_network_watch_stop_idempotent() -> None:
    watch = GatewayPollingWatch(gateway_fn=lambda: "x", interval=0.01)
    watch.on_change(lambda value: None)
    watch.stop()
    watch.stop()  # повтор — без падения
    assert watch._thread is not None and not watch._thread.is_alive()


# --------------------------------------------------- ManifestComponentInstaller

class FakeHttp:
    def __init__(self, body: bytes = PAYLOAD, code: int = 200) -> None:
        self._body = body
        self._code = code

    def get(self, url, *, timeout=25.0, max_bytes=512 * 1024):
        return self._code, self._body


class FakeLocks:
    def __init__(self) -> None:
        self.released: list[str] = []

    def acquire(self, key, timeout=10.0):
        return True

    def release(self, key):
        self.released.append(key)


def _manifest(file_name: str = "geosite.dat", sha: str = PAYLOAD_SHA,
              platform_key: str | None = None) -> dict:
    component = {"repo": "1andrevich/Re-filter-lists", "pinned": "25112026",
                 "release_tag": "25112026"}
    if platform_key is None:
        component.update({"file": file_name, "sha256": sha})
    else:
        component["assets"] = {platform_key: {"file": file_name,
                                              "sha256": sha}}
    return {"components": {"refilter": component}}


def _installer(tmp_path: Path, manifest: dict, platform_key="linux-amd64",
               http=None):
    return ManifestComponentInstaller(
        manifest, http=http or FakeHttp(), fs=LocalFs(), locks=FakeLocks(),
        target_dir=tmp_path, platform_key=platform_key)


def test_installer_install_file_form(tmp_path: Path) -> None:
    installer = _installer(tmp_path, _manifest())
    ok, detail = installer.install_component("refilter")
    assert ok is True
    assert Path(detail).name == "geosite.dat"
    assert (tmp_path / "geosite.dat").read_bytes() == PAYLOAD


def test_installer_install_assets_form(tmp_path: Path) -> None:
    manifest = _manifest("TgWsProxy_linux_amd64", platform_key="linux-amd64")
    ok, detail = _installer(tmp_path, manifest).install_component("refilter")
    assert ok is True and Path(detail).name == "TgWsProxy_linux_amd64"
    # другой платформенный ключ — честный отказ
    ok2, detail2 = _installer(
        tmp_path, manifest, platform_key="win-amd64").install_component(
        "refilter")
    assert ok2 is False and "нет ассета" in detail2


def test_installer_failures(tmp_path: Path) -> None:
    ok, detail = _installer(tmp_path, _manifest()).install_component(
        "absent")
    assert ok is False and "не найден" in detail
    ok, detail = _installer(
        tmp_path, _manifest(sha="0" * 64)).install_component("refilter")
    assert ok is False and "sha256" in detail
    ok, detail = _installer(tmp_path, _manifest(),
                            http=FakeHttp(code=404)).install_component(
        "refilter")
    assert ok is False and "HTTP 404" in detail


def test_installer_remove_component(tmp_path: Path) -> None:
    installer = _installer(tmp_path, _manifest())
    installer.install_component("refilter")
    assert (tmp_path / "geosite.dat").exists()
    assert installer.remove_component("refilter") is True
    assert not (tmp_path / "geosite.dat").exists()
    assert installer.remove_component("refilter") is True  # уже нет — успех
    assert installer.remove_component("absent") is False   # имя не разрешить


def test_installer_remove_rejects_unsafe_name(tmp_path: Path) -> None:
    # подменённый манифест не уведёт удаление за пределы каталога
    manifest = _manifest("../evil.dat")
    victim = tmp_path.parent / "evil.dat"
    victim.write_text("цел", encoding="utf-8")
    try:
        assert _installer(tmp_path, manifest).remove_component("refilter") \
            is False
        assert victim.read_text(encoding="utf-8") == "цел"
    finally:
        victim.unlink(missing_ok=True)

"""Адаптеры Windows (фаза 5, подшаг 5C, D-043).

Контрактные тесты с фейковой платформой (PLAN §9): реальные sc.exe/UAC/
winreg/tasklist тесты не зовутся — швы ``runner``/``elevate_fn``/
``is_admin_fn``/``popen``/``terminate``/``alive_fn``/``winreg_module``/
``shell_execute_fn``/``refresh_fn`` подставляются фейками. Реальная
платформа — CI windows (прецедент issue #2).

Паттерны-источники (вендоренный bypass-tray v2.0.3.1): ``actions.py``
(sc.exe OEM-декод, service_state, _elevate/_elevate_batch), ``tun.py``
(state-файл pid, taskkill /f /pid), ``xray.py`` (set_system_proxy: бэкап
чужих настроек один раз, «не наш — не трогаем»).
"""

from __future__ import annotations

import json
import os
import time
from pathlib import Path
from typing import Any

import pytest

from bypass_manager.platforms import base
from bypass_manager.platforms.common import (
    GatewayPollingWatch as CommonWatch,
)
from bypass_manager.platforms.common import (
    ManifestComponentInstaller as CommonInstaller,
)
from bypass_manager.platforms.linux import (
    GatewayPollingWatch as LinuxWatch,
)
from bypass_manager.platforms.linux import (
    ManifestComponentInstaller as LinuxInstaller,
)
from bypass_manager.platforms.windows import (
    GatewayPollingWatch,
    ManifestComponentInstaller,
    RegistrySystemProxy,
    Tun2SocksTun,
    UacElevation,
    WindowsProcesses,
    WindowsServices,
    WinwsDpiBypass,
)
from bypass_manager.platforms.windows.proxy import KEY_PATH as PROXY_KEY_PATH
from bypass_manager.platforms.windows.services import _decode


class FakeCompleted:
    def __init__(self, returncode: int = 0, stdout: bytes = b"",
                 stderr: bytes = b"") -> None:
        self.returncode = returncode
        self.stdout = stdout
        self.stderr = stderr


class RecordingRunner:
    """Шов runner: пишет команды, возвращает заготовленный результат."""

    def __init__(self, result=None, results=None) -> None:
        self.calls: list[tuple[list, float]] = []
        self._result = result if result is not None \
            else FakeCompleted(stdout=b"")
        self._results = list(results or [])

    def __call__(self, command, timeout):
        self.calls.append(([str(item) for item in command], timeout))
        if self._results:
            return self._results.pop(0)
        return self._result


class FakeServices:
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
    assert isinstance(WindowsServices(), base.Services)
    assert isinstance(WinwsDpiBypass(), base.DpiBypass)
    assert isinstance(Tun2SocksTun(state_path=Path("/tmp/x.json")), base.Tun)
    assert isinstance(RegistrySystemProxy(), base.SystemProxy)
    assert isinstance(UacElevation(), base.Elevation)
    assert isinstance(WindowsProcesses(), base.Processes)


def test_os_agnostic_adapters_shared_between_packages() -> None:
    # ОС-независимые адаптеры — одни и те же объекты в common/linux/windows
    assert CommonWatch is LinuxWatch is GatewayPollingWatch
    assert CommonInstaller is LinuxInstaller is ManifestComponentInstaller


def test_decode_oem_chain() -> None:
    assert _decode(None) == ""
    assert _decode(b"") == ""
    assert _decode("plain".encode("utf-8")) == "plain"
    # cp866 — полная однобайтовая кодовая страница: декод не падает и на мусоре
    # (цепочка tray побайтово: utf-8 → cp866 → cp1251 → replace; cp866
    # практически никогда не отказывает — свойство оригинала сохранено)
    assert _decode("состояние".encode("cp866")) == "состояние"
    assert isinstance(_decode(b"\xff\xfe\x00garbage"), str)


# ------------------------------------------------------- WindowsServices

def test_services_query_states() -> None:
    cases = [(b"STATE : 4 RUNNING\n", "running"),
             (b"STATE : 1 STOPPED\n", "stopped"),
             (b"STATE : 3 PAUSED\nSTART_PENDING\n", "pending"),
             (b"[SC] QueryServiceConfig FAILED 1060\n", "absent"),
             (b"", "absent")]
    for stdout, expected in cases:
        runner = RecordingRunner(FakeCompleted(stdout=stdout))
        assert WindowsServices(runner=runner).query("zapret") == expected


def test_services_query_errors_and_validation() -> None:
    def boom(command, timeout):
        raise OSError("sc.exe отсутствует")
    assert WindowsServices(runner=boom).query("zapret") == "absent"
    runner = RecordingRunner()
    services = WindowsServices(runner=runner)
    assert services.query("-bad") == "absent"
    assert services.query("a b") == "absent"
    assert runner.calls == []


def test_services_state_protocol_mapping() -> None:
    # pending/absent → unknown (протокол знает три состояния)
    pending = RecordingRunner(FakeCompleted(
        stdout=b"START_PENDING\n"))
    assert WindowsServices(runner=pending).state("zapret") == "unknown"
    running = RecordingRunner(FakeCompleted(stdout=b"STATE : 4 RUNNING"))
    assert WindowsServices(runner=running).state("zapret") == "running"
    stopped = RecordingRunner(FakeCompleted(stdout=b"STATE : 1 STOPPED"))
    assert WindowsServices(runner=stopped).state("zapret") == "stopped"


def test_services_control_commands_and_admin_path() -> None:
    runner = RecordingRunner(FakeCompleted(returncode=0))
    services = WindowsServices(runner=runner, is_admin_fn=lambda: True)
    assert services.start("zapret") is True
    assert services.stop("zapret") is True
    assert [call[0] for call in runner.calls] == [
        ["sc.exe", "start", "zapret"],
        ["sc.exe", "stop", "zapret"],
    ]


# --- аудит c2dbaa8, F05: перезапуск = stop + start (sc.exe restart нет) ----

def test_services_restart_running_is_stop_plus_start() -> None:
    # Рабочая служба: query(running) → stop → query(stopped) → start →
    # query(running). Команды stop/start — через шов элевации (админ).
    runner = RecordingRunner(results=[
        FakeCompleted(stdout=b"STATE : 4 RUNNING"),   # query: running
        FakeCompleted(returncode=0),                   # stop
        FakeCompleted(stdout=b"STATE : 1 STOPPED"),   # query: stopped
        FakeCompleted(returncode=0),                   # start
        FakeCompleted(stdout=b"STATE : 4 RUNNING"),   # query: running
    ])
    services = WindowsServices(runner=runner, is_admin_fn=lambda: True,
                               restart_timeout=5.0, poll_interval=0)
    assert services.restart("zapret") is True
    assert [call[0] for call in runner.calls] == [
        ["sc.exe", "query", "zapret"],
        ["sc.exe", "stop", "zapret"],
        ["sc.exe", "query", "zapret"],
        ["sc.exe", "start", "zapret"],
        ["sc.exe", "query", "zapret"],
    ]


def test_services_restart_stopped_service_starts_only() -> None:
    # Остановленная служба: stop не вызывается (иначе ошибка), только start.
    runner = RecordingRunner(results=[
        FakeCompleted(stdout=b"STATE : 1 STOPPED"),   # query: stopped
        FakeCompleted(returncode=0),                   # start
        FakeCompleted(stdout=b"STATE : 4 RUNNING"),   # query: running
    ])
    services = WindowsServices(runner=runner, is_admin_fn=lambda: True,
                               restart_timeout=5.0, poll_interval=0)
    assert services.restart("zapret") is True
    assert [call[0] for call in runner.calls] == [
        ["sc.exe", "query", "zapret"],
        ["sc.exe", "start", "zapret"],
        ["sc.exe", "query", "zapret"],
    ]


def test_services_restart_stop_denied() -> None:
    # Отказ в доступе на остановке: перезапуск не состоялся.
    runner = RecordingRunner(results=[
        FakeCompleted(stdout=b"STATE : 4 RUNNING"),   # query: running
        FakeCompleted(returncode=5),                   # stop: отказ
    ])
    services = WindowsServices(runner=runner, is_admin_fn=lambda: True,
                               restart_timeout=5.0, poll_interval=0)
    assert services.restart("zapret") is False


def test_services_restart_stuck_pending_times_out() -> None:
    # Зависшее переходное состояние: query всегда PENDING — состояние не
    # достигнуто, общий дедлайн истёк (ожидание не вечное).
    calls: list[list] = []

    def runner(command, timeout):
        calls.append([str(item) for item in command])
        if command[1] == "query":
            return FakeCompleted(stdout=b"STATE : 3 PAUSED\nSTOP_PENDING")
        return FakeCompleted(returncode=0)

    services = WindowsServices(runner=runner, is_admin_fn=lambda: True,
                               restart_timeout=0.05, poll_interval=0.005)
    assert services.restart("zapret") is False
    assert ["sc.exe", "stop", "zapret"] in calls


def test_services_elevation_seam_when_not_admin() -> None:
    runner = RecordingRunner()
    elevated: list[list] = []

    def elevate(command):
        elevated.append(list(command))
        return True

    services = WindowsServices(runner=runner, is_admin_fn=lambda: False,
                               elevate_fn=elevate)
    assert services.start("zapret") is True
    assert elevated == [["sc.exe", "start", "zapret"]]
    assert runner.calls == []  # напрямую не звали — не админ


def test_services_failure_paths() -> None:
    denied = RecordingRunner(FakeCompleted(returncode=1058))
    assert WindowsServices(runner=denied).start("zapret") is False
    def boom(command, timeout):
        raise FileNotFoundError("sc.exe")
    assert WindowsServices(runner=boom).stop("zapret") is False
    runner = RecordingRunner()
    services = WindowsServices(runner=runner)
    assert services.start("-bad") is False  # валидация имени
    assert runner.calls == []


# ------------------------------------------------------ WinwsDpiBypass

def test_dpi_install_default_honest() -> None:
    ok, message = WinwsDpiBypass().install()
    assert ok is False and "приложения" in message


def test_dpi_install_command_seam() -> None:
    runner = RecordingRunner(FakeCompleted(returncode=0))
    bypass = WinwsDpiBypass(install_command=["sc.exe", "create", "winws"],
                            runner=runner)
    assert bypass.install() == (True, "установка zapret выполнена")
    bad = RecordingRunner(FakeCompleted(
        returncode=1, stderr="ошибка службы\n".encode("utf-8")))
    bypass_bad = WinwsDpiBypass(install_command=["x"], runner=bad)
    ok, message = bypass_bad.install()
    assert ok is False and "ошибка службы" in message


def test_dpi_start_stop_delegation() -> None:
    services = FakeServices()
    bypass = WinwsDpiBypass(services=services)
    assert bypass.start("") is True
    assert bypass.stop() is True
    assert services.calls == [("start", "zapret"), ("stop", "zapret")]


def test_dpi_strategy_seams() -> None:
    services = FakeServices()
    written: list[str] = []

    def writer(text):
        written.append(text)
        return True

    bypass = WinwsDpiBypass(services=services, strategy_writer=writer,
                            strategy_reader=lambda: "tlsrecord split")
    assert bypass.strategy() == "tlsrecord split"
    assert bypass.start("auto") is True
    assert written == ["auto"]
    assert services.calls == [("start", "zapret")]
    # пустая стратегия — запуск без смены (writer не звали)
    assert bypass.start("   ") is True
    assert written == ["auto"]


def test_dpi_strategy_writer_missing_or_failing() -> None:
    services = FakeServices()
    no_writer = WinwsDpiBypass(services=services)
    assert no_writer.start("tlsrecord") is False  # некуда писать — отказ
    assert services.calls == []
    failing = WinwsDpiBypass(services=services,
                             strategy_writer=lambda text: False)
    assert failing.start("tlsrecord") is False
    assert services.calls == []


def test_dpi_strategy_reader_error_is_empty() -> None:
    def broken():
        raise OSError("источник недоступен")
    bypass = WinwsDpiBypass(strategy_reader=broken)
    assert bypass.strategy() == ""
    assert WinwsDpiBypass().strategy() == ""


def test_dpi_install_command_exception() -> None:
    def boom(command, timeout):
        raise OSError("команда недоступна")
    bypass = WinwsDpiBypass(install_command=["x"], runner=boom)
    ok, message = bypass.install()
    assert ok is False and "OSError" in message


def test_dpi_install_command_failure_no_output() -> None:
    runner = RecordingRunner(FakeCompleted(returncode=2))
    bypass = WinwsDpiBypass(install_command=["x"], runner=runner)
    ok, message = bypass.install()
    assert ok is False and "код 2" in message


# --------------------------------------------------------- Tun2SocksTun

def _tun(tmp_path: Path, **kwargs) -> Tun2SocksTun:
    defaults = dict(state_path=tmp_path / "tun-state.json",
                    run_argv=["tun2socks.exe", "-config", "c.json"])
    defaults.update(kwargs)
    return Tun2SocksTun(**defaults)


def test_tun_start_writes_state(tmp_path: Path) -> None:
    captured: list[list] = []

    class FakeProcess:
        pid = 4321

    tun = _tun(tmp_path, popen=lambda argv: captured.append(list(argv))
               or FakeProcess())
    assert tun.start() is True
    assert captured == [["tun2socks.exe", "-config", "c.json"]]
    state = json.loads((tmp_path / "tun-state.json").read_text())
    assert state["pid"] == 4321
    assert "started" in state


def test_tun_start_idempotent_when_alive(tmp_path: Path) -> None:
    (tmp_path / "tun-state.json").write_text(json.dumps({"pid": os.getpid()}))

    def forbidden(argv):
        raise AssertionError("popen не должен вызываться")

    tun = _tun(tmp_path, popen=forbidden, alive_fn=lambda pid: True)
    assert tun.start() is True


def test_tun_start_without_argv_is_honest(tmp_path: Path) -> None:
    tun = Tun2SocksTun(state_path=tmp_path / "s.json")
    assert tun.start() is False  # командная строка не задана


def test_tun_start_popen_failure(tmp_path: Path) -> None:
    def bad(argv):
        raise OSError("tun2socks.exe не найден")
    assert _tun(tmp_path, popen=bad).start() is False


def test_tun_start_process_without_pid(tmp_path: Path) -> None:
    # popen вернул объект без pid: процесс запущен, state не записан
    class NoPid:
        pass

    assert _tun(tmp_path, popen=lambda argv: NoPid()).start() is True
    assert not (tmp_path / "tun-state.json").exists()


def test_tun_default_alive_nt_branch(monkeypatch) -> None:
    # nt-ветка дефолтной alive-проверки: tasklist по pid (мок runner-а)
    from bypass_manager.platforms.windows import tun as tun_module
    monkeypatch.setattr(os, "name", "nt")
    runner = RecordingRunner(FakeCompleted(
        stdout=b"Image Name     PID\n====\ntun2socks.exe  4321 K\n"))
    assert tun_module._default_alive(4321, runner) is True
    assert runner.calls[0][0][:3] == ["tasklist", "/FI", "PID eq 4321"]
    empty = RecordingRunner(FakeCompleted(
        stdout=b"INFO: No tasks are running which match.\n"))
    assert tun_module._default_alive(9999, empty) is False


def test_tun_stop_alive_terminates(tmp_path: Path) -> None:
    (tmp_path / "tun-state.json").write_text(json.dumps({"pid": 4321}))
    terminated: list[int] = []
    tun = _tun(tmp_path, terminate=terminated.append,
               alive_fn=lambda pid: pid == 4321)
    assert tun.stop() is True
    assert terminated == [4321]
    assert not (tmp_path / "tun-state.json").exists()


def test_tun_stop_dead_pid_cleans_state(tmp_path: Path) -> None:
    (tmp_path / "tun-state.json").write_text(json.dumps({"pid": 4321}))
    terminated: list[int] = []
    tun = _tun(tmp_path, terminate=terminated.append,
               alive_fn=lambda pid: False)
    assert tun.stop() is True
    assert terminated == []
    assert not (tmp_path / "tun-state.json").exists()


def test_tun_stop_no_state_is_success(tmp_path: Path) -> None:
    assert _tun(tmp_path).stop() is True  # не работает — цель достигнута


def test_tun_stop_terminate_failure(tmp_path: Path) -> None:
    (tmp_path / "tun-state.json").write_text(json.dumps({"pid": 4321}))

    def bad(pid):
        raise OSError("отказ")

    tun = _tun(tmp_path, terminate=bad, alive_fn=lambda pid: True)
    assert tun.stop() is False


def test_tun_status_state_file(tmp_path: Path) -> None:
    tun = _tun(tmp_path, alive_fn=lambda pid: pid == os.getpid())
    assert tun.status()["running"] is False
    (tmp_path / "tun-state.json").write_text(json.dumps({"pid": os.getpid()}))
    status = tun.status()
    assert status["running"] is True and status["pid"] == os.getpid()


@pytest.mark.skipif(os.name == "nt",
                    reason="на nt _default_alive идёт через tasklist раннером — "
                           "POSIX-ветка /proc пинится только на POSIX")
def test_tun_default_alive_posix_uses_proc() -> None:
    # дефолтная alive-проверка на POSIX — /proc (runner не нужен)
    runner = RecordingRunner()
    from bypass_manager.platforms.windows.tun import _default_alive
    assert _default_alive(os.getpid(), runner) is True
    assert _default_alive(99999999, runner) is False
    assert runner.calls == []


def test_tun_refresh_anti_loop() -> None:
    calls: list[int] = []
    tun = Tun2SocksTun(state_path=Path("/tmp/bm-test-tun-state.json"),
                       reload_fn=lambda: calls.append(1))
    tun.refresh_anti_loop()
    assert calls == [1]
    Tun2SocksTun(state_path=Path("/tmp/x.json")).refresh_anti_loop()  # no-op


def test_tun_state_unavailable_keeps_controllability(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F06: state-файл недоступен (путь указывает в каталог —
    # чтение/запись падают). In-memory дескриптор не даёт потерять процесс:
    # статус точный, повторный старт не дублирует запуск, остановка
    # наблюдаема. Раньше: start=True, running=False, второй старт поднимал
    # второй процесс, stop возвращал успех при нуле вызовов terminate.
    state = tmp_path / "tun-state.json"
    state.mkdir()  # каталог вместо файла — state не читается и не пишется
    launched: list[list] = []

    class FakeProcess:
        pid = 4321

    terminated: list[int] = []
    tun = _tun(tmp_path, state_path=state,
               popen=lambda argv: launched.append(list(argv)) or FakeProcess(),
               terminate=terminated.append,
               alive_fn=lambda pid: pid == 4321)
    assert tun.start() is True
    # Точный статус: процесс жив (по дескриптору, не по state-файлу).
    status = tun.status()
    assert status["running"] is True and status["pid"] == 4321
    # Повторный старт — без второго запуска (один процесс).
    assert tun.start() is True
    assert len(launched) == 1
    # Остановка наблюдаема: terminate вызван.
    assert tun.stop() is True
    assert terminated == [4321]


def test_tun_stop_reused_pid_not_terminated(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F07: state-файловый PID переустановлен чужим процессом
    # (время создания расходится с сохранённым стартом) — чужой процесс не
    # сигналим, остановка безопасна.
    state = tmp_path / "tun-state.json"
    started = time.time() - 100  # старт был 100 секунд назад
    state.write_text(json.dumps({"pid": 4321, "started": started}))
    terminated: list[int] = []
    # Процесс с pid 4321 «создан» только что — это чужой процесс.
    tun = _tun(tmp_path, state_path=state, terminate=terminated.append,
               alive_fn=lambda pid: pid == 4321,
               started_fn=lambda pid: time.time())
    assert tun.stop() is True  # не остановили чужой — цель достигнута
    assert terminated == []    # чужой процесс не тронут


def test_tun_stop_matching_start_terminates(tmp_path: Path) -> None:
    # Время создания совпадает с сохранённым стартом — это наш процесс,
    # сигнал отправляется (проверка не чрезмерна).
    state = tmp_path / "tun-state.json"
    started = time.time()
    state.write_text(json.dumps({"pid": 4321, "started": started}))
    terminated: list[int] = []
    tun = _tun(tmp_path, state_path=state, terminate=terminated.append,
               alive_fn=lambda pid: pid == 4321,
               started_fn=lambda pid: started)
    assert tun.stop() is True
    assert terminated == [4321]


# ---------------------------------------------------- RegistrySystemProxy

class FakeKey(dict):
    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class FakeWinreg:
    """Шов winreg: реестр HKCU на словаре (контрактные тесты на любой ОС)."""

    HKEY_CURRENT_USER = "HKCU"
    REG_DWORD = 4
    REG_SZ = 1
    KEY_SET_VALUE = 2
    KEY_QUERY_VALUE = 1

    def __init__(self) -> None:
        self.keys: dict[str, FakeKey] = {}
        self.fail = False

    def _key(self, path):
        if self.fail:
            raise OSError("реестр недоступен")
        return self.keys.setdefault(path, FakeKey())

    def CreateKeyEx(self, root, path, reserved, access):
        return self._key(path)

    def OpenKey(self, root, path, reserved, access):
        return self._key(path)

    def QueryValueEx(self, key, name):
        if self.fail or name not in key:
            raise OSError(f"значение отсутствует: {name}")
        return key[name][0], key[name][1]

    def SetValueEx(self, key, name, reserved, kind, value):
        if self.fail:
            raise OSError("реестр недоступен")
        key[name] = (value, kind)

    def DeleteValue(self, key, name):
        if self.fail or name not in key:
            raise OSError(f"значение отсутствует: {name}")
        del key[name]


def _proxy(tmp_path: Path, winreg: Any = None, **kwargs):
    return RegistrySystemProxy(winreg_module=winreg or FakeWinreg(),
                               backup_path=tmp_path / "proxy_backup.json",
                               **kwargs)


def test_proxy_enable_writes_own_and_backs_up_foreign(tmp_path: Path) -> None:
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey(
        {"ProxyServer": ("corp:8080", 1), "ProxyEnable": (1, 4)})
    proxy = _proxy(tmp_path, reg)
    assert proxy.enable("127.0.0.1", 10818) is True
    key = reg.keys[PROXY_KEY_PATH]
    assert key["ProxyEnable"] == (1, 4)
    assert key["ProxyServer"] == ("127.0.0.1:10818", 1)
    backup = json.loads((tmp_path / "proxy_backup.json").read_text())
    assert backup["ProxyServer"] == "corp:8080"  # чужие настройки спасены
    assert proxy.is_ours() is True


def test_proxy_backup_written_once(tmp_path: Path) -> None:
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey(
        {"ProxyServer": ("corp:8080", 1)})
    proxy = _proxy(tmp_path, reg)
    proxy.enable("127.0.0.1", 10818)
    first = (tmp_path / "proxy_backup.json").read_text()
    # повторное включение: свой прокси уже стоит — бэкап НЕ перезаписывается
    reg.keys[PROXY_KEY_PATH]["ProxyServer"] = ("corp:8080", 1)
    proxy.enable("127.0.0.1", 10818)
    assert (tmp_path / "proxy_backup.json").read_text() == first


def test_proxy_disable_restores_foreign_backup(tmp_path: Path) -> None:
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey(
        {"ProxyServer": ("corp:8080", 1), "ProxyOverride": ("<local>", 1)})
    proxy = _proxy(tmp_path, reg)
    proxy.enable("127.0.0.1", 10818)
    assert proxy.disable() is True
    key = reg.keys[PROXY_KEY_PATH]
    assert key["ProxyServer"] == ("corp:8080", 1)  # пользовательские вернулись
    assert not (tmp_path / "proxy_backup.json").exists()


def test_proxy_disable_without_backup_just_off(tmp_path: Path) -> None:
    reg = FakeWinreg()
    proxy = _proxy(tmp_path, reg)
    proxy.enable("127.0.0.1", 10818)
    (tmp_path / "proxy_backup.json").unlink()  # бэкапа нет — просто выключаем
    assert proxy.disable() is True
    key = reg.keys[PROXY_KEY_PATH]
    assert key["ProxyEnable"] == (0, 4)
    assert "ProxyServer" not in key


def test_proxy_disable_keeps_foreign(tmp_path: Path) -> None:
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey(
        {"ProxyServer": ("corp:8080", 1), "ProxyEnable": (1, 4)})
    proxy = _proxy(tmp_path, reg)
    assert proxy.disable() is True  # не наш прокси — не трогаем
    key = reg.keys[PROXY_KEY_PATH]
    assert key["ProxyServer"] == ("corp:8080", 1)
    assert key["ProxyEnable"] == (1, 4)


def test_proxy_is_ours_semantics(tmp_path: Path) -> None:
    reg = FakeWinreg()
    proxy = _proxy(tmp_path, reg)
    assert proxy.is_ours() is False  # пусто — не наш
    proxy.enable("127.0.0.1", 10818)
    assert proxy.is_ours() is True
    reg.keys[PROXY_KEY_PATH]["ProxyServer"] = ("corp:8080", 1)
    assert proxy.is_ours() is False  # чужой — не наш


def test_proxy_override_and_refresh(tmp_path: Path) -> None:
    reg = FakeWinreg()
    refreshed: list[int] = []
    proxy = _proxy(tmp_path, reg, refresh_fn=lambda: refreshed.append(1))
    proxy.enable("127.0.0.1", 10818, override="localhost;127.*")
    key = reg.keys[PROXY_KEY_PATH]
    assert key["ProxyOverride"] == ("localhost;127.*", 1)
    assert refreshed == [1]
    proxy.disable()
    assert refreshed == [1, 1]  # уведомление после каждого изменения


def test_proxy_registry_errors_are_false(tmp_path: Path) -> None:
    reg = FakeWinreg()
    reg.fail = True
    proxy = _proxy(tmp_path, reg)
    assert proxy.enable("127.0.0.1", 10818) is False
    assert proxy.disable() is False
    assert proxy.is_ours() is False


def test_proxy_refresh_error_is_swallowed(tmp_path: Path) -> None:
    # уведомление Windows best effort: баг refresh_fn не роняет enable
    def bad_refresh():
        raise OSError("wininet недоступен")
    proxy = _proxy(tmp_path, FakeWinreg(), refresh_fn=bad_refresh)
    assert proxy.enable("127.0.0.1", 10818) is True
    assert proxy.disable() is True


def test_proxy_backup_failure_does_not_block_enable(tmp_path: Path) -> None:
    # бэкап-файл недоступен для записи: включение всё равно выполняется
    blocked = tmp_path / "blocked-backup"
    blocked.mkdir()  # каталог вместо файла — запись упадёт
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey({"ProxyServer": ("corp:8080", 1)})
    proxy = RegistrySystemProxy(winreg_module=reg, backup_path=blocked)
    assert proxy.enable("127.0.0.1", 10818) is True
    assert reg.keys[PROXY_KEY_PATH]["ProxyServer"] == ("127.0.0.1:10818", 1)


def test_proxy_memory_backup_without_path() -> None:
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey(
        {"ProxyServer": ("corp:8080", 1)})
    proxy = RegistrySystemProxy(winreg_module=reg, backup_path=None)
    proxy.enable("127.0.0.1", 10818)
    assert proxy.disable() is True  # бэкап в памяти — чужие вернулись
    assert reg.keys[PROXY_KEY_PATH]["ProxyServer"] == \
        ("corp:8080", 1)


# --- аудит c2dbaa8, F08: ручная смена прокси завершает период владения -----

def test_proxy_manual_change_preserves_latest_foreign(tmp_path: Path) -> None:
    # Исходный сервер corpA. После включения пользователь сменил его на corpB.
    # Ручная смена завершает период владения (устаревший бэкап corpA сброшен);
    # следующий цикл включения/отключения возвращает АКТУАЛЬНЫЙ внешний
    # прокси (corpB), а не устаревший corpA.
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey({"ProxyServer": ("corpA:8080", 1)})
    proxy = _proxy(tmp_path, reg)
    # Цикл 1: включение (бэкап corpA), ручная смена на corpB, отключение.
    assert proxy.enable("127.0.0.1", 10818) is True
    reg.keys[PROXY_KEY_PATH]["ProxyServer"] = ("corpB:8080", 1)  # ручная смена
    assert proxy.disable() is True
    # corpB не наш — не тронут; устаревший бэкап (corpA) сброшен.
    assert reg.keys[PROXY_KEY_PATH]["ProxyServer"] == ("corpB:8080", 1)
    # Цикл 2: включение запомнило актуальный внешний (corpB), отключение
    # вернуло его — последняя внешняя настройка не потеряна.
    assert proxy.enable("127.0.0.1", 10818) is True
    assert proxy.disable() is True
    assert reg.keys[PROXY_KEY_PATH]["ProxyServer"] == ("corpB:8080", 1)


def test_proxy_repeated_enable_without_change_keeps_backup(
        tmp_path: Path) -> None:
    # Повторное включение без внешней смены: бэкап не перезаписывается свой
    # прокси (период владения не прерван — сервер по-прежнему наш).
    reg = FakeWinreg()
    reg.keys[PROXY_KEY_PATH] = FakeKey({"ProxyServer": ("corpA:8080", 1)})
    proxy = _proxy(tmp_path, reg)
    assert proxy.enable("127.0.0.1", 10818) is True
    first = (tmp_path / "proxy_backup.json").read_text()
    assert proxy.enable("127.0.0.1", 10818) is True
    assert (tmp_path / "proxy_backup.json").read_text() == first
    assert json.loads(first)["ProxyServer"] == "corpA:8080"  # внешний, не свой


# -------------------------------------------------------- UacElevation

def test_elevation_success_and_unknown_action() -> None:
    calls: list[list] = []

    def fake_shell(args, cwd):
        calls.append(list(args))
        return 42

    elevation = UacElevation({"install": ["cmd.exe", "/c", "inst.bat"]},
                             shell_execute_fn=fake_shell)
    assert elevation.elevate("install") is True
    assert calls == [["cmd.exe", "/c", "inst.bat"]]
    assert elevation.elevate("чего-не-знаю") is False
    assert elevation.elevate(None) is False
    assert len(calls) == 1


def test_elevation_transient_retry() -> None:
    codes = iter([5, 5, 42])  # SE_ERR_ACCESSDENIED бывает транзиентным
    sleeps: list[float] = []

    def fake_shell(args, cwd):
        return next(codes)

    elevation = UacElevation({"act": ["x"]}, shell_execute_fn=fake_shell,
                             sleep_fn=sleeps.append)
    assert elevation.elevate("act") is True
    assert sleeps == [0.8, 0.8]  # два ретрая с задержкой


def test_elevation_all_attempts_denied() -> None:
    elevation = UacElevation({"act": ["x"]},
                             shell_execute_fn=lambda args, cwd: 5,
                             sleep_fn=lambda seconds: None)
    assert elevation.elevate("act") is False


def test_elevation_empty_command() -> None:
    elevation = UacElevation({"act": []},
                             shell_execute_fn=lambda a, c: 42)
    assert elevation.elevate("act") is False
    assert elevation.elevate_command([]) is False


def test_elevation_batch_writes_bat_and_cleans_stale(tmp_path: Path) -> None:
    captured: list[list] = []

    def fake_shell(args, cwd):
        captured.append([str(a) for a in args])
        return 99

    stale = tmp_path / "bypass-manager-elev-old.bat"
    stale.write_text("@echo off\r\n")
    old = time.time() - 300  # старше BATCH_STALE_SECONDS=120
    os.utime(stale, (old, old))

    elevation = UacElevation(shell_execute_fn=fake_shell,
                             batch_dir=tmp_path)
    assert elevation.elevate_batch(["sc.exe start zapret", "sc.exe start x"]) \
        is True
    assert not stale.exists()  # старый .bat вычищен
    assert len(captured) == 1
    bat_path = Path(captured[0][0])
    assert bat_path.exists()  # новый НЕ удалён сразу (ShellExecute асинхронный)
    with open(bat_path, encoding="utf-8", newline="") as stream:
        content = stream.read()  # \r\n читаем как записаны
    assert content.startswith("@echo off\r\n")
    assert "sc.exe start zapret\r\n" in content
    # переводы строк внутри команды вырезаны (одна команда — одна строка)
    assert "sc.exe start x\r\n" in content
    assert content.count("\r\n") == 3


def test_elevation_default_rejects_on_non_windows() -> None:
    if os.name == "nt":
        pytest.skip("дефолт ShellExecuteW работает только на Windows")
    elevation = UacElevation({"act": ["true"]}, attempts=1)
    assert elevation.elevate("act") is False  # честно: UAC — понятие Windows


# ---------------------------------------------------- WindowsProcesses

def test_windows_processes_kill_pid() -> None:
    runner = RecordingRunner(FakeCompleted(returncode=0))
    processes = WindowsProcesses()
    assert processes.kill_pid(4321, runner=runner) is True
    assert runner.calls[0][0] == ["taskkill", "/f", "/pid", "4321"]
    denied = RecordingRunner(FakeCompleted(returncode=128))
    assert processes.kill_pid(4321, runner=denied) is False
    assert processes.kill_pid(0) is False
    assert processes.kill_pid(-5) is False

    def boom(command, timeout):
        raise OSError("taskkill отсутствует")
    assert processes.kill_pid(4321, runner=boom) is False


@pytest.mark.skipif(os.name == "nt",
                    reason="POSIX-ветка: nt-ветка зовёт PowerShell (CI windows)")
def test_windows_processes_inherits_exact_path_kill() -> None:
    # kill_exact_path/list_by_name — унаследованы от common.SubprocessProcess
    processes = WindowsProcesses()
    assert processes.kill_exact_path(Path("/absent/x.exe")) is False
    assert isinstance(processes.list_by_name("x.exe"), list)

"""Кроссплатформенные реализации портов (фаза 5, подшаг 5A, D-041).

Два класса проверок:
1. реальное поведение на POSIX (tmp-каталоги, локальный сокет, /proc,
   сигналы) — исполнимо на Linux напрямую;
2. Windows-ветки (шлюз ``route print``, kill/list через PowerShell/
   tasklist) — моки subprocess: проверка конструкции команд и разбора
   вывода; реальная платформа — CI windows (прецедент issue #2).

Плюс контракт: каждая реализация подудовывает свой протокол из
``core.services.ports`` (runtime_checkable isinstance).
"""

from __future__ import annotations

import os
import shutil
import socket
import stat
import subprocess
import sys
import time
import urllib.error
from pathlib import Path
from unittest import mock

import pytest

from bypass_manager.core.services import ports
from bypass_manager.platforms import common

POSIX = os.name != "nt"
SLEEP_BIN = shutil.which("sleep")


# ---------------------------------------------------------------- контракт

def test_implementations_satisfy_port_protocols() -> None:
    assert isinstance(common.SystemClock(), ports.Clock)
    assert isinstance(common.LocalFs(), ports.Fs)
    assert isinstance(common.AppPaths("/data"), ports.Paths)
    assert isinstance(common.LockFileLocks(), ports.Locks)
    assert isinstance(common.UrllibHttp(), ports.Http)
    assert isinstance(common.SocketNet(), ports.Net)
    assert isinstance(common.SubprocessProcess(), ports.Process)
    assert isinstance(common.LoggingNotify(), ports.Notify)
    assert isinstance(common.FileSecretsStore(common.LocalFs(),
                                              Path("/tmp/x")),
                      ports.SecretsStore)


# ------------------------------------------------------------------ Clock

def test_system_clock_now_and_sleep() -> None:
    clock = common.SystemClock()
    before = clock.now()
    clock.sleep(0.02)
    assert clock.now() >= before + 0.01


# --------------------------------------------------------------------- Fs

def test_fs_text_bytes_roundtrip(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "конфиг.json"
    fs.write_text(path, '{"ключ": "значение"}')
    assert fs.read_text(path) == '{"ключ": "значение"}'
    assert fs.read_bytes(path) == path.read_bytes()
    fs.write_bytes(path, b"\x00\x01")
    assert fs.read_bytes(path) == b"\x00\x01"


def test_fs_atomic_write_leaves_no_temp(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "data.bin"
    fs.write_bytes(path, b"payload")
    leftovers = [p for p in tmp_path.iterdir() if ".tmp-" in p.name]
    assert leftovers == []
    assert fs.read_bytes(path) == b"payload"


def test_fs_atomic_failure_cleans_temp_and_keeps_target(
        tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    fs = common.LocalFs()
    path = tmp_path / "data.bin"

    def boom(src, dst):
        raise OSError("replace denied")

    monkeypatch.setattr(common.os, "replace", boom)
    with pytest.raises(OSError):
        fs.write_bytes(path, b"payload")
    assert not path.exists()
    assert [p for p in tmp_path.iterdir() if ".tmp-" in p.name] == []


def test_fs_non_atomic_write(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "x.bin"
    fs.write_bytes(path, b"123", atomic=False)
    assert fs.read_bytes(path) == b"123"


@pytest.mark.skipif(os.name != "posix",
                    reason="конкурентная замена одного файла ограничена Windows")
def test_f03_concurrent_writes_unique_temp_names(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F03: два потока пишут одну цель — уникальные временные
    # имена (mkstemp) исключают FileNotFoundError от общего суффикса с PID.
    # В Windows одновременная замена одного файла ограничена платформой,
    # поэтому проверка на POSIX (CI linux).
    import threading
    fs = common.LocalFs()
    path = tmp_path / "shared.bin"
    errors: list[BaseException] = []

    def writer(tag: bytes) -> None:
        try:
            for _ in range(20):
                fs.write_bytes(path, tag * 10)
        except BaseException as exc:  # noqa: BLE001
            errors.append(exc)

    threads = [threading.Thread(target=writer, args=(bytes([i]),))
               for i in range(4)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join(timeout=10)
    assert not errors, errors
    # Итог — валидное содержимое одного из писателей, без мусора.
    assert len(fs.read_bytes(path)) == 10
    leftovers = [p for p in tmp_path.iterdir() if ".tmp-" in p.name]
    assert leftovers == []


@pytest.mark.skipif(os.name != "posix", reason="права POSIX")
def test_f02_atomic_write_keeps_strict_mode(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F02: атомарная запись не расширяет права файла —
    # исходные 0600 сохраняются (раньше temp получал 0644 при umask 022).
    fs = common.LocalFs()
    path = tmp_path / "secret.bin"
    path.write_bytes(b"old")
    os.chmod(path, 0o600)
    fs.write_bytes(path, b"new")
    mode = stat.S_IMODE(os.stat(path).st_mode)
    assert mode == 0o600


def test_fs_remove_missing_ok(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "gone.bin"
    fs.remove(path)  # missing_ok=True — не роняет
    fs.write_text(path, "x")
    fs.remove(path)
    assert not fs.exists(path)
    with pytest.raises(FileNotFoundError):
        fs.remove(path, missing_ok=False)


def test_fs_mkdir_parents_and_exists(tmp_path: Path) -> None:
    fs = common.LocalFs()
    deep = tmp_path / "a" / "b" / "c"
    fs.mkdir(deep)
    assert fs.exists(deep)
    fs.mkdir(deep)  # повтор — не ошибка


def test_fs_rename_replaces_existing(tmp_path: Path) -> None:
    fs = common.LocalFs()
    src = tmp_path / "src.bin"
    dst = tmp_path / "dst.bin"
    fs.write_bytes(src, b"new")
    fs.write_bytes(dst, b"old")
    fs.rename(src, dst)  # замена существующей цели ОБЯЗАТЕЛЬНА (WinError 183)
    assert fs.read_bytes(dst) == b"new"
    assert not src.exists()


def test_fs_listdir_sorted(tmp_path: Path) -> None:
    fs = common.LocalFs()
    for name in ("c.txt", "a.txt", "b.txt"):
        fs.write_text(tmp_path / name, name)
    assert [p.name for p in fs.listdir(tmp_path)] == \
        ["a.txt", "b.txt", "c.txt"]


def test_fs_backup_shifts_and_limits(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "state.json"
    fs.write_text(path, "v1")
    fs.backup(path)
    assert fs.read_text(tmp_path / "state.json.bak1") == "v1"
    fs.write_text(path, "v2")
    fs.backup(path, limit=3)
    assert fs.read_text(tmp_path / "state.json.bak1") == "v2"
    assert fs.read_text(tmp_path / "state.json.bak2") == "v1"
    fs.write_text(path, "v3")
    fs.backup(path, limit=3)
    assert fs.read_text(tmp_path / "state.json.bak1") == "v3"
    assert fs.read_text(tmp_path / "state.json.bak2") == "v2"
    assert fs.read_text(tmp_path / "state.json.bak3") == "v1"
    fs.backup(path, limit=2)
    assert not (tmp_path / "state.json.bak3").exists() or \
        fs.read_text(tmp_path / "state.json.bak3") == "v1"


def test_fs_backup_missing_file_noop(tmp_path: Path) -> None:
    common.LocalFs().backup(tmp_path / "absent.json")
    assert list(tmp_path.iterdir()) == []


# ------------------------------------------------------------------ Paths

def test_app_paths_explicit_defaults(tmp_path: Path) -> None:
    paths = common.AppPaths(tmp_path / "data")
    assert paths.data_dir() == tmp_path / "data"
    assert paths.state_dir() == tmp_path / "data" / "state"
    assert paths.cache_dir() == tmp_path / "data" / "cache"
    custom = common.AppPaths("/d", state_dir="/s", cache_dir="/c")
    assert (custom.data_dir(), custom.state_dir(),
            custom.cache_dir()) == (Path("/d"), Path("/s"), Path("/c"))


def test_app_paths_from_xdg_env_vars(tmp_path: Path) -> None:
    env = {"XDG_CONFIG_HOME": str(tmp_path / "cfg"),
           "XDG_STATE_HOME": str(tmp_path / "state"),
           "XDG_CACHE_HOME": str(tmp_path / "cache")}
    paths = common.AppPaths.from_xdg("omavpn", environ=env)
    assert paths.data_dir() == tmp_path / "cfg" / "omavpn"
    assert paths.state_dir() == tmp_path / "state" / "omavpn"
    assert paths.cache_dir() == tmp_path / "cache" / "omavpn"


def test_app_paths_from_xdg_home_fallback(monkeypatch, tmp_path) -> None:
    monkeypatch.setenv("HOME", str(tmp_path))
    for var in ("XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"):
        monkeypatch.delenv(var, raising=False)
    paths = common.AppPaths.from_xdg("app")
    assert paths.data_dir() == tmp_path / ".config" / "app"
    assert paths.state_dir() == tmp_path / ".local" / "state" / "app"
    assert paths.cache_dir() == tmp_path / ".cache" / "app"


def test_app_paths_from_xdg_sandbox_root(tmp_path: Path) -> None:
    sandbox = tmp_path / "sandbox"
    env = {"BM_ROOT": str(sandbox),
           "XDG_CONFIG_HOME": "/ignored"}
    paths = common.AppPaths.from_xdg("app", root_env="BM_ROOT", environ=env)
    assert paths.data_dir() == sandbox / ".config" / "app"
    assert paths.state_dir() == sandbox / ".local" / "state" / "app"
    assert paths.cache_dir() == sandbox / ".cache" / "app"


def test_app_paths_from_appdata() -> None:
    env = {"APPDATA": r"C:\Users\x\AppData\Roaming"}
    paths = common.AppPaths.from_appdata("Обходы", environ=env)
    assert paths.data_dir() == Path(env["APPDATA"]) / "Обходы"
    assert paths.state_dir() == paths.data_dir() / "state"
    assert paths.cache_dir() == paths.data_dir() / "cache"


# ----------------------------------------------------------------- Locks

def test_locks_acquire_release(tmp_path: Path) -> None:
    locks = common.LockFileLocks(lock_dir=tmp_path)
    assert locks.acquire("component:xray") is True
    assert (tmp_path / "component_xray.lock").exists()
    locks.release("component:xray")
    # Аудит c2dbaa8, F04: блокировка держится на файловом дескрипторе
    # (системная), а не на самом файле — после release лок-файл остаётся
    # маркером, но блокировка снята (повторный acquire проходит). Удаление
    # файла нарушило бы взаимозахват (ожидущий и новый процесс захватили
    # бы разные иноды).
    assert locks.acquire("component:xray", timeout=0.0) is True
    locks.release("component:xray")


def test_locks_busy_and_timeout_zero(tmp_path: Path) -> None:
    locks = common.LockFileLocks(lock_dir=tmp_path)
    assert locks.acquire("k") is True
    assert locks.acquire("k", timeout=0.0) is False
    locks.release("k")
    assert locks.acquire("k", timeout=0.0) is True


def test_locks_stale_reclaimed(tmp_path: Path) -> None:
    locks = common.LockFileLocks(lock_dir=tmp_path)
    stale = tmp_path / "k.lock"
    stale.write_text("999999\n")
    old = time.time() - (common.LOCK_STALE_SECONDS + 60)
    os.utime(stale, (old, old))
    assert locks.acquire("k", timeout=0.0) is True  # брошен мёртвым процессом
    locks.release("k")


def test_f04_live_holder_not_aged_out(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F04: системная блокировка не зависит от mtime —
    # долгий держатель не «стареет», второй владелец не отбирает лок,
    # а release освобождает только свой.
    locks = common.LockFileLocks(lock_dir=tmp_path)
    assert locks.acquire("k") is True
    lock_file = tmp_path / "k.lock"
    old = time.time() - (common.LOCK_STALE_SECONDS + 60)
    os.utime(lock_file, (old, old))  # сдвиг mtime в прошлое
    other = common.LockFileLocks(lock_dir=tmp_path)
    # Лок держит первый владелец — второй не захватит (независимо от
    # «старого» mtime: раньше лок отбирался у живого владельца).
    assert other.acquire("k", timeout=0.0) is False
    # Первый владелец освобождает СВОЮ блокировку.
    locks.release("k")
    assert other.acquire("k", timeout=0.0) is True
    other.release("k")


def test_f04_release_only_own_lock(tmp_path: Path) -> None:
    # Аудит c2dbaa8, F04: повторный release чужого/освобождённого лока —
    # no-op, чужую блокировку освободить нельзя.
    locks = common.LockFileLocks(lock_dir=tmp_path)
    assert locks.acquire("k") is True
    locks.release("k")
    locks.release("k")  # повтор — no-op (дескриптор уже снят)
    other = common.LockFileLocks(lock_dir=tmp_path)
    assert other.acquire("k", timeout=0.0) is True
    other.release("k")


def test_locks_key_sanitized(tmp_path: Path) -> None:
    locks = common.LockFileLocks(lock_dir=tmp_path)
    assert locks.acquire(" weird/key name! ") is True
    names = [p.name for p in tmp_path.iterdir()]
    # каждая подряд идущая «запрещённая» последовательность → один «_»
    assert names == ["_weird_key_name_.lock"]


# ------------------------------------------------------------------- Http

class _FakeResponse:
    def __init__(self, data: bytes, status: int = 200) -> None:
        self._data = data
        self.status = status

    def __enter__(self) -> _FakeResponse:
        return self

    def __exit__(self, *args) -> bool:
        return False

    def read(self, size: int) -> bytes:
        return self._data[:size]


def test_http_200_and_user_agent() -> None:
    http = common.UrllibHttp(user_agent="bypass-tray")
    with mock.patch.object(common.urllib.request, "urlopen",
                           return_value=_FakeResponse(b"body")) as opened:
        code, body = http.get("https://example.invalid/sub", max_bytes=100)
    assert (code, body) == (200, b"body")
    request = opened.call_args[0][0]
    assert request.full_url == "https://example.invalid/sub"
    assert request.get_header("User-agent") == "bypass-tray"


def test_http_error_code_empty_body() -> None:
    http = common.UrllibHttp()
    error = urllib.error.HTTPError("https://x.invalid/a", 404, "Not Found",
                                   None, None)
    with mock.patch.object(common.urllib.request, "urlopen",
                           side_effect=error):
        assert http.get("https://x.invalid/a") == (404, b"")


def test_http_status_not_replaced_with_200() -> None:
    # issue #3 ревью, H02: 204/206 — фактический статус, не подмена на 200.
    http = common.UrllibHttp()
    with mock.patch.object(common.urllib.request, "urlopen",
                           return_value=_FakeResponse(b"", status=204)):
        assert http.get("https://example.invalid/204")[0] == 204
    with mock.patch.object(common.urllib.request, "urlopen",
                           return_value=_FakeResponse(b"partial", status=206)):
        assert http.get("https://example.invalid/206") == (206, b"partial")


def test_http_error_body_preserved() -> None:
    # issue #3 ревью, H02: тело ошибки 404 сохраняется — проверка contains
    # для ожидаемого кода ошибки становится возможной.
    import io
    http = common.UrllibHttp()
    error = urllib.error.HTTPError(
        "https://x.invalid/a", 404, "Not Found", None,
        io.BytesIO(b"not found body"))
    with mock.patch.object(common.urllib.request, "urlopen",
                           side_effect=error):
        code, body = http.get("https://x.invalid/a")
    assert code == 404
    assert b"not found" in body


def test_http_oversize_raises() -> None:
    http = common.UrllibHttp()
    with mock.patch.object(common.urllib.request, "urlopen",
                           return_value=_FakeResponse(b"x" * 64)):
        with pytest.raises(OSError, match="больше"):
            http.get("https://x.invalid/big", max_bytes=63)


def test_http_network_error_propagates() -> None:
    http = common.UrllibHttp()
    with mock.patch.object(common.urllib.request, "urlopen",
                           side_effect=urllib.error.URLError("down")):
        with pytest.raises(OSError):
            http.get("https://x.invalid/a")


# -------------------------------------------------------------------- Net

def test_net_tcp_probe_open_and_closed() -> None:
    listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    listener.bind(("127.0.0.1", 0))
    listener.listen(1)
    port = listener.getsockname()[1]
    net = common.SocketNet()
    assert net.tcp_probe("127.0.0.1", port, timeout=2.0) >= 0
    listener.close()
    # закрытый порт: ConnectionRefused → -1
    dead = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    dead.bind(("127.0.0.1", 0))
    dead_port = dead.getsockname()[1]
    dead.close()
    assert net.tcp_probe("127.0.0.1", dead_port, timeout=2.0) == -1


def _completed(stdout: str, code: int = 0):
    return mock.Mock(returncode=code, stdout=stdout, stderr="")


def test_net_posix_gateway_via_ip() -> None:
    # приватный метод напрямую: default_gateway диспетчеризуется по os.name
    # (на CI windows пошёл бы в _win_gateway — тест был бы ОС-зависим)
    net = common.SocketNet()
    output = ("default via 192.168.1.1 dev eth0 proto dhcp "
              "src 192.168.1.42 metric 100\n")
    with mock.patch.object(common.subprocess, "run",
                           return_value=_completed(output)) as run:
        assert net._posix_gateway() == "192.168.1.1"
    assert run.call_args[0][0] == ["ip", "-4", "route", "show", "default"]


def test_net_posix_gateway_fallback_route_n() -> None:
    net = common.SocketNet()
    table = ("Kernel IP routing table\n"
             "Destination     Gateway         Genmask         Flags\n"
             "0.0.0.0         10.0.0.1        0.0.0.0         UG\n")

    def fake_run(cmd, **kwargs):
        if cmd[0] == "ip":
            return _completed("", code=1)  # ip отсутствует/отказал
        return _completed(table)

    with mock.patch.object(common.subprocess, "run", side_effect=fake_run):
        assert net._posix_gateway() == "10.0.0.1"


def test_net_gateway_both_fail_none() -> None:
    net = common.SocketNet()
    with mock.patch.object(common.subprocess, "run",
                           side_effect=FileNotFoundError()):
        assert net._posix_gateway() is None


def test_net_default_gateway_dispatch() -> None:
    # диспетчер os.name: «nt» → route print, иначе ip/route
    net = common.SocketNet()
    win_output = ("IPv4 Route Table\n"
                  "0.0.0.0 0.0.0.0 10.1.1.1 10.1.1.2 25\n")
    posix_output = "default via 172.16.0.1 dev wlan0\n"
    with mock.patch.object(common.os, "name", "nt"), \
            mock.patch.object(common.subprocess, "run",
                              return_value=_completed(win_output)):
        assert net.default_gateway() == "10.1.1.1"
    with mock.patch.object(common.os, "name", "posix"), \
            mock.patch.object(common.subprocess, "run",
                              return_value=_completed(posix_output)):
        assert net.default_gateway() == "172.16.0.1"


def test_net_win_gateway_parsing() -> None:
    net = common.SocketNet()
    # разбор — по split(), ширина колонок не важна; формат — как у route print
    output = ("IPv4 Route Table\n"
              "Active Routes:\n"
              "Network Destination Netmask Gateway Interface Metric\n"
              "0.0.0.0 0.0.0.0 192.168.1.1 192.168.1.42 25\n"
              "127.0.0.0 255.0.0.0 On-link 127.0.0.1 331\n")
    with mock.patch.object(common.subprocess, "run",
                           return_value=_completed(output)):
        assert net._win_gateway() == "192.168.1.1"


# ---------------------------------------------------------------- Process

def test_process_run_codes_and_output() -> None:
    proc = common.SubprocessProcess()
    assert proc.run([sys.executable, "-c", "print('hi')"])[0] == 0
    code, out, err = proc.run([sys.executable, "-c", "print('hi')"])
    assert (code, out, err) == (0, "hi\n", "")
    assert proc.run([sys.executable, "-c", "import sys; sys.exit(3)"])[0] == 3


def test_process_run_timeout_raises() -> None:
    proc = common.SubprocessProcess()
    with pytest.raises(subprocess.TimeoutExpired):
        proc.run([sys.executable, "-c", "import time; time.sleep(3)"],
                 timeout=0.2)


def test_process_start_returns_pid() -> None:
    proc = common.SubprocessProcess()
    pid = proc.start([sys.executable, "-c", "import time; time.sleep(5)"])
    assert pid > 0
    _terminate_pid(proc, pid)


def _terminate_pid(proc: common.SubprocessProcess, pid: int) -> None:
    try:
        os.kill(pid, 15)
    except OSError:
        pass
    deadline = time.time() + 3
    while time.time() < deadline:
        try:
            os.kill(pid, 0)
        except OSError:
            return
        state = _proc_state(pid)
        if state in ("Z", None):
            return
        time.sleep(0.05)


def _proc_state(pid: int) -> str | None:
    try:
        text = Path(f"/proc/{pid}/stat").read_text()
    except OSError:
        return None
    return text.split(") ")[-1].split()[0]


def _spawn_unique_long_running(
        tmp_path: Path, prefix: str,
) -> tuple[int, Path, subprocess.Popen] | None:
    """Долгоживущий процесс с уникальным путём exe: (pid, unique, child).

    ``/proc/<pid>/exe`` и comm берутся из пути execve (проверено
    эмпирически) — уникальность даёт КАТАЛОГ, а leaf остаётся каноническим:
    multicall-coreutils на части раннеров диспетчеризует утилиту по своему
    пути файла (копия с произвольным именем отклоняется: «coreutils:
    unknown program …» — ни argv[0], ни ``executable=`` не спасают).
    Основной кандидат — системный sleep; запасной — копия интерпретатора
    с проверкой выживания реальным запуском (poll через 0.3 с). None —
    ни один вариант не исполним в этом окружении.
    """
    unique_dir = tmp_path / f"{prefix}-{os.getpid()}"
    unique_dir.mkdir()
    for source, argv in ((SLEEP_BIN, ["30"]),
                         (sys.executable,
                          ["-c", "import time; time.sleep(30)"])):
        if not source:
            continue
        unique = unique_dir / Path(source).name
        shutil.copy(source, unique)
        child = subprocess.Popen([str(unique), *argv])
        time.sleep(0.3)
        if child.poll() is None:
            return child.pid, unique, child
        child.kill()
        child.wait(timeout=2)
        unique.unlink(missing_ok=True)
    return None


@pytest.mark.skipif(not POSIX, reason="нужен POSIX (/proc)")
def test_process_kill_and_list_by_exact_path(tmp_path: Path) -> None:
    # comm обрезается ядром до 15 символов — «sleep» влезает заведомо
    spawned = _spawn_unique_long_running(tmp_path, "bm-ts")
    if spawned is None:
        pytest.skip("нет исполнимого бинарника для уникального пути exe")
    pid, unique, _child = spawned
    proc = common.SubprocessProcess()
    other = proc.start([sys.executable, "-c", "import time; time.sleep(30)"])
    try:
        pids = proc.list_by_name(unique.name)
        assert pid in pids
        # точность: чужой процесс (другое имя) в список не попадает
        assert other not in pids
    finally:
        _terminate_pid(proc, other)
    assert proc.kill_exact_path(unique) is True
    deadline = time.time() + 3
    while time.time() < deadline:
        state = _proc_state(pid)
        if state in ("Z", None):
            break
        time.sleep(0.05)
    assert proc.kill_exact_path(unique) is False  # ужем нет — False
    unique.unlink(missing_ok=True)


@pytest.mark.skipif(not POSIX, reason="нужен POSIX (/proc)")
def test_process_kill_deleted_exe(tmp_path: Path) -> None:
    # бинарник удалён после запуска: /proc/<pid>/exe даёт «путь (deleted)» —
    # ветка сверки с суффиксом обязана находить процесс
    spawned = _spawn_unique_long_running(tmp_path, "bm-del")
    if spawned is None:
        pytest.skip("нет исполнимого бинарника для уникального пути exe")
    pid, unique, _child = spawned
    proc = common.SubprocessProcess()
    try:
        unique.unlink()  # исполняемый файл удалён, процесс жив
        assert proc.kill_exact_path(unique) is True
        deadline = time.time() + 3
        while time.time() < deadline:
            state = _proc_state(pid)
            if state in ("Z", None):
                break
            time.sleep(0.05)
        assert _proc_state(pid) in ("Z", None)
    finally:
        _terminate_pid(proc, pid)


def test_app_paths_from_xdg_root_env_unset_falls_back(tmp_path: Path) -> None:
    # root_env УКАЗАН, но в окружении пуст — песочница не активна, XDG/Home
    env = {"HOME": str(tmp_path), "BM_ROOT": "  "}
    paths = common.AppPaths.from_xdg("app", root_env="BM_ROOT", environ=env)
    assert paths.data_dir() == tmp_path / ".config" / "app"


@pytest.mark.skipif(not POSIX, reason="POSIX-only")
def test_process_kill_exact_path_absent(tmp_path: Path) -> None:
    absent = tmp_path / "no-such-binary"
    absent.write_text("#!/bin/sh\nsleep 30\n")
    absent.chmod(0o755)
    proc = common.SubprocessProcess()
    pid = proc.start([str(absent), "30"])
    try:
        # убийство по пути скрипта НЕ задевает interpreter (урок 4.0.12:
        # только точный путь exe; у скрипта exe — интерпретатор)
        assert proc.kill_exact_path(absent) is False
    finally:
        _terminate_pid(proc, pid)


def test_process_win_kill_exact_path_command() -> None:
    proc = common.SubprocessProcess()
    with mock.patch.object(common.subprocess, "run",
                           return_value=_completed("1234\n")) as run:
        assert proc._win_kill_exact_path(Path(r"C:\tools\xray.exe")) is True
    argv = run.call_args[0][0]
    assert argv[:2] == ["powershell", "-NoProfile"]
    script = argv[3]
    assert "Get-CimInstance Win32_Process" in script
    assert "xray.exe" in script
    assert r"C:\tools\xray.exe" in script
    assert "Stop-Process" in script


def test_process_win_kill_no_match_false() -> None:
    proc = common.SubprocessProcess()
    with mock.patch.object(common.subprocess, "run",
                           return_value=_completed("")):
        assert proc._win_kill_exact_path(Path(r"C:\x.exe")) is False


def test_process_win_list_by_name_csv_parsing() -> None:
    proc = common.SubprocessProcess()
    output = ('"xray.exe","1234","Console","1","20 000 K"\n'
              '"xray.exe","5678","Console","1","10 000 K"\n'
              '\nINFO: No tasks are running which match the specified criteria.\n')
    with mock.patch.object(common.subprocess, "run",
                           return_value=_completed(output)) as run:
        assert proc._win_list_by_name("xray.exe") == [1234, 5678]
    argv = run.call_args[0][0]
    assert argv[:3] == ["tasklist", "/FI", "IMAGENAME eq xray.exe"]


# ----------------------------------------------------------------- Notify

def test_logging_notify_routes(caplog) -> None:
    with caplog.at_level("INFO"):
        notify = common.LoggingNotify("bm-test-notify")
        notify.info("обычное")
        notify.warn("предупреждение")
    messages = [(r.levelname, r.message) for r in caplog.records]
    assert ("INFO", "обычное") in messages
    assert ("WARNING", "предупреждение") in messages


# ------------------------------------------------------------- SecretsStore

def test_secrets_roundtrip_and_missing(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "secrets.json"
    store = common.FileSecretsStore(fs, path)
    assert store.get("reality_key") is None
    store.put("reality_key", "секрет-1")
    store.put("bot_token", "токен-2")
    assert store.get("reality_key") == "секрет-1"
    assert store.get("bot_token") == "токен-2"
    assert not store.get("absent")


def test_f03_two_store_writers_both_keys(tmp_path: Path) -> None:
    # Аудит d5d0ed4, F03: два потока с разными ключами — оба ключа сохраняются
    # (цикл чтения-записи под блокировкой, а не гонка с затиранием).
    from concurrent.futures import ThreadPoolExecutor
    from threading import Barrier, BrokenBarrierError

    store = common.FileSecretsStore(common.LocalFs(), tmp_path / "values")
    read = store._load
    barrier = Barrier(2, timeout=1)

    def synchronized():
        data = read()
        try:
            barrier.wait()
        except BrokenBarrierError:
            pass
        return data

    with mock.patch.object(store, "_load", synchronized), \
            ThreadPoolExecutor(2) as pool:
        list(pool.map(lambda k: store.put(k, "DEMO"), ("one", "two")))
    assert set(read()) == {"one", "two"}


def test_secrets_broken_file_raises(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "secrets.json"
    path.write_text("{битый json", encoding="utf-8")
    store = common.FileSecretsStore(fs, path)
    with pytest.raises(ValueError, match="повреждён"):
        store.get("key")
    path.write_text("[1, 2]", encoding="utf-8")
    with pytest.raises(ValueError, match="повреждён"):
        store.get("key")


@pytest.mark.skipif(not POSIX, reason="режим 0600 — POSIX")
def test_secrets_file_mode_0600(tmp_path: Path) -> None:
    fs = common.LocalFs()
    path = tmp_path / "secrets.json"
    common.FileSecretsStore(fs, path).put("k", "v")
    mode = stat.S_IMODE(path.stat().st_mode)
    assert mode == 0o600

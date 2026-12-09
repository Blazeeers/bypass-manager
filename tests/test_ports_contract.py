"""Контрактные тесты портов и протоколов с фейковыми реализациями.

Правка issue #1 (P1): адаптеры проверяются контрактом на фейковой
платформе — до появления platforms/windows и platforms/linux (фаза 5)
убеждаемся, что протоколы выразимы и подсовываемы, как в обоих текущих
проектах подсовываются mock'и.
"""

from __future__ import annotations

from pathlib import Path

from bypass_manager.core.services import ports
from bypass_manager.platforms import base


class FakeClock:
    def __init__(self) -> None:
        self.t = 0.0

    def now(self) -> float:
        return self.t

    def sleep(self, seconds: float) -> None:
        self.t += seconds


class FakeFs:
    def __init__(self) -> None:
        self.files: dict[Path, str] = {}
        self.dirs: set[Path] = set()

    def read_text(self, path: Path) -> str:
        return self.files[path]

    def read_bytes(self, path: Path) -> bytes:
        return self.files[path].encode("utf-8")

    def write_text(self, path: Path, text: str, *,
                   atomic: bool = True) -> None:
        self.files[path] = text

    def write_bytes(self, path: Path, data: bytes, *,
                    atomic: bool = True) -> None:
        self.files[path] = data.decode("utf-8")

    def exists(self, path: Path) -> bool:
        return path in self.files

    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        self.files.pop(path, None)

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        self.dirs.add(path)

    def rename(self, src: Path, dst: Path) -> None:
        self.files[dst] = self.files.pop(src)

    def listdir(self, path: Path) -> list[Path]:
        return [p for p in self.files if p.parent == path]

    def backup(self, path: Path, *, limit: int = 3) -> None:
        pass


class FakeLocks:
    def __init__(self, busy: set[str] | None = None) -> None:
        self.busy = set(busy or ())
        self.acquired: list[str] = []
        self.released: list[str] = []

    def acquire(self, key: str, timeout: float = 10.0) -> bool:
        if key in self.busy:
            return False
        self.acquired.append(key)
        return True

    def release(self, key: str) -> None:
        self.released.append(key)


class FakeHttp:
    def __init__(self) -> None:
        self.requests: list[str] = []

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        self.requests.append(url)
        return 200, b"ok"


class FakeNet:
    def tcp_probe(self, host: str, port: int, *,
                  timeout: float = 5.0) -> int:
        return 42

    def default_gateway(self) -> str | None:
        return "192.168.1.1"


class FakeProcess:
    def __init__(self) -> None:
        self.killed: list[Path] = []

    def run(self, argv: list[str], *,
            timeout: float | None = None) -> tuple[int, str, str]:
        return 0, "", ""

    def start(self, argv: list[str]) -> int:
        return 1234

    def kill_exact_path(self, path: Path) -> bool:
        self.killed.append(path)
        return True

    def list_by_name(self, name: str) -> list[int]:
        return []


class FakePaths:
    def data_dir(self) -> Path:
        return Path("/data")

    def state_dir(self) -> Path:
        return Path("/state")

    def cache_dir(self) -> Path:
        return Path("/cache")


class FakeSecretsStore:
    def __init__(self) -> None:
        self.store: dict[str, str] = {}

    def put(self, key: str, value: str) -> None:
        self.store[key] = value

    def get(self, key: str) -> str | None:
        return self.store.get(key)


class FakeNotify:
    def __init__(self) -> None:
        self.warnings: list[str] = []

    def info(self, text: str) -> None:
        pass

    def warn(self, text: str) -> None:
        self.warnings.append(text)


class TestPortsContract:
    def test_expected_ports_exist(self) -> None:
        expected = {"Clock", "Fs", "Http", "Net", "Process", "Paths",
                    "SecretsStore", "Notify", "Locks"}
        assert expected <= set(dir(ports))

    def test_fakes_satisfy_protocols(self) -> None:
        assert isinstance(FakeClock(), ports.Clock)
        assert isinstance(FakeFs(), ports.Fs)
        assert isinstance(FakeHttp(), ports.Http)
        assert isinstance(FakeNet(), ports.Net)
        assert isinstance(FakeProcess(), ports.Process)
        assert isinstance(FakePaths(), ports.Paths)
        assert isinstance(FakeSecretsStore(), ports.SecretsStore)
        assert isinstance(FakeNotify(), ports.Notify)
        assert isinstance(FakeLocks(), ports.Locks)

    def test_fakes_work_as_ports(self) -> None:
        clock = FakeClock()
        clock.sleep(5.0)
        assert clock.now() == 5.0
        fs = FakeFs()
        path = Path("/tmp/x.json")
        fs.write_text(path, "{}")
        assert fs.read_text(path) == "{}"
        http = FakeHttp()
        code, body = http.get("https://example.invalid/sub")
        assert (code, body) == (200, b"ok")
        assert http.requests == ["https://example.invalid/sub"]


class TestPlatformProtocols:
    def test_expected_protocols_exist(self) -> None:
        expected = {"Services", "DpiBypass", "Tun", "SystemProxy",
                    "Elevation", "Shell", "NetworkWatch", "Processes",
                    "Installer"}
        assert expected <= set(dir(base))

    def test_tray_replaced_by_shell(self) -> None:
        # D-006: на Linux нет трея — протокол Shell вместо Tray.
        assert not hasattr(base, "Tray")
        assert hasattr(base, "Shell")

    def test_fake_adapter_satisfies_protocols(self) -> None:
        class FakeServices:
            def start(self, name: str) -> bool:
                return True

            def stop(self, name: str) -> bool:
                return True

            def restart(self, name: str) -> bool:
                return True

            def state(self, name: str) -> str:
                return "stopped"

        class FakeShell:
            def show(self) -> None:
                pass

            def hide(self) -> None:
                pass

            def update_icon(self, icon_key: str) -> None:
                pass

            def update_menu(self, menu: list[dict]) -> None:
                pass

        assert isinstance(FakeServices(), base.Services)
        assert isinstance(FakeShell(), base.Shell)

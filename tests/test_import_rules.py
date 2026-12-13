"""Grep-правила импортов ядра (PLAN.md §1, §3; issue #1 P0.1).

Проверяются AST-разбором, а не regexp'ом: импорт «subprocess внутри строки»
— не импорт.

Правила:
- ``core/domain``: запрещены subprocess, socket, os, psutil, platform,
  winreg, ctypes, threading, сетевые urllib.request/urllib.error и
  http.client; запрещены импорты core.services и platforms. Исключение —
  ``urllib.parse``: чистый синтаксис URL, без I/O (нужен разбору ссылок);
- ``core/services``: запрещены прямой I/O (subprocess, socket,
  urllib.request/urllib.error, http.client, winreg, ctypes) и импорт
  platforms; исключение — psutil в traffic (фаза 4);
- ``platforms/base.py``: только сигнатуры — никакого I/O-кода;
- любой модуль ``core`` не импортирует ``platforms``.
"""

from __future__ import annotations

import ast
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SRC = ROOT / "src" / "bypass_manager"

#: Запрещённые модули для core/domain (чистые функции). Сетевой I/O —
#: точечно (urllib.request/urllib.error/http.client): urllib.parse — чистый
#: синтаксис URL и в запрете не числится.
DOMAIN_FORBIDDEN = {
    "subprocess", "socket", "os", "psutil", "platform", "winreg",
    "ctypes", "threading", "urllib.request", "urllib.error",
    "http.client", "asyncio", "multiprocessing",
}
#: Запрещённые модули для core/services (I/O только через порты).
SERVICES_FORBIDDEN = {
    "subprocess", "socket", "urllib.request", "urllib.error",
    "http.client", "winreg", "ctypes", "multiprocessing",
}
#: Запрещённые модули для platforms/base.py (только сигнатуры+докстринги).
BASE_FORBIDDEN = DOMAIN_FORBIDDEN | {"platform"}


def _python_files(directory: Path) -> list[Path]:
    return sorted(directory.rglob("*.py"))


def _imported_roots(tree: ast.AST) -> set[str]:
    """Корневые модули всех абсолютных импортов в дереве AST."""
    roots: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                roots.add(alias.name.split(".")[0])
                roots.add(alias.name)
        elif isinstance(node, ast.ImportFrom):
            if node.level:  # относительный импорт — внутри пакета
                continue
            if node.module:
                roots.add(node.module.split(".")[0])
                roots.add(node.module)
    return roots


def _parse(path: Path) -> ast.AST:
    return ast.parse(path.read_text(encoding="utf-8"), filename=str(path))


def _rel(path: Path) -> str:
    return str(path.relative_to(ROOT))


class TestDomainPurity:
    def test_no_forbidden_imports(self) -> None:
        problems = []
        for path in _python_files(SRC / "core" / "domain"):
            roots = _imported_roots(_parse(path))
            for root in roots & DOMAIN_FORBIDDEN:
                problems.append(f"{_rel(path)}: импорт {root}")
        assert problems == [], "\n".join(problems)

    def test_no_services_or_platforms_imports(self) -> None:
        problems = []
        for path in _python_files(SRC / "core" / "domain"):
            roots = _imported_roots(_parse(path))
            for root in roots:
                if root.startswith("bypass_manager.platforms") or \
                        root == "bypass_manager.core.services":
                    problems.append(f"{_rel(path)}: импорт {root}")
        assert problems == [], "\n".join(problems)


class TestServicesPurity:
    def test_no_direct_io_imports(self) -> None:
        problems = []
        for path in _python_files(SRC / "core" / "services"):
            roots = _imported_roots(_parse(path))
            for root in roots & SERVICES_FORBIDDEN:
                problems.append(f"{_rel(path)}: прямой I/O импорт {root}")
        assert problems == [], "\n".join(problems)


class TestCoreDoesNotTouchPlatforms:
    def test_core_never_imports_platforms(self) -> None:
        problems = []
        for path in _python_files(SRC / "core"):
            roots = _imported_roots(_parse(path))
            for root in sorted(roots):
                if root.startswith("bypass_manager.platforms"):
                    problems.append(f"{_rel(path)}: импорт {root}")
        assert problems == [], "\n".join(problems)


class TestBaseProtocolsOnly:
    def test_base_has_no_io_imports(self) -> None:
        path = SRC / "platforms" / "base.py"
        roots = _imported_roots(_parse(path))
        assert not (roots & BASE_FORBIDDEN), sorted(roots & BASE_FORBIDDEN)

    def test_base_has_no_function_bodies(self) -> None:
        # Протоколы первого этапа — только «...» в теле метода.
        tree = _parse(SRC / "platforms" / "base.py")
        for node in ast.walk(tree):
            if isinstance(node, ast.FunctionDef):
                body = [stmt for stmt in node.body
                        if not (isinstance(stmt, ast.Expr)
                                and isinstance(stmt.value, ast.Constant)
                                and stmt.value.value is Ellipsis)
                        and not (isinstance(stmt, ast.Expr)
                                 and isinstance(stmt.value, ast.Constant)
                                 and isinstance(stmt.value.value, str))]
                assert body == [], \
                    f"{node.name}: в протоколе не должно быть кода"


# ---------------------------------------------------------------------------
# Границы самостоятельных слоёв: демон, клиент, обновлятор (PLAN standalone API).
# ---------------------------------------------------------------------------

DAEMON = SRC / "daemon"
CLIENT_SRC = ROOT / "packages" / "ipc-client" / "src" / "bypass_manager_ipc"
UPDATER_SRC = ROOT / "packages" / "updater" / "src" / \
    "bypass_manager_updater"

#: Импорт GUI-приложений демону запрещён (демон не зависит от интерфейса).
DAEMON_FORBIDDEN_APPS = {"bypass_tray", "omavpn_core", "apps"}
#: Самостоятельным пакетам запрещён импорт ядра и приложений.
STANDALONE_FORBIDDEN = {"bypass_manager", "bypass_tray", "omavpn_core",
                        "apps"}


def _root_modules_of(directory: Path) -> list[tuple[Path, set[str]]]:
    """(файл, корневые модули импортов) для всех .py в каталоге."""
    result = []
    for path in _python_files(directory):
        result.append((path, _imported_roots(_parse(path))))
    return result


class TestDaemonBoundaries:
    def test_daemon_does_not_import_apps(self) -> None:
        problems = []
        for path, roots in _root_modules_of(DAEMON):
            for root in roots:
                base = root.split(".")[0]
                if base in DAEMON_FORBIDDEN_APPS or \
                        root.startswith("bypass_manager.apps"):
                    problems.append(f"{_rel(path)}: импорт {root}")
        assert problems == [], "\n".join(problems)

    def test_daemon_does_not_import_platforms(self) -> None:
        """Демон тестируем без платформенного кода: platforms не импортирует."""
        problems = []
        for path, roots in _root_modules_of(DAEMON):
            for root in roots:
                if root.startswith("bypass_manager.platforms"):
                    problems.append(f"{_rel(path)}: импорт {root}")
        assert problems == [], "\n".join(problems)


class TestStandalonePackagesIndependence:
    def test_client_does_not_import_core_or_apps(self) -> None:
        problems = []
        for path, roots in _root_modules_of(CLIENT_SRC):
            for root in roots:
                if root.split(".")[0] in STANDALONE_FORBIDDEN:
                    problems.append(f"{path.name}: импорт {root}")
        assert problems == [], "\n".join(problems)

    def test_updater_does_not_import_core_or_apps(self) -> None:
        problems = []
        for path, roots in _root_modules_of(UPDATER_SRC):
            for root in roots:
                if root.split(".")[0] in STANDALONE_FORBIDDEN:
                    problems.append(f"{path.name}: импорт {root}")
        assert problems == [], "\n".join(problems)

    def test_standalone_packages_exist(self) -> None:
        assert CLIENT_SRC.is_dir(), "пакет ipc-client не найден"
        assert UPDATER_SRC.is_dir(), "пакет updater не найден"

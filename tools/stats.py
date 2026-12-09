#!/usr/bin/env python3
"""Счётчик модулей/строк/тестов bypass-tray и bypass-omarchy (фаза 0.1).

Числовые метрики PLAN.md §2 — не константы плана: их источник правды этот
скрипт (правка issue #1: «числа лучше генерировать скриптом, иначе план
устаревает в день публикации»).

Запуск:
    python tools/stats.py [--tray ПУТЬ] [--omarchy ПУТЬ]

По умолчанию ищутся соседние каталоги репозитория (../bypass-tray,
../bypass-omarchy); отсутствующий проект помечается и пропускается.

Что считается:
- tray:   модули — src/bypass_tray/*.py; тесты — tests/test_*.py,
          тест-функции — «def test_» (unittest-стиль проекта);
- omarchy: модули — lib/omavpn_core/*.py и bin/omavpn* (монолитный CLI
          отдельно — он не входит в lib); тесты — tests/test_*.py.
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def _utf8_stdout() -> None:
    """Консоль Windows может быть не-UTF-8 (cp1252): русский вывод не должен
    ронять инструмент (UnicodeEncodeError на кириллице)."""
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass


def _count_tests(directory: Path) -> tuple[int, int]:
    """(файлов тестов, тест-функций) в каталоге tests/."""
    files = sorted(directory.glob("test_*.py"))
    functions = 0
    for path in files:
        functions += sum(
            1 for line in path.read_text(encoding="utf-8",
                                         errors="replace").splitlines()
            if line.lstrip().startswith("def test_"))
    return len(files), functions


def _count_py(directory: Path, pattern: str = "*.py") -> tuple[int, int]:
    """(файлов, строк) по шаблону в каталоге (рекурсивно)."""
    files = sorted(directory.rglob(pattern)) if directory.is_dir() else []
    lines = 0
    for path in files:
        lines += sum(1 for _ in open(path, encoding="utf-8",
                                     errors="replace"))
    return len(files), lines


def report_tray(path: Path) -> None:
    src = path / "src" / "bypass_tray"
    tests = path / "tests"
    modules, lines = _count_py(src)
    test_files, test_functions = _count_tests(tests)
    print(f"bypass-tray ({path})")
    print(f"  ядро src/bypass_tray: {modules} модулей, {lines} строк")
    print(f"  тесты: {test_files} файлов, {test_functions} тест-функций")


def report_omarchy(path: Path) -> None:
    lib = path / "lib" / "omavpn_core"
    bin_dir = path / "bin"
    tests = path / "tests"
    modules, lines = _count_py(lib)
    test_files, test_functions = _count_tests(tests)
    print(f"bypass-omarchy ({path})")
    print(f"  lib/omavpn_core: {modules} файлов, {lines} строк")
    for name in ("omavpn", "omavpnctl", "omavpn-agent", "omavpn-guard",
                 "omavpn-updater", "omavpn-zapret2-install",
                 "omavpn-net-rebuild"):
        script = bin_dir / name
        if script.is_file():
            count = sum(1 for _ in open(script, encoding="utf-8",
                                        errors="replace"))
            print(f"  bin/{name}: {count} строк")
    print(f"  тесты: {test_files} файлов, {test_functions} тест-функций")


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--tray", type=Path,
                        default=ROOT.parent / "bypass-tray")
    parser.add_argument("--omarchy", type=Path,
                        default=ROOT.parent / "bypass-omarchy")
    args = parser.parse_args(argv[1:])

    found = False
    if args.tray.is_dir():
        report_tray(args.tray)
        found = True
    else:
        print(f"[!] bypass-tray не найден: {args.tray}")
    if args.omarchy.is_dir():
        report_omarchy(args.omarchy)
        found = True
    else:
        print(f"[!] bypass-omarchy не найден: {args.omarchy}")
    if not found:
        print("ни один проект не найден — укажи --tray/--omarchy")
        return 1
    return 0


if __name__ == "__main__":
    _utf8_stdout()
    sys.exit(main(sys.argv))

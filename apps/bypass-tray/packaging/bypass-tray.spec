# -*- mode: python ; coding: utf-8 -*-
"""ONEDIR-сборка «Обходы»: быстрый старт, bin/data рядом с exe."""

import sys
from pathlib import Path

from PyInstaller.utils.hooks import collect_data_files, collect_submodules

ROOT = Path(SPECPATH).resolve().parent
SRC = ROOT / "src"
LAUNCHER = ROOT / "packaging" / "launcher.py"
BIN = ROOT / "bin"
DATA = ROOT / "data"
WEB = SRC / "bypass_tray" / "web"
ICON = ROOT / "packaging" / "bypass-tray.ico"
VERSION_FILE = ROOT / "packaging" / "version_info.txt"
# Manifest bypass-manager (единый источник пинов компонентов): в исходном
# дереве manager.find_manifest_path ищет его вверх от __file__, но в собранном
# приложении (__file__ внутри _MEIPASS) поиска «вверх» нет — манифест должен
# лежать в bundle. Аудит d5d0ed4, Q03: в монорепо манифест живёт внутри пакета
# ядра (src/bypass_manager/manifest/); в bundle кладём по-прежнему в
# «manifest/» — frozen-рантайм (manager.find_manifest_path) его там и ищет.
# Корень монорепо — ROOT.parent.parent (ROOT = apps/bypass-tray).
MANIFEST = (ROOT.parent.parent / "src" / "bypass_manager"
            / "manifest" / "components.json")
# issue #2.2: общее ядро bypass-manager (корень монорепо, src-layout) —
# приложение делегирует ему генерацию конфига/разбор ссылок (3E); в собранном
# архиве ядро должно быть импортируемо, поэтому src монорепо на pathex, а
# подмодули (ленивые импорты PyInstaller сам не видит) — в hiddenimports.
MONOREPO_SRC = ROOT.parent.parent / "src"

# web/ кладём в корень сборки: web_window.web_root() ищет <_MEIPASS>/web и
# <exe>/web. pywebview тянет pythonnet/clr в рантайме — их подмодули и данные
# PyInstaller сам не видит, поэтому собираем явно.
hiddenimports = (collect_submodules("pystray")
                 + collect_submodules("webview")
                 + collect_submodules("bypass_manager")
                 + ["PIL._tkinter_finder", "clr", "clr_loader", "pythonnet"])

a = Analysis(
    [str(LAUNCHER)],
    pathex=[str(SRC), str(MONOREPO_SRC)],
    binaries=[],
    datas=[(str(BIN), "bin"), (str(DATA), "data"),
           (str(WEB), "web"),
           (str(ROOT / "LICENSE"), "."),
           (str(ROOT / "THIRD_PARTY.md"), "."),
           # issue #2.3: манифест в bundle — иначе find_manifest_path в
           # frozen-сборке не находит его вне дерева исходников
           (str(MANIFEST), "manifest")]
          + collect_data_files("webview"),
    hiddenimports=hiddenimports,
    hookspath=[],
    runtime_hooks=[],
    excludes=["tkinter.test"],
    noarchive=False,
)
pyz = PYZ(a.pure)

exe = EXE(
    pyz,
    a.scripts,
    [],
    exclude_binaries=True,
    name="Обходы",
    debug=False,
    bootloader_ignore_signals=False,
    strip=False,
    upx=False,
    console=False,
    icon=str(ICON),
    version=str(VERSION_FILE),
    contents_directory=".",
)
coll = COLLECT(
    exe,
    a.binaries,
    a.datas,
    strip=False,
    upx=False,
    name="Обходы",
)

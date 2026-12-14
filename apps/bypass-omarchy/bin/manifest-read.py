#!/usr/bin/env python3
"""Читает пины xray/sing-box/tg-ws-proxy из манифеста bypass-manager.

Единый источник правды для install.sh и tgwsproxy/install.sh (PLAN.md §5,
фаза 1 шаг C, D-019). Вывод — shell-совместимые присваивания для eval:

    MAN_XRAY_VER / MAN_XRAY_SHA256 / MAN_XRAY_ASSET
    MAN_SB_VER   / MAN_SB_SHA256   / MAN_SB_ASSET
    MAN_TGWS_VER / MAN_TGWS_SHA256 / MAN_TGWS_ASSET

Порядок поиска манифеста: ``--manifest`` → ``$BYPASS_MANAGER_MANIFEST`` →
поиск вверх от этого файла (в монорепо находит ``<корень>/src/bypass_manager/
manifest/components.json`` — аудит d5d0ed4, Q03: манифест часть пакета ядра).
Архитектура: ``--arch`` → ``uname -m``.

Коды возврата:
  0 — пины получены (для tgws ассет может быть пуст: архитектура без
      официальной сборки — установщик соберёт из исходников);
  1 — нет манифеста / битая схема / нет ассета (установщик не может
      работать без источника правды);
  2 — неизвестная архитектура (MAN_* останутся пустыми — установщик
      откатится на ручное переопределение через env);
  3 — версия не закреплена или sha256=TODO — отказ по §5.2.1.
"""

from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
from pathlib import Path

#: Значения ``uname -m`` → ключ архитектуры манифеста.
_ARCH_MAP = {
    "x86_64": "amd64", "amd64": "amd64",
    "aarch64": "arm64", "arm64": "arm64",
    "armv7l": "armv7", "armv7": "armv7",
    "armv6l": "armv6", "armv6": "armv6",
}

#: Компоненты манифеста → префикс shell-переменных.
_COMPONENTS = (
    ("xray", "MAN_XRAY"),
    ("sing-box", "MAN_SB"),
    ("tgws", "MAN_TGWS"),
)


def _find_manifest(explicit: str | None) -> Path:
    """--manifest → переменная окружения → поиск вверх от файла хелпера."""
    if explicit and explicit.strip():
        return Path(explicit.strip())
    env = os.environ.get("BYPASS_MANAGER_MANIFEST", "").strip()
    if env:
        return Path(env)
    # Аудит d5d0ed4, Q03: манифест — часть пакета ядра (src-layout).
    for parent in Path(__file__).resolve().parents:
        candidate = (parent / "src" / "bypass_manager"
                     / "manifest" / "components.json")
        if candidate.is_file():
            return candidate
    # Аудит d5d0ed4, N06: в раздельной установке поиск по дереву пуст —
    # резерв: резолвер пакета ядра (манифест входит в поставку wheel ядра).
    try:
        from bypass_manager.core.services.manifest import (
            default_manifest_path,
        )
        candidate = default_manifest_path()
        if candidate is not None and Path(str(candidate)).is_file():
            return Path(str(candidate))
    except ImportError:
        pass
    raise FileNotFoundError(
        "src/bypass_manager/manifest/components.json не найден выше по дереву")


def _machine_arch() -> str:
    """Архитектура с ``uname -m``; пустая строка — если uname недоступен."""
    try:
        result = subprocess.run(["uname", "-m"], capture_output=True,
                                text=True, timeout=5)
    except (OSError, subprocess.SubprocessError):
        return ""
    return _ARCH_MAP.get(result.stdout.strip().lower(), "")


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(
        description="пины установщиков из манифеста bypass-manager")
    parser.add_argument("--manifest", default=None,
                        help="путь к components.json (по умолчанию — поиск)")
    parser.add_argument("--arch", default=None,
                        help="amd64|arm64|armv7|armv6 (по умолчанию uname -m)")
    args = parser.parse_args(argv[1:])

    try:
        path = _find_manifest(args.manifest)
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        print(f"манифест не найден или не читается: {exc}", file=sys.stderr)
        return 1
    components = data.get("components") if isinstance(data, dict) else None
    if not isinstance(components, dict):
        print("манифест: нет раздела components", file=sys.stderr)
        return 1

    # Явно заданная --arch НЕ откатывается на uname: неизвестная архитектура
    # — честный отказ (rc=2), а не тихая подмена чужой.
    if args.arch and args.arch.strip():
        arch = _ARCH_MAP.get(args.arch.strip().lower(), "")
        if not arch:
            print(f"неизвестная архитектура: {args.arch}", file=sys.stderr)
            return 2
    else:
        arch = _machine_arch()
        if not arch:
            print("неизвестная архитектура: uname -m", file=sys.stderr)
            return 2

    lines: list[str] = []
    for name, prefix in _COMPONENTS:
        component = components.get(name)
        if not isinstance(component, dict):
            print(f"манифест: компонент «{name}» не найден", file=sys.stderr)
            return 1
        pinned = str(component.get("pinned") or "").strip()
        assets = component.get("assets")
        asset = (assets.get(f"linux/{arch}")
                 if isinstance(assets, dict) else None)
        if name == "tgws" and asset is None:
            # Архитектура без официальной сборки — установка из исходников
            # (существующее поведение tgwsproxy/install.sh); версия при этом
            # всё равно закреплена в манифесте.
            lines.append(f"{prefix}_VER='{pinned}'")
            lines.append(f"{prefix}_SHA256=''")
            lines.append(f"{prefix}_ASSET=''")
            continue
        if asset is None or not isinstance(asset, dict):
            print(f"манифест «{name}»: нет ассета для linux/{arch}",
                  file=sys.stderr)
            return 1
        sha = str(asset.get("sha256") or "").strip()
        file_name = str(asset.get("file") or "").strip()
        if not pinned or pinned == "TODO" or not sha or sha == "TODO":
            print(f"манифест «{name}»: версия не закреплена или sha256=TODO "
                  f"(§5.2.1 — установка отклонена)", file=sys.stderr)
            return 3
        lines.append(f"{prefix}_VER='{pinned}'")
        lines.append(f"{prefix}_SHA256='{sha}'")
        lines.append(f"{prefix}_ASSET='{file_name}'")
    print("\n".join(lines))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
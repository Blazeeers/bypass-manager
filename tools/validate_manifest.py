#!/usr/bin/env python3
"""Валидатор манифеста компонентов (manifest/components.json).

Правила (PLAN.md §5):
- структура: schema_version, components — непустой словарь;
- форма компонента: ``assets`` (платформа/архитектура → файл+хеш),
  платформенная (``windows``/``linux``) или одиночный файл (``file``);
- ``pinned`` — непустая строка, но не ``latest``/``latest-checked`` (§5.2.2);
- ``sha256`` — 64 строчных hex-символа или literal ``TODO``;
- ``TODO`` — не ошибка структуры, а строка чек-листа §5.2.1: до включения
  отказа установщиков все TODO должны стать реальными хешами.

Запуск:
    python tools/validate_manifest.py [путь_к_манифесту]

Коды возврата: 0 — валиден (возможны TODO), 1 — ошибки или файл не читается.
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path


def _utf8_stdout() -> None:
    """Консоль Windows может быть не-UTF-8 (cp1252): русский вывод в логах
    CI не должен ронять инструмент (UnicodeEncodeError на «§» и кириллице)."""
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass

DEFAULT_MANIFEST = (Path(__file__).resolve().parent.parent
                    / "manifest" / "components.json")

_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_PLATFORM_ASSET_RE = re.compile(r"^[a-z0-9]+/[a-z0-9-]+$")
#: Значения pinned, которые запрещены правилом «только закреплённый тег».
_FORBIDDEN_PINNED = {"latest", "latest-checked", ""}


def load_manifest(path: Path) -> dict:
    """Прочитать и разобрать JSON; битый файл — исключение."""
    with open(path, encoding="utf-8") as handle:
        data = json.load(handle)
    if not isinstance(data, dict):
        raise ValueError("манифест должен быть JSON-объектом")
    return data


def _validate_asset(where: str, asset, errors: list[str],
                    todos: list[str]) -> None:
    if not isinstance(asset, dict):
        errors.append(f"{where}: ассет должен быть объектом")
        return
    name = str(asset.get("file") or "").strip()
    if not name:
        errors.append(f"{where}: нет поля file")
    sha = asset.get("sha256")
    if not isinstance(sha, str) or not sha.strip():
        errors.append(f"{where}: нет sha256")
    elif sha == "TODO":
        todos.append(f"{where}: sha256 TODO")
    elif not _SHA256_RE.fullmatch(sha):
        errors.append(f"{where}: sha256 не формат sha256 "
                      f"(64 строчных hex): {sha!r}")


def _validate_assets_component(name: str, component: dict,
                               errors: list[str], todos: list[str]) -> None:
    where = f"components.{name}"
    if not component.get("repo") and not component.get("url_base"):
        errors.append(f"{where}: нет repo и url_base")
    assets = component.get("assets")
    if not isinstance(assets, dict) or not assets:
        errors.append(f"{where}: assets должен быть непустым объектом")
        return
    for platform_arch, asset in assets.items():
        if not isinstance(platform_arch, str) or \
                not _PLATFORM_ASSET_RE.fullmatch(platform_arch):
            errors.append(f"{where}.assets: ключ «{platform_arch}» — "
                          f"ожидался вид os/arch (например linux/amd64)")
            continue
        _validate_asset(f"{where}.assets.{platform_arch}", asset,
                        errors, todos)


def _validate_platform_component(name: str, component: dict,
                                 errors: list[str],
                                 todos: list[str]) -> None:
    where = f"components.{name}"
    for platform in ("windows", "linux"):
        if platform not in component:
            continue
        sub = component[platform]
        if not isinstance(sub, dict):
            errors.append(f"{where}.{platform}: должен быть объектом")
            continue
        if not str(sub.get("repo") or "").strip():
            errors.append(f"{where}.{platform}: нет repo")
        pinned = str(sub.get("pinned") or "")
        if pinned in _FORBIDDEN_PINNED:
            if pinned == "":
                errors.append(f"{where}.{platform}: нет pinned")
            else:
                errors.append(f"{where}.{platform}: pinned «{pinned}» "
                              f"запрещён (§5.2.2)")
        elif pinned == "TODO":
            todos.append(f"{where}.{platform}: pinned TODO")


def _validate_file_component(name: str, component: dict,
                             errors: list[str], todos: list[str]) -> None:
    where = f"components.{name}"
    if not str(component.get("repo") or "").strip():
        errors.append(f"{where}: нет repo")
    if not str(component.get("file") or "").strip():
        errors.append(f"{where}: нет file")


def validate(manifest: dict) -> tuple[list[str], list[str]]:
    """Проверить манифест: (ошибки, строки чек-листа TODO)."""
    errors: list[str] = []
    todos: list[str] = []

    version = manifest.get("schema_version")
    if not isinstance(version, int) or version < 1:
        errors.append("schema_version: ожидается целое ≥ 1")

    components = manifest.get("components")
    if not isinstance(components, dict) or not components:
        errors.append("components: ожидается непустой объект")
        return errors, todos

    for name, component in components.items():
        if not isinstance(component, dict):
            errors.append(f"components.{name}: должен быть объектом")
            continue
        if "assets" in component:
            _validate_assets_component(name, component, errors, todos)
        elif "windows" in component or "linux" in component:
            _validate_platform_component(name, component, errors, todos)
        elif "file" in component:
            _validate_file_component(name, component, errors, todos)
        else:
            errors.append(f"components.{name}: неизвестная форма — нужна "
                          f"assets, windows/linux или file")
            continue
        # Для форм assets/file pinned обязателен (у платформенной формы он
        # внутри windows/linux); отсутствие ключа — ошибка, а не молчаливый
        # пропуск (нашёл аудит 09.12.2026).
        if ("assets" in component or "file" in component) \
                and "pinned" not in component:
            errors.append(f"components.{name}: нет pinned")
        pinned = str(component.get("pinned") or "")
        if "pinned" in component:
            if pinned in _FORBIDDEN_PINNED:
                if pinned == "":
                    errors.append(f"components.{name}: нет pinned")
                else:
                    errors.append(f"components.{name}: pinned «{pinned}» "
                                  f"запрещён (§5.2.2)")
            elif pinned == "TODO":
                todos.append(f"components.{name}: pinned TODO")
    return errors, todos


def main(argv: list[str]) -> int:
    path = Path(argv[1]) if len(argv) > 1 else DEFAULT_MANIFEST
    try:
        manifest = load_manifest(path)
    except (OSError, ValueError) as exc:
        print(f"ОШИБКА: не удалось прочитать {path}: {exc}")
        return 1
    errors, todos = validate(manifest)
    for error in errors:
        print(f"ОШИБКА: {error}")
    for todo in todos:
        print(f"[!] чек-лист §5.2.1: {todo}")
    if errors:
        print(f"итог: {len(errors)} ошибок")
        return 1
    print(f"итог: манифест валиден; TODO-строк чек-листа: {len(todos)}")
    return 0


if __name__ == "__main__":
    _utf8_stdout()
    sys.exit(main(sys.argv))

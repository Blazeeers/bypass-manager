"""Чтение манифеста компонентов через порт ``Fs`` (PLAN.md §5.5).

Схема и правила — в ``core/domain/manifest.py`` (единый источник правды);
здесь только I/O: прочитать, разобрать JSON, провалидировать.
"""

from __future__ import annotations

import json
from importlib.resources import files
from pathlib import Path

from bypass_manager.core.domain.manifest import validate
from bypass_manager.core.services.ports import Fs

from .errors import ManifestError


def default_manifest_path() -> Path:
    """Манифест, поставка которого — часть пакета (аудит d5d0ed4, Q03).

    Манифест лежит внутри пакета (``package-data``), поэтому путь
    разрешается и в исходном дереве (editable-установка), и в обычной
    установке — дерево исходников не нужно. Для чтения — ``load_manifest``
    с подходящим портом ``Fs``.
    """
    return Path(str(files("bypass_manager") / "manifest" / "components.json"))


def load_manifest(fs: Fs, path: Path) -> dict:
    """Прочитать манифест; битый JSON или невалидная схема — ManifestError."""
    try:
        text = fs.read_text(path)
    except OSError as exc:
        raise ManifestError(
            f"не удалось прочитать манифест {path}: {exc}") from exc
    except UnicodeDecodeError as exc:
        # issue #3 ревью, M03: не-UTF-8 байты (напр. 0xFF) — это ошибка
        # декодирования в фазе чтения, а не битый JSON; вызывающий обещан
        # ManifestError, а не UnicodeDecodeError. Причину сохраняем.
        raise ManifestError(
            f"манифест {path} — не UTF-8: {exc}") from exc
    try:
        data = json.loads(text)
    except ValueError as exc:
        raise ManifestError(f"манифест {path} — битый JSON: {exc}") from exc
    if not isinstance(data, dict):
        raise ManifestError("манифест должен быть JSON-объектом")
    errors, _todos = validate(data)
    if errors:
        raise ManifestError("манифест невалиден: " + "; ".join(errors))
    return data

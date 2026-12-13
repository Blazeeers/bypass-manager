"""Политика обновлений: канал, совместимые версии, автообновление (план §5).

Политика определяет, какой кандидат считается совместимым и допустимым для
установки. Хранится в каталоге данных обновлятора (``policy.json``); методы
``updater.policy.get``/``updater.policy.set`` читают и меняют её.

Совместимость проверяется по версии ядра: кандидат допустим, если его версия
входит в диапазон политики и совпадает с каналом. Конкретные границы задаёт
пользователь/сборка; политика не запрещает явный ``updater.install``.
"""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

#: Имя файла политики в каталоге данных обновлятора.
POLICY_FILENAME = "policy.json"

#: Каналы обновлений по умолчанию.
CHANNEL_STABLE = "stable"
CHANNEL_BETA = "beta"
CHANNELS = (CHANNEL_STABLE, CHANNEL_BETA)


def _parse_version(version: str) -> tuple[int, ...]:
    """Разобрать версию ``X.Y.Z`` в кортеж чисел (нечисловые части — 0)."""
    parts: list[int] = []
    for chunk in version.split("."):
        digits = ""
        for ch in chunk:
            if ch.isdigit():
                digits += ch
            else:
                break
        parts.append(int(digits) if digits else 0)
    return tuple(parts)


class UpdatePolicy:
    """Политика обновлений профиля."""

    def __init__(self, *, channel: str = CHANNEL_STABLE,
                 auto_update: bool = False,
                 min_version: str | None = None,
                 max_version: str | None = None) -> None:
        if channel not in CHANNELS:
            raise ValueError(f"неизвестный канал обновлений: {channel}")
        self.channel = channel
        self.auto_update = auto_update
        self.min_version = min_version
        self.max_version = max_version

    def to_dict(self) -> dict[str, Any]:
        return {"channel": self.channel, "auto_update": self.auto_update,
                "min_version": self.min_version,
                "max_version": self.max_version}

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> UpdatePolicy:
        return cls(channel=str(data.get("channel", CHANNEL_STABLE)),
                   auto_update=bool(data.get("auto_update", False)),
                   min_version=data.get("min_version"),
                   max_version=data.get("max_version"))

    def is_compatible(self, version: str,
                      release_channel: str = CHANNEL_STABLE) -> bool:
        """Совместим ли кандидат с политикой (канал + диапазон версий)."""
        if release_channel != self.channel:
            return False
        ver = _parse_version(version)
        if self.min_version and ver < _parse_version(self.min_version):
            return False
        if self.max_version and ver > _parse_version(self.max_version):
            return False
        return True

    def validate_patch(self, patch: dict[str, Any]) -> None:
        """Проверить поля точечного изменения политики (``policy.set``)."""
        allowed = {"channel", "auto_update", "min_version", "max_version"}
        for key in patch:
            if key not in allowed:
                raise ValueError(f"неизвестное поле политики: {key}")
        if "channel" in patch and patch["channel"] not in CHANNELS:
            raise ValueError(f"неизвестный канал: {patch['channel']}")
        if "auto_update" in patch and not isinstance(patch["auto_update"],
                                                     bool):
            raise ValueError("auto_update — булево")


def load_policy(data_dir: Path | str) -> UpdatePolicy:
    """Прочитать политику из каталога; отсутствующая — политика по умолч."""
    path = Path(data_dir) / POLICY_FILENAME
    if not path.exists():
        return UpdatePolicy()
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return UpdatePolicy()
    if not isinstance(data, dict):
        return UpdatePolicy()
    return UpdatePolicy.from_dict(data)


def save_policy(data_dir: Path | str, policy: UpdatePolicy) -> None:
    path = Path(data_dir) / POLICY_FILENAME
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(policy.to_dict(), ensure_ascii=False, indent=2),
                   encoding="utf-8")
    tmp.replace(path)

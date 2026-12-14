"""Источник выпусков обновлятора: проверка и стенджиция кандидатов (план §5).

Порт ``ReleaseSource`` абстрагирует получение кандидатов: первая реализация
``SimulatedReleaseSource`` выдаёт вымышленные выпуски из локального каталога
(для тестов и разработки без внешней сети). Реальный источник (сеть/подписка)
подключается на системном этапе.

``stage`` готовит файлы выпуска в каталоге стенджида и возвращает путь;
``checksum`` позволяет сверить целостность перед переключением.
"""

from __future__ import annotations

import hashlib
import json
import re
import shutil
from dataclasses import dataclass, field
from pathlib import Path
from typing import Protocol, runtime_checkable

from .policy import parse_version

#: Допустимый идентификатор выпуска (аудит c2dbaa8, U13): без «..» и
#: разделителей — ID не должен выводить путь за пределы разрешённого корня.
_RELEASE_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")

#: Допустимая грамматика версии (аудит 80dec1f, U02): ``X.Y.Z`` с необязательным
#: префиксом ``v``. Строка вида ``wrong`` — не корректная версия и не кандидат.
_VERSION_RE = re.compile(r"^v?\d+\.\d+\.\d+$")


def _safe_child(root: Path, name: str) -> Path:
    """Путь внутри ``root``, не выходящий через ``..``/абсолютный путь (U13).

    Имена файлов полезной нагрузки и каталоги выпусков строятся из
    метаданных; без проверки конечный путь мог бы указать вне стенджида
    (или в каталог, подлежащий очистке). Ссылки отвергаются вызывающим.
    """
    candidate = (root / name).resolve()
    root_resolved = root.resolve()
    if candidate != root_resolved and root_resolved not in candidate.parents:
        raise ValueError(f"небезопасный путь: {name}")
    return candidate


def _copy_tree_validated(src: Path, dest: Path) -> None:
    """Копировать дерево с проверкой каждого элемента (аудит d5d0ed4, U13).

    Внутренние каталоги выпуска раньше копировались обычным ``copytree`` —
    ссылки и небезопасные пути внутри дерева не проверялись. Те же требования
    (без ссылок, путь в пределах корня) применяются ко всему дереву до
    изменения установки.
    """
    dest.mkdir(parents=True, exist_ok=True)
    for entry in src.iterdir():
        if entry.is_symlink():
            raise ValueError(
                f"символическая ссылка в выпуске: {entry.name}")
        target = _safe_child(dest, entry.name)
        if entry.is_dir():
            _copy_tree_validated(entry, target)
        else:
            shutil.copy2(entry, target)


@dataclass
class Release:
    """Кандидат обновления."""

    release_id: str
    version: str
    channel: str = "stable"
    notes: str = ""
    payload: dict[str, str] = field(default_factory=dict)
    #: Заполняется после стенджиции.
    staged_path: Path | None = None
    checksum: str = ""


@runtime_checkable
class ReleaseSource(Protocol):
    """Получение и подготовка кандидатов обновления."""

    def available(self) -> list[Release]:
        """Доступные выпуски (от новых к старым)."""
        ...

    def find(self, release_id: str) -> Release | None:
        """Выпуск по id или ``None``."""
        ...

    def stage(self, release: Release, staging_dir: Path) -> Release:
        """Подготовить файлы выпуска в ``staging_dir``; вернуть с ``staged_path``."""
        ...


def compute_checksum(path: Path) -> str:
    """Контрольная сумма содержимого каталога/файла (sha256).

    Аудит c2dbaa8, U14: имя и содержимое каждого файла кодируются ОДНОЗНАЧНО
    (длина в байтах перед каждым полем). Раньше имя и содержимое шли слитно:
    файл ``a`` с текстом ``bc`` и файл ``ab`` с текстом ``c`` давали одинаковые
    байты на вход хеширования («abc») и совпадающие суммы при разных наборах.
    """
    digest = hashlib.sha256()
    if path.is_file():
        digest.update(path.read_bytes())
        return digest.hexdigest()
    for child in sorted(path.rglob("*")):
        if child.is_file():
            rel = str(child.relative_to(path)).encode("utf-8")
            data = child.read_bytes()
            digest.update(len(rel).to_bytes(4, "big"))
            digest.update(rel)
            digest.update(len(data).to_bytes(8, "big"))
            digest.update(data)
    return digest.hexdigest()


class SimulatedReleaseSource:
    """Вымышленные выпуски из локального каталога (тесты/разработка).

    Каталог ``releases_dir`` содержит ``<release_id>/meta.json`` с описанием
    и файлы полезной нагрузки. Внешняя сеть не нужна.
    """

    def __init__(self, releases_dir: Path | str) -> None:
        self._dir = Path(releases_dir)

    def available(self) -> list[Release]:
        if not self._dir.exists():
            return []
        releases: list[Release] = []
        for child in sorted(self._dir.iterdir()):
            meta_path = child / "meta.json"
            if not meta_path.exists():
                continue
            try:
                meta = json.loads(meta_path.read_text(encoding="utf-8"))
            except (OSError, ValueError):
                continue
            # Аудит d5d0ed4, N03: битый выпуск изолируется — один повреждённый
            # meta.json не должен ронять список остальных. Корень — объект,
            # payload — объект; иначе кандидат пропускается.
            if not isinstance(meta, dict):
                continue
            payload = meta.get("payload")
            if payload is None:
                payload = {}
            if not isinstance(payload, dict):
                continue
            # Аудит d5d0ed4, U02: выпуск ОБЯЗАН иметь версию — meta.json без
            # неё не кандидат (раньше подставлялось «0.0.0», и выпуск без
            # версии подтверждался как валидная установка).
            # Аудит 80dec1f, U02: версия проверяется по грамматике ``X.Y.Z``
            # (опциональный префикс ``v``) — строка ``wrong`` не кандидат.
            version = meta.get("version")
            if not isinstance(version, str) or \
                    not _VERSION_RE.match(version.strip()):
                continue
            releases.append(Release(
                release_id=str(meta.get("release_id", child.name)),
                version=version.strip(),
                channel=str(meta.get("channel", "stable")),
                notes=str(meta.get("notes", "")),
                payload={str(k): str(v) for k, v in payload.items()}))
        # Аудит c2dbaa8, U12: сортировка ЧИСЛОВАЯ по кортежу версий, а не
        # лексико-графическая по строке — иначе «2.0.0» стояла перед «10.0.0».
        releases.sort(key=lambda r: parse_version(r.version), reverse=True)
        return releases

    def find(self, release_id: str) -> Release | None:
        for release in self.available():
            if release.release_id == release_id:
                return release
        return None

    def stage(self, release: Release, staging_dir: Path) -> Release:
        # Аудит c2dbaa8, U13: ID выпуска и имена файлов полезной нагрузки
        # проверяются — они не должны выводить путь за пределы разрешённых
        # корней (стендидж, каталог выпусков, очищаемый каталог).
        if not _RELEASE_ID_RE.match(release.release_id):
            raise ValueError(f"недопустимый ID выпуска: {release.release_id}")
        target = _safe_child(staging_dir, release.release_id)
        if target.exists():
            shutil.rmtree(target)
        target.mkdir(parents=True, exist_ok=True)
        source_dir = _safe_child(self._dir, release.release_id)
        if source_dir.exists():
            for child in source_dir.iterdir():
                if child.name == "meta.json":
                    continue
                if child.is_symlink():
                    raise ValueError(
                        f"символическая ссылка в выпуске: {child.name}")
                dest = _safe_child(target, child.name)
                if child.is_dir():
                    _copy_tree_validated(child, dest)
                else:
                    shutil.copy2(child, dest)
        # Полезная нагрузка из meta.json (имя → содержимое) — для тестов.
        for name, content in release.payload.items():
            dest = _safe_child(target, name)
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_text(content, encoding="utf-8")
        release.staged_path = target
        release.checksum = compute_checksum(target)
        return release

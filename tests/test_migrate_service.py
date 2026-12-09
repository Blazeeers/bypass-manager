"""Механизм миграции на фейковом Fs (фаза 4, подшаг 4A, PLAN §11).

Чек-лист §11: чистая установка, старые файлы без ключа, битый файл,
повторный старт после миграции. Плюс идемпотентность записи, дедупликация
бэкапов битых файлов, формат записи и честная ошибка преобразования.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from bypass_manager.core.services.migrate import (
    JsonLoad,
    MigrationReport,
    backup_file,
    load_json,
    migrate_json_file,
)

STAMP = "20261209-120000"


class FakeFs:
    """Fs в памяти: dict Path→bytes + инъекция OSError на чтение."""

    def __init__(self) -> None:
        self.files: dict[Path, bytes] = {}
        self.deny_read: set[Path] = set()

    def exists(self, path: Path) -> bool:
        return path in self.files

    def read_text(self, path: Path) -> str:
        if path in self.deny_read:
            raise PermissionError("доступ запрещён")
        return self.files[path].decode("utf-8")

    def read_bytes(self, path: Path) -> bytes:
        if path in self.deny_read:
            raise PermissionError("доступ запрещён")
        return self.files[path]

    def write_text(self, path: Path, text: str, *, atomic: bool = True) -> None:
        self.files[path] = text.encode("utf-8")

    def write_bytes(self, path: Path, data: bytes, *,
                   atomic: bool = True) -> None:
        self.files[path] = bytes(data)

    def listdir(self, path: Path) -> list[Path]:
        return sorted(item for item in self.files if item.parent == path)

    # для isinstance-совместимости с портом (остальные методы не нужны)
    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        self.files.pop(path, None)

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        pass

    def rename(self, src: Path, dst: Path) -> None:
        self.files[dst] = self.files.pop(src)

    def backup(self, path: Path, *, limit: int = 3) -> None:
        pass


def fill(data: dict, notes: list[str]) -> dict:
    """Трансформация «старый файл → новый»: добирает ключи, сортирует."""
    merged = {"new_key": "default"}
    if isinstance(data, dict):
        merged.update(data)
    return merged


def seed(fs: FakeFs, path: Path, obj) -> None:
    fs.files[path] = json.dumps(obj, ensure_ascii=False).encode("utf-8")


# ---------------------------------------------------------------- §11

def test_clean_install(tmp_path: Path) -> None:
    # чистая установка: файла нет — умолчания записаны, без бэкапа
    fs = FakeFs()
    path = tmp_path / "settings.json"
    value, report = migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    assert value == {"new_key": "default"}
    assert report.written is True
    assert report.backups == []
    assert any("нет" in note for note in report.notes)
    assert json.loads(fs.files[path].decode("utf-8")) == {"new_key": "default"}


def test_old_file_without_key(tmp_path: Path) -> None:
    # старый файл без нового ключа: трансформация, бэкап, запись
    fs = FakeFs()
    path = tmp_path / "settings.json"
    seed(fs, path, {"old_key": 1})
    value, report = migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    assert value == {"old_key": 1, "new_key": "default"}
    assert report.written is True
    assert len(report.backups) == 1
    assert report.backups[0].name == f"settings.json.bak-{STAMP}"
    assert json.loads(fs.files[report.backups[0]].decode("utf-8")) == \
        {"old_key": 1}


def test_broken_file(tmp_path: Path) -> None:
    # битый файл: копия + заметка + умолчания; исключение не бросается
    fs = FakeFs()
    path = tmp_path / "settings.json"
    # байтовый литерал с кириллицей не пишем (урок шага B): encode
    broken = "{битый json".encode("utf-8")
    fs.files[path] = broken
    value, report = migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    assert value == {"new_key": "default"}
    assert report.written is True
    assert any("битый JSON" in note for note in report.notes)
    broken_backups = [item for item in report.backups
                      if item.name == f"settings.json.bak-{STAMP}"]
    assert len(broken_backups) == 1
    assert fs.files[broken_backups[0]] == broken


def test_broken_dedup_on_repeat_read(tmp_path: Path) -> None:
    # повторное чтение того же битого файла: копия не плодится
    fs = FakeFs()
    path = tmp_path / "settings.json"
    fs.files[path] = b"\xff\xfe" + "мусор".encode("utf-8")
    first = load_json(fs, path, default={}, stamp=STAMP)
    assert first.ok is False and first.backup is not None
    second = load_json(fs, path, default={}, stamp=STAMP)
    assert second.ok is False and second.backup is None
    assert "копия уже есть" in second.error


def test_restart_after_migration(tmp_path: Path) -> None:
    # повторный старт после миграции: written=False, бэкапов нет,rev не движется
    fs = FakeFs()
    path = tmp_path / "state.json"
    seed(fs, path, {"rev": 5, "old_key": 1})
    _value, report1 = migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    assert report1.written is True
    # второй прогон на записанных первым прогоном данных (другой stamp —
    # «следующий запуск»): записывать нечего
    value2, report2 = migrate_json_file(fs, path, fill, default={},
                                        stamp="20261209-130000")
    assert report2.written is False
    assert report2.backups == []
    assert value2 == {"rev": 5, "old_key": 1, "new_key": "default"}
    # contents прежней записи не изменились
    assert json.loads(fs.files[path].decode("utf-8")) == \
        {"rev": 5, "old_key": 1, "new_key": "default"}


def test_write_only_when_changed(tmp_path: Path) -> None:
    # содержимое не изменилось — без записи и без бэкапа
    fs = FakeFs()
    path = tmp_path / "settings.json"
    seed(fs, path, {"new_key": "default"})
    value, report = migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    assert value == {"new_key": "default"}
    assert report.written is False
    assert report.backups == []


# ---------------------------------------------------------------- механика

def test_unreadable_file_no_crash(tmp_path: Path) -> None:
    # нечитаемый файл (права): ok=False, заметка, умолчания, без копии
    fs = FakeFs()
    path = tmp_path / "settings.json"
    seed(fs, path, {"x": 1})
    fs.deny_read.add(path)
    value, report = migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    assert value == {"new_key": "default"}
    assert any("доступ запрещён" in note for note in report.notes)
    assert report.backups == []


def test_transform_error_propagates(tmp_path: Path) -> None:
    # ошибка трансформации — баг кода, наружу не глотается
    fs = FakeFs()
    path = tmp_path / "settings.json"
    seed(fs, path, {"x": 1})

    def boom(data, notes):
        raise ValueError("баг трансформации")

    with pytest.raises(ValueError, match="баг трансформации"):
        migrate_json_file(fs, path, boom, default={}, stamp=STAMP)


def test_backup_name_collision(tmp_path: Path) -> None:
    # тот же stamp дважды: вторая копия — со счётчиком
    fs = FakeFs()
    path = tmp_path / "settings.json"
    seed(fs, path, {"v": 1})
    first = backup_file(fs, path, STAMP)
    seed(fs, path, {"v": 2})
    second = backup_file(fs, path, STAMP)
    assert first.name == f"settings.json.bak-{STAMP}"
    assert second.name == f"settings.json.bak-{STAMP}-1"
    assert json.loads(fs.files[first].decode("utf-8")) == {"v": 1}
    assert json.loads(fs.files[second].decode("utf-8")) == {"v": 2}


def test_save_format(tmp_path: Path) -> None:
    # формат omarchy save_json: UTF-8, indent 2, завершающий перевод строки
    fs = FakeFs()
    path = tmp_path / "settings.json"
    migrate_json_file(fs, path, fill, default={}, stamp=STAMP)
    text = fs.files[path].decode("utf-8")
    assert text.endswith("\n")
    assert text == json.dumps({"new_key": "default"}, ensure_ascii=False,
                              indent=2) + "\n"


def test_load_json_missing(tmp_path: Path) -> None:
    fs = FakeFs()
    load = load_json(fs, tmp_path / "нет.json", default={"d": 1})
    assert isinstance(load, JsonLoad)
    assert load.missing is True and load.ok is True
    assert load.data == {"d": 1}


def test_report_defaults() -> None:
    report = MigrationReport()
    assert report.written is False
    assert report.backups == []
    assert report.notes == []


def test_location_independent(tmp_path: Path) -> None:
    # §11: «Windows %APPDATA% против Linux XDG — единая точка входа» —
    # механизм не знает про расположения: один и тот же сценарий в двух
    # «корневых» каталогах (windows-стиль и XDG-стиль) даёт один результат.
    fs = FakeFs()
    results = []
    for root in (tmp_path / "AppData" / "Roaming" / "bypass",
                 tmp_path / ".local" / "share" / "bypass"):
        path = root / "settings.json"
        path.parent.mkdir(parents=True, exist_ok=True)
        seed(fs, path, {"old_key": 1})
        value, report = migrate_json_file(fs, path, fill, default={},
                                          stamp=STAMP)
        results.append((value, report.written,
                        [item.name for item in report.backups]))
    assert results[0] == results[1]
    assert results[0][1] is True

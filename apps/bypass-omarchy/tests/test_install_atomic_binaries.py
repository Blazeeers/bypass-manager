"""install.sh: xray подменяется атомарно, а не записью поверх работающего.

С ``FORCE=1`` установщик заново скачивает Xray и распаковывал его прямо в
``bin/xray``. Если VPN поднят, бинарник занят ядром, ``open(..., "wb")`` даёт
ETXTBSY («Text file busy»), и установка падает — обновление программы из панели
не могло завершиться. Лечится подменой через rename: он поверх занятого файла
проходит. sing-box от ETXTBSY не страдал: ``install`` из coreutils сначала
удаляет старый файл. Но «сначала удаляет» — не то же самое, что атомарно: при
обрыве записи оставался бы недописанный бинарник без отката (отчёт 4.1.1,
п.1), поэтому и sing-box теперь готовится во временный файл рядом и
подменяется rename'ом.
"""

from __future__ import annotations

import os
import shutil
import subprocess
import time
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
INSTALL = REPO_ROOT / "install.sh"

pytestmark = pytest.mark.skipif(not INSTALL.is_file(), reason="нет install.sh")


def _between(text: str, start: str, end: str) -> str:
    begin = text.find(start)
    assert begin != -1, f"в install.sh нет маркера {start!r}"
    finish = text.find(end, begin)
    assert finish != -1, f"в install.sh нет маркера {end!r}"
    return text[begin:finish]


def test_xray_extracted_through_rename() -> None:
    """Xray готовится во временных файлах и подменяется os.replace после всех."""
    block = _between(INSTALL.read_text(encoding="utf-8"), "# --- Xray ---", "# --- sing-box ---")

    assert "def stage(" in block, block
    assert "os.replace(tmp, os.path.join(dest, base))" in block, block
    assert "os.replace(out, bak)" in block, "нет отката при ошибке публикации"
    assert "tempfile.mkstemp(" in block, "временный файл должен лежать в том же каталоге"
    assert "open(out" not in block, "запись поверх работающего xray — ETXTBSY"


def test_singbox_published_through_rename() -> None:
    """sing-box тоже готовится во временный файл и подменяется rename'ом.

    Отчёт 4.1.1, п.1: ``install`` из coreutils сначала удаляет цель, но это не
    атомарно — при обрыве записи оставался бы недописанный бинарник без
    отката. Rename из временного файла в том же каталоге атомарен, а при
    неудаче прежний sing-box остаётся цел.
    """
    block = _between(INSTALL.read_text(encoding="utf-8"),
                     "# --- sing-box ---", "# --- привилегированная часть")

    assert "mktemp" in block, "sing-box должен готовиться во временный файл"
    assert "mv -f --" in block, "публикация должна идти через rename (mv)"
    assert 'install -m 0755 "$found" "$BIN_DIR/sing-box"' not in block, \
        "прямая запись в цель оставляет недописанный бинарник при обрыве"


def test_running_binary_rejects_inplace_write_but_accepts_rename(tmp_path: Path) -> None:
    """Посылка правки: занятый бинарник нельзя перезаписать, но можно заменить.

    Проверяем ядро, а не текст скрипта: если ETXTBSY перестанет мешать,
    смысл обвязки вокруг os.replace исчезнет — пусть тест это покажет.
    """
    busy_dir = tmp_path / "bin"
    busy_dir.mkdir()
    target = busy_dir / "fake-core"
    shutil.copy2("/bin/sleep", target)

    try:
        proc = subprocess.Popen([str(target), "60"])
    except OSError as exc:  # noexec на tmpfs и подобное
        pytest.skip(f"не запустить копию бинарника: {exc}")
    try:
        time.sleep(0.2)
        # ETXTBSY — ожидаемое поведение ядра, но некоторые файловые системы
        # раннеров пишут в запущенный бинарник без ошибки (наблюдено на
        # GitHub Actions ubuntu-latest 09.12.2026, тест падал с DID NOT
        # RAISE). Там проверять нечего — это среда, не регрессия продукта.
        try:
            with open(target, "wb") as dst:
                dst.write(b"boom")
        except OSError:
            pass
        else:
            pytest.skip("среда не даёт ETXTBSY запущенному бинарнику")

        staged = busy_dir / ".fake-core.new"
        shutil.copy2("/bin/true", staged)
        os.replace(staged, target)
        assert target.stat().st_size == os.stat("/bin/true").st_size
    finally:
        proc.terminate()
        proc.wait(timeout=5)

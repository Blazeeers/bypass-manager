"""install.sh: Xray живёт у пользователя, root-копия ядра не создаётся.

Xray ищет ``geosite.dat``/``geoip.dat`` рядом со своим executable, поэтому
пользовательский комплект ставится в ``~/.local/share/omavpn/bin`` целиком.
Root-часть с 4.0.11 копирует только CLI и sing-box (caps) и идемпотентно
удаляет legacy ``$sys_bin/xray`` — но лишь когда пользовательский комплект на
месте. Повторный install не понижает установленное ядро до версии из архива.
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import zipfile
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
INSTALL = REPO / "install.sh"

pytestmark = pytest.mark.skipif(not INSTALL.is_file(), reason="нет install.sh")


def _xray_block() -> str:
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find("# --- Xray ---")
    end = text.find("# --- sing-box ---", begin)
    assert begin != -1 and end != -1, "в install.sh нет блока Xray"
    return text[begin:end]


def _heredoc_scripts(block: str) -> list[str]:
    """Все питон-heredoc блока Xray по порядку."""
    scripts: list[str] = []
    pos = 0
    while True:
        begin = block.find("<<'PY'", pos)
        if begin == -1:
            return scripts
        begin = block.find("\n", begin) + 1
        end = block.find("\nPY\n", begin)
        assert end != -1, "heredoc PY не закрыт"
        scripts.append(block[begin:end])
        pos = end + 1


def _extract_script(block: str) -> str:
    """Питон-код первого heredoc внутри блока Xray."""
    scripts = _heredoc_scripts(block)
    assert scripts, "в блоке Xray нет heredoc PY"
    return scripts[0]


def test_xray_block_extracts_geo_assets() -> None:
    block = _xray_block()
    for name in ("geosite.dat", "geoip.dat"):
        assert name in block, f"install.sh не распаковывает {name}"


def test_xray_block_still_extracts_binary_atomically() -> None:
    block = _xray_block()
    # Комплект сначала готовится целиком (stage), затем публикуется rename'ом
    # с откатом: новый xray не остаётся со старыми dat.
    assert "def stage(" in block
    assert "os.replace(tmp, os.path.join(dest, base))" in block
    assert "os.replace(out, bak)" in block
    assert "open(out" not in block, "запись поверх работающего xray — ETXTBSY"


def test_installer_root_step_copies_geo_assets_via_helper() -> None:
    """Копирует не `install` (следует симлинкам), а root-copy-помощник."""
    hook = _hook_script()
    for name in ("geosite.dat", "geoip.dat"):
        assert f'set -- "$@" file "$bin_dir/{name}" "$sys_bin/{name}" 0644' in hook
    assert 'python3 -c "$helper_code" "$@"' in hook
    assert "install -o root" not in hook


def test_root_command_gets_code_and_content_as_arguments() -> None:
    """Root не читает пользовательские файлы: код и контент — в argv родителя."""
    text = INSTALL.read_text(encoding="utf-8")
    hook = _hook_script()

    # Код хелпера — фиксированная переменная install.sh, а не файл.
    assert 'HELPER_CODE="$(cat <<\'PY\'' in text
    assert "helper_code=${10}" in hook
    assert 'python3 -c "$helper_code"' in hook
    for stale in ("ROOT_COPY_HELPER", "HOOK_RENDERED", "POLKIT_RENDERED"):
        assert stale not in text, f"осталась передача через файл: {stale}"
    # Хуки и polkit — как text-аргументы, не пути к temp-файлам.
    assert 'text "$hook_content" "$hook_nm"' in hook
    assert 'text "$sleep_content" "$hook_sleep"' in hook
    assert 'text "$polkit_content" "$polkit_dest"' in hook
    assert '"$HOOK_CONTENT" "$SLEEP_CONTENT"' in text
    assert '"$POLKIT_CONTENT"' in text


def _make_zip(path: Path, members: dict[str, bytes]) -> Path:
    with zipfile.ZipFile(path, "w") as zf:
        for name, data in members.items():
            zf.writestr(name, data)
    return path


def _run_extract(
    tmp_path: Path,
    members: dict[str, bytes],
    *,
    script: str | None = None,
    prelude: str = "",
    existing: dict[str, tuple[bytes, int]] | None = None,
) -> tuple[subprocess.CompletedProcess, Path]:
    archive = _make_zip(tmp_path / "xray.zip", members)
    dest = tmp_path / "bin"
    dest.mkdir()
    for name, (data, mode) in (existing or {}).items():
        path = dest / name
        path.write_bytes(data)
        path.chmod(mode)
    code = script if script is not None else _extract_script(_xray_block())
    proc = subprocess.run(
        ["python3", "-c", prelude + "import sys\n" + code, str(archive), str(dest)],
        capture_output=True, text=True,
    )
    return proc, dest


def test_extract_writes_binary_and_dat(tmp_path: Path) -> None:
    members = {"xray": b"binary", "geosite.dat": b"geosite", "geoip.dat": b"geoip"}
    proc, dest = _run_extract(tmp_path, members)
    assert proc.returncode == 0, proc.stderr
    assert (dest / "xray").read_bytes() == members["xray"]
    assert (dest / "xray").stat().st_mode & 0o777 == 0o755
    for name in ("geosite.dat", "geoip.dat"):
        assert (dest / name).read_bytes() == members[name]
        assert (dest / name).stat().st_mode & 0o777 == 0o644


def test_extract_refuses_incomplete_archive(tmp_path: Path) -> None:
    """Архив без гео-баз отвергается до установки: ни байта в каталоге."""
    proc, dest = _run_extract(tmp_path, {"xray": b"binary"})
    assert proc.returncode != 0, proc.stdout
    assert "полного комплекта" in proc.stderr
    assert "geosite.dat" in proc.stderr and "geoip.dat" in proc.stderr
    assert list(dest.iterdir()) == [], "частичная установка недопустима"


def test_extract_fails_without_xray(tmp_path: Path) -> None:
    proc, _ = _run_extract(tmp_path, {"geosite.dat": b"geosite", "geoip.dat": b"geoip"})
    assert proc.returncode != 0
    assert "полного комплекта" in proc.stderr
    assert "xray" in proc.stderr


# --------------------------------------------------------------------------- #
# Атомарная публикация: без окна «ядра нет» и без мусорных бэкапов
# --------------------------------------------------------------------------- #

_FAIL_ON_GEOIP_PUBLISH = (
    "import os as _os\n"
    "_orig_replace = _os.replace\n"
    "def _replace(src, dst):\n"
    "    if str(dst).endswith('geoip.dat') and '.stage-' in str(src):\n"
    "        raise OSError(28, 'инъекция: нет места на диске')\n"
    "    return _orig_replace(src, dst)\n"
    "_os.replace = _replace\n"
)

# os.link недоступен (другой раздел, EPERM, ФС без hardlink): бэкап обязан
# перейти на os.replace, а прогон — остаться успешным. След попытки — в файл
# рядом с dest, чтобы тест видел, что fallback действительно сработал.
_NO_HARDLINK = (
    "import os as _os\n"
    "def _link(src, dst, **kwargs):\n"
    "    log = _os.path.join(_os.path.dirname(_os.path.dirname(str(src))),\n"
    "                        'link-tried.log')\n"
    "    with open(log, 'a') as fh:\n"
    "        fh.write(str(src) + '\\n')\n"
    "    raise OSError(18, 'инъекция: другой раздел (EXDEV)')\n"
    "_os.link = _link\n"
)

# В момент публикации (rename из .stage-) цель обязана быть на месте, а её
# бэкап — жёсткой ссылкой с уникальным именем. Всё это пишем в publish.log.
_LOG_PUBLISH = (
    "import os as _os, json as _json\n"
    "_orig_replace = _os.replace\n"
    "def _replace(src, dst):\n"
    "    s, d = str(src), str(dst)\n"
    "    if '.stage-' in s:\n"
    "        parent = _os.path.dirname(d)\n"
    "        entry = {'target': d, 'exists': _os.path.lexists(d), 'inode': -1,\n"
    "                 'backups': [], 'backup_inode': -1, 'backup_islink': False}\n"
    "        entry['backups'] = [n for n in _os.listdir(parent)\n"
    "                            if '.omavpn-old' in n\n"
    "                            and n.startswith(_os.path.basename(d) + '.omavpn-old')]\n"
    "        if entry['exists']:\n"
    "            entry['inode'] = _os.stat(d).st_ino\n"
    "        if entry['backups']:\n"
    "            bak = _os.path.join(parent, entry['backups'][0])\n"
    "            entry['backup_islink'] = _os.path.islink(bak)\n"
    "            entry['backup_inode'] = _os.stat(bak, follow_symlinks=False).st_ino\n"
    "        with open(_os.path.join(_os.path.dirname(parent), 'publish.log'), 'a') as fh:\n"
    "            fh.write(_json.dumps(entry) + '\\n')\n"
    "    return _orig_replace(src, dst)\n"
    "_os.replace = _replace\n"
)


def test_publish_keeps_target_and_uses_unique_hardlink_backup(tmp_path: Path) -> None:
    """Между бэкапом и публикацией цель не исчезает; бэкап — hardlink с pid-ns."""
    members = {"xray": b"new-xray", "geosite.dat": b"new-geosite",
               "geoip.dat": b"new-geoip"}
    existing = {"xray": (b"old-xray", 0o755),
                "geosite.dat": (b"old-geosite", 0o644),
                "geoip.dat": (b"old-geoip", 0o644)}
    proc, dest = _run_extract(tmp_path, members, prelude=_LOG_PUBLISH,
                              existing=existing)

    assert proc.returncode == 0, proc.stderr
    log = (tmp_path / "publish.log").read_text("utf-8").splitlines()
    by_name = {os.path.basename(json.loads(line)["target"]): json.loads(line)
               for line in log}
    for name in members:
        entry = by_name[name]
        assert entry["exists"] is True, (
            f"{name}: окно «файла нет» между бэкапом и публикацией"
        )
        assert len(entry["backups"]) == 1, entry
        assert re.fullmatch(re.escape(name) + r"\.omavpn-old-\d+-\d+",
                            entry["backups"][0]), entry["backups"][0]
        assert entry["backup_islink"] is False, "бэкап подменён симлинком"
        assert entry["backup_inode"] == entry["inode"], (
            "бэкап не hardlink: старый файл уносили, цель исчезала"
        )


def test_extract_failure_on_third_publish_restores_old_set(tmp_path: Path) -> None:
    """Сбой на публикации geoip возвращает прежний комплект и его режимы."""
    members = {"xray": b"new-xray", "geosite.dat": b"new-geosite",
               "geoip.dat": b"new-geoip"}
    existing = {"xray": (b"old-xray", 0o755),
                "geosite.dat": (b"old-geosite", 0o644),
                "geoip.dat": (b"old-geoip", 0o644)}
    proc, dest = _run_extract(tmp_path, members, prelude=_FAIL_ON_GEOIP_PUBLISH,
                              existing=existing)

    assert proc.returncode != 0, proc.stdout
    assert (dest / "xray").read_bytes() == b"old-xray", "ядро не откачено"
    assert (dest / "geosite.dat").read_bytes() == b"old-geosite"
    assert (dest / "geoip.dat").read_bytes() == b"old-geoip"
    assert (dest / "xray").stat().st_mode & 0o777 == 0o755
    assert (dest / "geosite.dat").stat().st_mode & 0o777 == 0o644
    assert (dest / "geoip.dat").stat().st_mode & 0o777 == 0o644
    leftovers = sorted(path.name for path in dest.iterdir())
    assert leftovers == ["geoip.dat", "geosite.dat", "xray"], leftovers


def test_extract_success_leaves_no_old_backups(tmp_path: Path) -> None:
    members = {"xray": b"new-xray", "geosite.dat": b"new-geosite",
               "geoip.dat": b"new-geoip"}
    existing = {"xray": (b"old-xray", 0o755),
                "geosite.dat": (b"old-geosite", 0o644),
                "geoip.dat": (b"old-geoip", 0o644)}
    proc, dest = _run_extract(tmp_path, members, existing=existing)

    assert proc.returncode == 0, proc.stderr
    for name, data in members.items():
        assert (dest / name).read_bytes() == data
    leftovers = sorted(path.name for path in dest.iterdir())
    assert leftovers == ["geoip.dat", "geosite.dat", "xray"], leftovers


def test_publish_falls_back_to_rename_without_hardlink(tmp_path: Path) -> None:
    """os.link падает (EXDEV): бэкап делается rename'ом, публикация проходит."""
    members = {"xray": b"new-xray", "geosite.dat": b"new-geosite",
               "geoip.dat": b"new-geoip"}
    existing = {"xray": (b"old-xray", 0o755),
                "geosite.dat": (b"old-geosite", 0o644),
                "geoip.dat": (b"old-geoip", 0o644)}
    proc, dest = _run_extract(tmp_path, members,
                              prelude=_NO_HARDLINK + _LOG_PUBLISH,
                              existing=existing)

    assert proc.returncode == 0, proc.stderr
    tried = (tmp_path / "link-tried.log").read_text("utf-8").split()
    assert len(tried) == len(members), f"os.link не пробовали: {tried}"
    # Бэкап всё равно создан — уже rename'ом, с тем же уникальным суффиксом.
    log = (tmp_path / "publish.log").read_text("utf-8").splitlines()
    by_name = {os.path.basename(json.loads(line)["target"]): json.loads(line)
               for line in log}
    for name in members:
        entry = by_name[name]
        assert len(entry["backups"]) == 1, entry
        assert re.fullmatch(re.escape(name) + r"\.omavpn-old-\d+-\d+",
                            entry["backups"][0]), entry["backups"][0]
        # В fallback-режиме цель перенесена в бэкап до публикации.
        assert entry["exists"] is False, entry
    for name, data in members.items():
        assert (dest / name).read_bytes() == data
    assert (dest / "xray").stat().st_mode & 0o777 == 0o755
    assert (dest / "geosite.dat").stat().st_mode & 0o777 == 0o644
    assert (dest / "geoip.dat").stat().st_mode & 0o777 == 0o644
    leftovers = sorted(path.name for path in dest.iterdir())
    assert leftovers == ["geoip.dat", "geosite.dat", "xray"], leftovers


def test_fallback_backup_rolls_back_without_hardlink(tmp_path: Path) -> None:
    """EXDEV + сбой публикации: rename-бэкап возвращает прежний комплект."""
    members = {"xray": b"new-xray", "geosite.dat": b"new-geosite",
               "geoip.dat": b"new-geoip"}
    existing = {"xray": (b"old-xray", 0o755),
                "geosite.dat": (b"old-geosite", 0o644),
                "geoip.dat": (b"old-geoip", 0o644)}
    proc, dest = _run_extract(tmp_path, members,
                              prelude=_NO_HARDLINK + _FAIL_ON_GEOIP_PUBLISH,
                              existing=existing)

    assert proc.returncode != 0, proc.stdout
    assert (dest / "xray").read_bytes() == b"old-xray", "ядро не откачено"
    assert (dest / "geosite.dat").read_bytes() == b"old-geosite"
    assert (dest / "geoip.dat").read_bytes() == b"old-geoip"
    assert (dest / "xray").stat().st_mode & 0o777 == 0o755
    leftovers = sorted(path.name for path in dest.iterdir())
    assert leftovers == ["geoip.dat", "geosite.dat", "xray"], leftovers


def test_geo_fetch_heredoc_does_not_touch_xray(tmp_path: Path) -> None:
    """Докачка пишет только отсутствующие dat: работающий xray и старый dat целы."""
    scripts = _heredoc_scripts(_xray_block())
    assert len(scripts) >= 2, "пропал heredoc докачки гео-баз"
    members = {"xray": b"new-xray", "geosite.dat": b"geosite",
               "geoip.dat": b"geoip"}
    existing = {"xray": (b"running-xray", 0o755),
                "geosite.dat": (b"old-geosite", 0o644)}
    proc, dest = _run_extract(tmp_path, members, script=scripts[1],
                              existing=existing)

    assert proc.returncode == 0, proc.stderr
    assert (dest / "xray").read_bytes() == b"running-xray"
    assert (dest / "xray").stat().st_mode & 0o777 == 0o755
    assert (dest / "geosite.dat").read_bytes() == b"old-geosite"
    assert (dest / "geoip.dat").read_bytes() == b"geoip"


# --------------------------------------------------------------------------- #
# Root-часть: миграция legacy-копии ядра
# --------------------------------------------------------------------------- #


def _hook_script() -> str:
    """Фиксированное тело HOOK_CMD (запускается с путями-аргументами)."""
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find("HOOK_CMD=(sh -c '")
    end = text.find("' sh ", begin)
    assert begin != -1 and end != -1, "в install.sh нет HOOK_CMD"
    script = text[begin + len("HOOK_CMD=(sh -c '"):end]
    # Внутри одинарных кавычек не должно быть апострофов: иначе скрипт рвётся.
    assert "'" not in script
    return script


def _stubs(tmp_path: Path, *, fail_on: str = "") -> Path:
    """PATH-заглушки: setcap и systemctl — no-op (или падают, если задано)."""
    directory = tmp_path / "stubs"
    directory.mkdir(parents=True, exist_ok=True)
    for name in ("setcap", "systemctl"):
        body = "#!/bin/sh\nexit 1\n" if name == fail_on else "#!/bin/sh\nexit 0\n"
        (directory / name).write_text(body, encoding="utf-8")
        (directory / name).chmod(0o755)
    return directory


def _helper_source() -> str:
    """Текст root-side python-хелпера копирования (фиксированный в install.sh)."""
    marker = "HELPER_CODE=\"$(cat <<'PY'\n"
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find(marker)
    assert begin != -1, "в install.sh нет HELPER_CODE"
    begin += len(marker)
    end = text.find("\nPY\n", begin)
    assert end != -1, "heredoc хелпера не закрыт"
    return text[begin:end]


class _Tree:
    """Временная раскладка установки: user-каталог, sys-каталог, HOOK-аргументы."""

    def __init__(self, tmp_path: Path, *, user_xray: bool = True,
                 geosite: bool = True, geoip: bool = True,
                 root_xray: bool = True, geosite_symlink: bool = False,
                 hook_nm_dir: bool = False, fail_on: str = "") -> None:
        self.root = tmp_path
        self.fail_on = fail_on
        self.sys_bin = tmp_path / "sys"
        self.local_bin = tmp_path / "local"
        self.bin_dir = tmp_path / "bin"
        self.local_bin.mkdir()
        self.bin_dir.mkdir()
        (self.local_bin / "omavpn").write_bytes(b"CLI")
        (self.bin_dir / "sing-box").write_bytes(b"SING-BOX")
        if user_xray:
            path = self.bin_dir / "xray"
            path.write_bytes(b"USER-XRAY")
            path.chmod(0o755)
        if geosite_symlink:
            outside = tmp_path / "outside-geosite.dat"
            outside.write_bytes(b"ROOT-ONLY")
            (self.bin_dir / "geosite.dat").symlink_to(outside)
        elif geosite:
            (self.bin_dir / "geosite.dat").write_bytes(b"geosite")
        if geoip:
            (self.bin_dir / "geoip.dat").write_bytes(b"geoip")
        if root_xray:
            self.sys_bin.mkdir()
            (self.sys_bin / "xray").write_bytes(b"ROOT-XRAY")
        self.here = tmp_path / "here"
        (self.here / "system").mkdir(parents=True)
        (self.here / "system" / "omavpn-net-sleep").write_bytes(b"sleep")
        self.hook_content = "# hook for user\n"
        self.sleep_content = "# sleep hook\n"
        self.polkit_content = "polkit { user = \"test\"; }\n"
        self.hook_nm = tmp_path / "etc" / "hook-nm"
        self.hook_sleep = tmp_path / "etc" / "hook-sleep"
        self.polkit_dest = tmp_path / "etc" / "polkit"
        if hook_nm_dir:
            self.hook_nm.mkdir(parents=True)
            (self.hook_nm / "inside").write_bytes(b"keep")

    def argv(self, helper_code: str) -> list[str]:
        return [
            str(self.sys_bin), str(self.local_bin), str(self.bin_dir),
            self.hook_content, self.sleep_content, self.polkit_content,
            str(self.hook_nm), str(self.hook_sleep), str(self.polkit_dest),
            helper_code,
        ]

    def run(self) -> subprocess.CompletedProcess:
        env = {
            "PATH": f"{_stubs(self.root / 'stubs-once', fail_on=self.fail_on)}"
                    ":/usr/bin:/bin",
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
        }
        return subprocess.run(
            ["sh", "-c", _hook_script(), "sh", *self.argv(_helper_source())],
            capture_output=True, text=True, env=env, timeout=30,
        )


def test_root_step_migrates_legacy_xray(tmp_path: Path) -> None:
    """Полный пользовательский комплект: legacy $sys_bin/xray удалён, остальное — нет."""
    tree = _Tree(tmp_path)
    proc = tree.run()

    assert proc.returncode == 0, proc.stderr
    assert not (tree.sys_bin / "xray").exists(), "legacy root-копия должна быть удалена"
    assert (tree.sys_bin / "omavpn").read_bytes() == b"CLI"
    assert (tree.sys_bin / "sing-box").read_bytes() == b"SING-BOX"
    assert (tree.sys_bin / "geosite.dat").read_bytes() == b"geosite"
    assert (tree.sys_bin / "geoip.dat").read_bytes() == b"geoip"
    assert "оставлен" not in proc.stderr


def test_root_step_is_idempotent(tmp_path: Path) -> None:
    """Повторная миграция ничего не ломает: файлов нет, код 0."""
    tree = _Tree(tmp_path)
    assert tree.run().returncode == 0
    assert (tree.bin_dir / "xray").read_bytes() == b"USER-XRAY"

    proc = tree.run()
    assert proc.returncode == 0, proc.stderr
    assert not (tree.sys_bin / "xray").exists()


@pytest.mark.parametrize("flags", [
    {"user_xray": False},
    {"geosite": False},
    {"geoip": False},
])
def test_root_step_keeps_legacy_without_user_set(tmp_path: Path, flags: dict) -> None:
    """Нет полного пользовательского комплекта — legacy остаётся, есть предупреждение."""
    tree = _Tree(tmp_path, **flags)
    proc = tree.run()

    assert proc.returncode == 0, proc.stderr
    assert (tree.sys_bin / "xray").read_bytes() == b"ROOT-XRAY"
    assert "неполный" in proc.stderr and "оставлен" in proc.stderr
    missing = next(name for name, value in flags.items() if value is False)
    token = {"user_xray": "xray", "geosite": "geosite.dat", "geoip": "geoip.dat"}[missing]
    assert token in proc.stderr


def test_root_step_never_creates_xray(tmp_path: Path) -> None:
    """Если legacy-копии нет, root-часть её не создаёт — ядро только у пользователя."""
    tree = _Tree(tmp_path, root_xray=False)
    proc = tree.run()

    assert proc.returncode == 0, proc.stderr
    assert not (tree.sys_bin / "xray").exists()


def test_installer_never_copies_xray_into_sys_bin() -> None:
    """Статическая гарантия: копирования xray в /usr/local/libexec больше нет."""
    text = INSTALL.read_text(encoding="utf-8")
    assert 'install -o root -g root -m 0755 "$bin_dir/xray" "$sys_bin/xray"' not in text
    hook = _hook_script()
    assert 'rm -f "$sys_bin/xray"' in hook
    # Удаление — только внутри root-команды: без root файл остаётся и не мешает
    # (bin/omavpn берёт пользовательскую копию первой).
    body = text.replace(hook, "")
    assert 'rm -f "$sys_bin/xray"' not in body
    assert "ROOT_FAIL=1" in text, "провал root-части не должен ронять установку"


# --------------------------------------------------------------------------- #
# Повторный install не понижает ядро
# --------------------------------------------------------------------------- #


def _version_gt_script() -> str:
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find("version_gt() {")
    end = text.find("\n}\n", begin) + 3
    assert begin != -1 and end != -1, "в install.sh нет version_gt"
    return text[begin:end]


@pytest.mark.parametrize(("left", "right", "expected"), [
    ("26.11.9", "26.3.27", True),
    ("26.3.27", "26.3.27", False),
    ("26.3.2", "26.3.27", False),
    ("1.14.1", "1.14.10", False),
    # Четырёхчастный хотфикс: sort -V понимает 4.0.11.1 > 4.0.11.
    ("4.0.11.1", "4.0.11", True),
    ("4.0.11", "4.0.11.1", False),
])
def test_version_gt_compares_numerically(left: str, right: str, expected: bool) -> None:
    script = _version_gt_script() + (
        f"\nif version_gt '{left}' '{right}'; then echo YES; else echo NO; fi\n"
    )
    proc = subprocess.run(["sh", "-c", script], capture_output=True, text=True)
    assert proc.returncode == 0, proc.stderr
    assert proc.stdout.strip() == ("YES" if expected else "NO")


def test_xray_downgrade_guard_runs_before_download() -> None:
    """FORCE-прогон сверяет установленную версию до скачивания архива."""
    block = _xray_block()
    guard = block.index('version_gt "$XRAY_INSTALLED_VER" "$XRAY_VER"')
    download = block.index('curl -fL --retry 3 -o "$TMP/xray.zip"')
    assert guard < download
    assert "оставляю установленный" in block


def test_root_step_rejects_symlinked_asset(tmp_path: Path) -> None:
    """Симлинк вместо geosite.dat отвергается: root-only файл не утечёт в sys_bin."""
    tree = _Tree(tmp_path, geosite_symlink=True)
    proc = tree.run()

    assert proc.returncode != 0, "симлинк-источник должен ронять root-часть"
    assert "симлинк" in proc.stderr
    assert not (tree.sys_bin / "geosite.dat").exists()
    assert not (tree.sys_bin / "omavpn").exists(), "частичной установки быть не должно"
    assert (tree.sys_bin / "xray").read_bytes() == b"ROOT-XRAY", \
        "legacy-копия удаляется только после успешного root-шага"


def test_root_step_failure_after_singbox_keeps_legacy_xray(tmp_path: Path) -> None:
    """Сбой на setcap (после установки sing-box) не должен лишать fallback."""
    tree = _Tree(tmp_path, fail_on="setcap")
    proc = tree.run()

    assert proc.returncode != 0, "сбой setcap обязан быть виден"
    assert (tree.sys_bin / "sing-box").read_bytes() == b"SING-BOX"
    assert (tree.sys_bin / "xray").read_bytes() == b"ROOT-XRAY", \
        "legacy удалён раньше, чем root-шаг дошёл до конца"


def test_root_step_rolls_back_all_on_mid_commit_failure(tmp_path: Path) -> None:
    """Сбой на середине серии замен возвращает все уже подменённые цели."""
    tree = _Tree(tmp_path, hook_nm_dir=True)
    (tree.sys_bin / "omavpn").write_bytes(b"OLD-CLI")
    (tree.sys_bin / "sing-box").write_bytes(b"OLD-SB")

    proc = tree.run()

    assert proc.returncode != 0, "цель-каталог обязана ронять root-часть"
    assert "каталог" in proc.stderr
    assert (tree.sys_bin / "omavpn").read_bytes() == b"OLD-CLI", "omavpn не откачен"
    assert (tree.sys_bin / "sing-box").read_bytes() == b"OLD-SB", "sing-box не откачен"
    assert (tree.hook_nm / "inside").read_bytes() == b"keep"
    assert (tree.sys_bin / "xray").read_bytes() == b"ROOT-XRAY"
    for directory in (tree.sys_bin, tree.hook_nm.parent):
        leftovers = [path.name for path in directory.iterdir()
                     if path.name.startswith(".")]
        assert leftovers == [], f"temp/бэкапы не убраны: {leftovers}"


def test_root_step_success_leaves_no_backups_or_temps(tmp_path: Path) -> None:
    """Успешный прогон: файлы на месте, temp/бэкапов не осталось."""
    tree = _Tree(tmp_path)
    proc = tree.run()

    assert proc.returncode == 0, proc.stderr
    assert (tree.sys_bin / "omavpn").read_bytes() == b"CLI"
    assert (tree.hook_nm).read_text(encoding="utf-8") == tree.hook_content
    assert os.stat(tree.hook_nm).st_mode & 0o777 == 0o755
    assert (tree.polkit_dest).read_text(encoding="utf-8") == tree.polkit_content
    assert os.stat(tree.polkit_dest).st_mode & 0o777 == 0o644
    for directory in (tree.sys_bin, tree.hook_nm.parent):
        leftovers = [path.name for path in directory.iterdir()
                     if path.name.startswith(".")]
        assert leftovers == [], f"temp/бэкапы не убраны: {leftovers}"


def test_installer_actually_runs_root_step() -> None:
    """После сборки HOOK_CMD идёт реальный вызов, а не только комментарий."""
    text = INSTALL.read_text(encoding="utf-8")
    tail = text[text.index("' sh \"$SYS_BIN\""):]
    # Комментарии не считаем: вызов должен быть кодом, а не описанием.
    code = "\n".join(line for line in tail.splitlines()
                     if not line.lstrip().startswith("#"))
    assert 'if sudo -n "${HOOK_CMD[@]}" 2>/dev/null; then' in code
    assert '[ -t 0 ] && [ -t 1 ] && sudo "${HOOK_CMD[@]}"' in code
    assert 'timeout 120 pkexec "${HOOK_CMD[@]}"' in code
    assert code.count("HOOK_OK=1") == 3


def test_helper_keeps_backup_when_restore_fails(tmp_path: Path) -> None:
    """Неудавшийся откат оставляет бэкап и печатает путь; чужие бэкапы чисты."""
    targets = tmp_path / "targets"
    targets.mkdir()
    target_a = targets / "a"
    target_a.write_bytes(b"OLD-A")
    target_b = targets / "b"
    target_b.write_bytes(b"OLD-B")
    target_c = targets / "c"
    target_c.mkdir()          # цель-каталог роняет commit после a и b

    prelude = (
        "import os as _os\n"
        "def _replace(src, dst):\n"
        "    if '.bak-' in str(src) and str(dst).endswith(os.sep + 'b'):\n"
        "        raise OSError(13, 'инъекция: откат b запрещён')\n"
        "    return _os.orig_replace(src, dst)\n"
        "_os.orig_replace = _os.replace\n"
        "_os.replace = _replace\n"
    )
    script = prelude + _helper_source()
    proc = subprocess.run(
        [sys.executable, "-c", script,
         "text", "NEW-A", str(target_a), "0644",
         "text", "NEW-B", str(target_b), "0644",
         "text", "NEW-C", str(target_c), "0644"],
        capture_output=True, text=True,
    )

    assert proc.returncode != 0
    assert "не удалось откатить" in proc.stderr
    assert target_a.read_bytes() == b"OLD-A", "первую цель откат обязан вернуть"
    assert target_b.read_bytes() == b"NEW-B\n", "сбойный откат оставляет новую версию"
    backups = [path for path in targets.iterdir() if ".bak-" in path.name]
    assert len(backups) == 1, [path.name for path in targets.iterdir()]
    assert backups[0].read_bytes() == b"OLD-B"
    assert "бэкап сохранён: " + str(backups[0]) in proc.stderr
    hidden = [path.name for path in targets.iterdir()
              if path.name.startswith(".") and path not in backups]
    assert hidden == [], f"temp/бэкапы не убраны: {hidden}"

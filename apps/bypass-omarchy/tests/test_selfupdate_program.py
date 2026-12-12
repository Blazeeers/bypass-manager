"""Самообновление программы: CLI ``--only program`` и делегирование из агента.

Всё офлайн: архив уже распакован в фейковый бандл, терминал и Popen — заглушки,
``omavpn-updater`` в песочнице — шелл-скрипт с готовым JSON. Сеть, systemd и
установщик не трогаются.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
UPDATER = REPO_ROOT / "bin" / "omavpn-updater"


# --- CLI: update_program через cmd_update("program") -------------------------
class _FakeBundle:
    """Стаб RepoBundle: корень — синтетическое дерево, без сети."""

    def __init__(self, root: Path, tag: str = "v4.1.0"):
        self.root = str(root)
        self.dir = ""
        self.tag = tag
        self.commit = "0" * 40
        self.keep = False
        self.cleaned = False

    def ensure(self) -> str:
        return ""

    def cleanup(self) -> None:
        self.cleaned = True


class _FakeSubprocess:
    """Заглушка модуля subprocess: Popen не запускает терминал."""

    DEVNULL = -3

    def __init__(self) -> None:
        self.calls: list[tuple[list[str], dict]] = []

    def Popen(self, argv, **kwargs):  # noqa: N802 — имя как в subprocess
        self.calls.append((list(argv), kwargs))
        return object()


@pytest.fixture
def updater_cli(tmp_path, monkeypatch):
    """bin/omavpn-updater как модуль с путями внутри tmp_path."""
    loader = importlib.machinery.SourceFileLoader(
        "omavpn_updater_selfupdate_probe", str(UPDATER)
    )
    spec = importlib.util.spec_from_loader(loader.name, loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)

    home = tmp_path / "home"
    monkeypatch.setattr(module, "HOME", str(home))
    monkeypatch.setattr(module, "LOCAL_BIN", str(home / ".local" / "bin"))
    monkeypatch.setattr(module, "LIB_DIR", str(home / ".local" / "lib" / "omavpn_core"))
    monkeypatch.setattr(module, "SHARE_DIR", str(home / ".local" / "share" / "omavpn"))
    monkeypatch.setattr(module, "CACHE_DIR", str(home / ".cache" / "omavpn"))
    monkeypatch.setattr(module, "UPDATE_LOCK",
                        str(home / ".cache" / "omavpn" / "update.lock"))
    monkeypatch.setattr(
        module, "PLUGIN_DIR",
        str(home / ".config" / "omarchy" / "plugins" / "io.github.blazeeers.omavpn"),
    )
    monkeypatch.setattr(module, "log_action", lambda *a, **k: None)
    return module


def _bundle_version(bundle_root: Path, version: str) -> None:
    package = bundle_root / "lib" / "omavpn_core"
    package.mkdir(parents=True, exist_ok=True)
    (package / "__init__.py").write_text(
        f'__version__ = "{version}"\n', encoding="utf-8"
    )


def _installed_version(module, version: str) -> None:
    package = Path(module.LIB_DIR)
    package.mkdir(parents=True, exist_ok=True)
    (package / "__init__.py").write_text(
        f'__version__ = "{version}"\n', encoding="utf-8"
    )


def _run_program(module, monkeypatch, bundle, terminal) -> tuple[dict, _FakeSubprocess]:
    monkeypatch.setattr(module, "_terminal", lambda: terminal)
    # Отцепку от cgroup проверяем отдельными тестами; здесь — простой запуск.
    monkeypatch.setattr(module, "_SCOPE_PREFIX", [])
    fake = _FakeSubprocess()
    monkeypatch.setattr(module, "subprocess", fake)
    monkeypatch.setattr(module, "RepoBundle", lambda: bundle)
    return module.cmd_update("program", _locked=True), fake


def test_cli_program_newer_release_opens_terminal_and_keeps_bundle(
    updater_cli, monkeypatch, tmp_path
):
    """Версия в архиве выше — установщик открывается, бандл не удаляется."""
    module = updater_cli
    _installed_version(module, "4.0.0")
    bundle_root = tmp_path / "bundle"
    _bundle_version(bundle_root, "4.1.0")
    bundle = _FakeBundle(bundle_root)

    result, fake = _run_program(module, monkeypatch, bundle, ["/usr/bin/foot", "-e"])

    assert result["ok"] is True, result
    assert result["deferred"] is True, result
    assert result["updated"] is False
    assert result["only"] == "program"
    assert bundle.keep is True, "установщик читает файлы бандла — удалять нельзя"
    assert len(fake.calls) == 1, fake.calls
    argv, kwargs = fake.calls[0]
    assert argv[:2] == ["/usr/bin/foot", "-e"]
    assert "FORCE=1 ./install.sh" in argv[-1]
    assert kwargs.get("start_new_session") is True


def test_cli_program_same_version_is_already_current(updater_cli, monkeypatch, tmp_path):
    """Версии равны — ни загрузки, ни терминала."""
    module = updater_cli
    _installed_version(module, "4.1.0")
    bundle_root = tmp_path / "bundle"
    _bundle_version(bundle_root, "4.1.0")
    bundle = _FakeBundle(bundle_root)

    result, fake = _run_program(module, monkeypatch, bundle, ["/usr/bin/foot", "-e"])

    assert result["ok"] is True, result
    assert result["updated"] is False
    assert result["deferred"] is False
    assert "уже актуальна" in result["message"], result
    assert fake.calls == [], "при равных версиях установщик не запускается"
    assert bundle.keep is False


def test_cli_program_runs_installer_outside_agent_cgroup(updater_cli, monkeypatch, tmp_path):
    """Терминал запускается через systemd-run --scope: агент остановится — установщик живёт."""
    module = updater_cli
    _installed_version(module, "4.0.0")
    bundle_root = tmp_path / "bundle"
    _bundle_version(bundle_root, "4.1.0")
    bundle = _FakeBundle(bundle_root)
    prefix = ["/usr/bin/systemd-run", "--user", "--scope", "--collect", "--quiet",
              "--description=omavpn: установка обновления", "--"]

    monkeypatch.setattr(module, "_terminal", lambda: ["/usr/bin/foot", "-e"])
    monkeypatch.setattr(module, "_SCOPE_PREFIX", list(prefix))
    fake = _FakeSubprocess()
    monkeypatch.setattr(module, "subprocess", fake)
    monkeypatch.setattr(module, "RepoBundle", lambda: bundle)

    result = module.cmd_update("program", _locked=True)

    assert result["ok"] is True and result["deferred"] is True, result
    assert len(fake.calls) == 1, fake.calls
    argv, _kwargs = fake.calls[0]
    assert argv[:len(prefix)] == prefix, argv
    assert argv[len(prefix):len(prefix) + 2] == ["/usr/bin/foot", "-e"], argv
    assert "FORCE=1 ./install.sh" in argv[-1]


def test_scope_prefix_without_systemd_run_is_empty(updater_cli, monkeypatch):
    """Нет systemd-run — запуск как раньше, без префикса и без падения."""
    module = updater_cli
    monkeypatch.setattr(module, "_SCOPE_PREFIX", None)
    monkeypatch.setattr(module.shutil, "which", lambda name: None)

    assert module._scope_prefix() == []
    assert module._scope_prefix() is module._SCOPE_PREFIX


def test_scope_prefix_probe_failure_falls_back(updater_cli, monkeypatch):
    """systemd-run есть, но --user недоступен — тоже запуск как есть."""
    module = updater_cli

    class _Fail:
        returncode = 1

    monkeypatch.setattr(module, "_SCOPE_PREFIX", None)
    monkeypatch.setattr(module.shutil, "which", lambda name: "/usr/bin/systemd-run")
    monkeypatch.setattr(module, "subprocess",
                        type("_SP", (), {"DEVNULL": -3,
                                         "run": staticmethod(lambda *a, **k: _Fail())}))

    assert module._scope_prefix() == []


def test_scope_prefix_probe_success_used_once(updater_cli, monkeypatch):
    """Удачный пробник — префикс с --scope, повторно не проверяем."""
    module = updater_cli
    calls: list[list[str]] = []

    class _Ok:
        returncode = 0

    def fake_run(argv, **kwargs):
        calls.append(list(argv))
        return _Ok()

    monkeypatch.setattr(module, "_SCOPE_PREFIX", None)
    monkeypatch.setattr(module.shutil, "which", lambda name: "/usr/bin/systemd-run")
    monkeypatch.setattr(module, "subprocess",
                        type("_SP", (), {"DEVNULL": -3, "run": staticmethod(fake_run)}))

    first = module._scope_prefix()
    second = module._scope_prefix()

    assert first == second, "префикс кэшируется"
    assert first[1:3] == ["--user", "--scope"], first
    assert first[-1] == "--", first
    assert len(calls) == 1, "пробник выполняется один раз"


def test_cli_program_without_terminal_is_manual(updater_cli, monkeypatch, tmp_path):
    """Терминала нет — ручной путь без запуска и без удаления бандла."""
    module = updater_cli
    _installed_version(module, "4.0.0")
    bundle_root = tmp_path / "bundle"
    _bundle_version(bundle_root, "4.1.0")
    bundle = _FakeBundle(bundle_root)

    result, fake = _run_program(module, monkeypatch, bundle, None)

    assert result["ok"] is False, result
    assert result["manual"] is True
    assert result["deferred"] is False
    assert "обнови вручную: cd" in result["message"], result
    assert fake.calls == []
    assert bundle.keep is False, "без установщика бандл можно удалить"


def test_cli_program_stale_release_is_manual_without_launch(
    updater_cli, monkeypatch, tmp_path
):
    """Релиз старше установленного — откат запрещён, терминал не открывается."""
    module = updater_cli
    _installed_version(module, "4.2.0")
    bundle_root = tmp_path / "bundle"
    _bundle_version(bundle_root, "4.1.0")
    bundle = _FakeBundle(bundle_root)

    result, fake = _run_program(module, monkeypatch, bundle, ["/usr/bin/foot", "-e"])

    assert result["ok"] is False, result
    assert result["manual"] is True
    assert "откат" in result["message"], result
    assert "4.2.0" in result["message"] and "4.1.0" in result["message"]
    assert fake.calls == [], "установщик старого релиза запускать нельзя"


# --- Агент: делегирование установленному omavpn-updater ----------------------
def _installed_prefix(tmp_path: Path, *, with_kernel: bool = True) -> Path:
    """Установленная раскладка: пакет без install.sh рядом.

    issue #3, пункт 2: раскладка должна быть самодостаточной. С
    ``with_kernel=True`` (положительный кейс) копируется и общее ядро
    bypass_manager — импорт ``omavpn_core.updater`` (который тянет store →
    ядро) не зависит от site-packages с editable-установкой. С
    ``with_kernel=False`` (отрицательный кейс) ядра нет — импорт updater
    обязан упасть ModuleNotFoundError, и проверка program отказывает.
    """
    prefix = tmp_path / "prefix"
    shutil.copytree(
        REPO_ROOT / "lib" / "omavpn_core",
        prefix / "lib" / "omavpn_core",
        ignore=shutil.ignore_patterns("__pycache__"),
    )
    if with_kernel:
        kernel_src = REPO_ROOT.parent.parent / "src" / "bypass_manager"
        assert kernel_src.is_dir(), f"нет исходников ядра: {kernel_src}"
        shutil.copytree(
            kernel_src,
            prefix / "lib" / "bypass_manager",
            ignore=shutil.ignore_patterns("__pycache__"),
        )
    assert not (prefix / "install.sh").exists()
    return prefix


def test_program_check_needs_kernel(tmp_path):
    # issue #3, пункт 2: проверка program обязана детектировать отсутствие
    # общего ядра — импорт omavpn_core.updater тянет store → bypass_manager.
    # python -S изолирует от site-packages (в CI ядро там есть через
    # editable-установку): проверяется целевая раскладка, а не окружение.
    def _import_updater(prefix: Path) -> subprocess.CompletedProcess:
        env = dict(os.environ)
        env["PYTHONPATH"] = str(prefix / "lib")
        return subprocess.run(
            [sys.executable, "-S", "-c", "import omavpn_core.updater"],
            capture_output=True, text=True, env=env, timeout=60,
            cwd=str(tmp_path),
        )

    # Положительный кейс: установлены оба пакета — импорт проходит.
    pos = _installed_prefix(tmp_path / "pos", with_kernel=True)
    assert _import_updater(pos).returncode == 0

    # Отрицательный кейс: ядро убрано — импорт падает, имя в ошибке.
    neg = _installed_prefix(tmp_path / "neg", with_kernel=False)
    done = _import_updater(neg)
    assert done.returncode != 0
    assert "bypass_manager" in done.stderr


def _fake_cli(root: Path, body: str) -> Path:
    cli = root / ".local" / "bin" / "omavpn-updater"
    cli.parent.mkdir(parents=True, exist_ok=True)
    cli.write_text("#!/bin/sh\n" + body + "\n", encoding="utf-8")
    cli.chmod(0o755)
    return cli


def _run_in_installed_copy(tmp_path, prefix: Path, root: Path, code: str) -> dict:
    env = dict(os.environ)
    env["PYTHONPATH"] = str(prefix / "lib")
    # Никакого стороннего updater из PATH: только тот, что в песочнице.
    env["PATH"] = "/usr/bin:/bin"
    env["HOME"] = str(root)
    done = subprocess.run(
        [sys.executable, "-c", code, str(root)],
        capture_output=True, text=True, env=env, timeout=60, cwd=str(tmp_path),
    )
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


_DELEGATE_CODE = (
    "import json, sys\n"
    "from omavpn_core import updater\n"
    "result = updater.update_component('program', root=sys.argv[1])\n"
    "print(json.dumps(result, ensure_ascii=False))\n"
)

_CALL_INSTALLED_COPY_CODE = (
    "import json, sys\n"
    "from omavpn_core import updater\n"
    "try:\n"
    "    updater._program_from_installed_copy(sys.argv[1])\n"
    "except updater.UpdateError as exc:\n"
    "    print(json.dumps({'error': str(exc)}))\n"
    "else:\n"
    "    print(json.dumps({'error': None}))\n"
)


def test_agent_delegates_deferred_to_installed_cli(tmp_path):
    """CLI отдал deferred — агент не выдумывает «обновлено», а ждёт установщик."""
    prefix = _installed_prefix(tmp_path)
    root = tmp_path / "root"
    _fake_cli(root, 'printf \'%s\\n\' \'{"ok":true,"deferred":true}\'')

    result = _run_in_installed_copy(tmp_path, prefix, root, _DELEGATE_CODE)

    assert result["ok"] is True, result
    assert result.get("deferred") is True, result
    assert result["updated"] == [], "deferred — не установлено"
    assert result["failed"] == []


def test_agent_raises_on_cli_error(tmp_path):
    """JSON с ok:false — UpdateError с текстом обновлятора."""
    prefix = _installed_prefix(tmp_path)
    root = tmp_path / "root"
    _fake_cli(root, 'printf \'%s\\n\' \'{"ok":false,"error":"x"}\'')

    result = _run_in_installed_copy(tmp_path, prefix, root, _CALL_INSTALLED_COPY_CODE)

    assert result["error"] == "x", result


def test_agent_raises_on_broken_json(tmp_path):
    """Не JSON — UpdateError, а не ложный успех."""
    prefix = _installed_prefix(tmp_path)
    root = tmp_path / "root"
    _fake_cli(root, "printf '%s\\n' 'не json'")

    result = _run_in_installed_copy(tmp_path, prefix, root, _CALL_INSTALLED_COPY_CODE)

    assert result["error"], result
    assert "не json" in result["error"], result


def test_agent_without_cli_is_manual_and_names_fresh_repository(tmp_path):
    """CLI нет — manual с честной подсказкой, без выдуманного ~/.local/install.sh."""
    prefix = _installed_prefix(tmp_path)
    root = tmp_path / "root"

    result = _run_in_installed_copy(tmp_path, prefix, root, _DELEGATE_CODE)

    assert result["ok"] is False, result
    assert result.get("manual") is True, result
    error = result["errors"]["program"]
    assert "свежего репозитория" in error, error
    assert "install.sh" not in error, error
    assert "~/.local/install.sh" not in error, error
    assert not (root / ".local" / "share" / "omavpn").exists()


def test_install_sh_is_never_looked_up_under_local_home():
    """Регрессия: установщик ищется только рядом с пакетом, не в ~/.local."""
    source = (REPO_ROOT / "lib" / "omavpn_core" / "updater.py").read_text(encoding="utf-8")
    # Путь к установщику строится только как _project_root() / "install.sh".
    paths = [line for line in source.splitlines() if '"install.sh"' in line]
    assert paths, "должен быть ровно один способ получить путь install.sh"
    for line in paths:
        assert "_project_root()" in line, line.strip()


# --- install.sh: снимок версий ----------------------------------------------
def _versions_function() -> str:
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    start = text.find("write_versions_file() {")
    end = text.find("\n}\nwrite_versions_file\n", start)
    assert start != -1 and end != -1, "в install.sh нет write_versions_file"
    return text[start:end + 3]


def test_install_sh_writes_versions_snapshot():
    """Статически: снимок пишется до «Итога» и содержит ключи контракта."""
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    assert text.count("write_versions_file") >= 2, "функция должна быть объявлена и вызвана"
    assert ".local/state/omavpn/versions.json" in text
    body = _versions_function()
    for key in ("program", "xray-core", "sing-box", "tgws", "zapret"):
        assert f'"{key}"' in body, f"нет ключа {key}"
    assert text.find("write_versions_file\n") < text.find("# --- Итог ---")


def _run_versions(tmp_path: Path, *, with_pacman: bool, with_python: bool = True):
    home = tmp_path / "home"
    here = tmp_path / "here"
    bindir = home / ".local" / "share" / "omavpn" / "bin"
    bindir.mkdir(parents=True)
    (here / "lib" / "omavpn_core").mkdir(parents=True)
    (here / "lib" / "omavpn_core" / "__init__.py").write_text(
        '__version__ = "4.0.2"\n', encoding="utf-8"
    )
    for name, text in (("xray", "Xray 26.3.27 (test)"), ("sing-box", "sing-box version 1.14.1")):
        binary = bindir / name
        binary.write_text(f'#!/bin/sh\necho "{text}"\n', encoding="utf-8")
        binary.chmod(0o755)
    tgws = home / ".local" / "share" / "tgwsproxy"
    tgws.mkdir(parents=True)
    (tgws / "version").write_text("1.2.3\n", encoding="utf-8")

    path_dirs = ["/usr/bin", "/bin"]
    # pacman подменяем всегда: иначе на машине с настоящим пакетом тест
    # «zapret не установлен» проверял бы реальную систему.
    fake_bin = tmp_path / "fakebin"
    fake_bin.mkdir()
    pacman = fake_bin / "pacman"
    if with_pacman:
        pacman.write_text('#!/bin/sh\necho "zapret2-bin 1.0.8-1"\n', encoding="utf-8")
    else:
        pacman.write_text("#!/bin/sh\nexit 1\n", encoding="utf-8")
    pacman.chmod(0o755)
    path_dirs.insert(0, str(fake_bin))
    if not with_python:
        path_dirs = [str(tmp_path / "empty")]  # python3 не находится
        (tmp_path / "empty").mkdir()

    script = (
        f'HOME_DIR="{home}"\n'
        f'HERE="{here}"\n'
        f'BIN_DIR="{bindir}"\n'
        + _versions_function()
        + "\nwrite_versions_file\necho rc:$?\n"
    )
    proc = subprocess.run(
        ["/usr/bin/bash", "-c", script],
        capture_output=True, text=True,
        env=dict(os.environ, PATH=os.pathsep.join(path_dirs)),
    )
    target = home / ".local" / "state" / "omavpn" / "versions.json"
    return proc, target


def test_versions_file_written_from_disk_state(tmp_path):
    """Функция на фикстуре пишет все ключи, версии сняты с диска."""
    proc, target = _run_versions(tmp_path, with_pacman=True)

    assert proc.returncode == 0, proc.stderr
    assert target.is_file(), proc.stderr
    data = json.loads(target.read_text(encoding="utf-8"))
    assert data["program"] == "4.0.2"
    # Версии ядер нормализованы: в снимке только число, без «Xray …»/«version».
    assert data["xray-core"] == "26.3.27"
    assert data["sing-box"] == "1.14.1"
    assert data["tgws"] == "1.2.3"
    assert data["zapret"] == "1.0.8-1"


def test_versions_file_without_pacman_leaves_zapret_empty(tmp_path):
    """Нет пакета/пакманного менеджера — пустая строка, а не падение."""
    proc, target = _run_versions(tmp_path, with_pacman=False)

    assert proc.returncode == 0, proc.stderr
    data = json.loads(target.read_text(encoding="utf-8"))
    assert data["zapret"] == ""
    assert data["program"] == "4.0.2"


def test_versions_file_failure_does_not_break_install(tmp_path):
    """Нет python3 — снимок не пишется, но код установки не страдает."""
    proc, target = _run_versions(tmp_path, with_pacman=True, with_python=False)

    assert proc.returncode == 0, proc.stderr
    assert "rc:0" in proc.stdout
    assert not target.exists()


# --- update_all: отложенный установщик не теряется ---------------------------
# Кнопка «обновить» в панели зовёт updates.update_all. Для программы агент
# делегирует CLI, а тот открывает установщик в терминале и отвечает
# deferred+messages. Раньше общий результат переносил только updated/failed/
# rolled_back/errors/manual/busy, поэтому панель видела пустой успех и не
# писала «установщик открыт в терминале».
def test_update_all_keeps_deferred_and_messages(monkeypatch):
    from omavpn_core import updater

    monkeypatch.setattr(
        updater,
        "check",
        lambda **kwargs: {"outdated": [], "program": {"outdated": True}, "error": None},
    )
    seen: list[str] = []

    def fake_update(name, **kwargs):
        seen.append(name)
        return {
            "ok": True,
            "deferred": True,
            "updated": [],
            "failed": [],
            "rolled_back": [],
            "errors": {},
            "messages": ["установщик открыт в терминале — введи пароль"],
            "notes": ["zapret2: phase=adopted"],
        }

    monkeypatch.setattr(updater, "update_component", fake_update)

    result = updater.update_all()

    assert seen == ["program"], result
    assert result.get("deferred") is True, result
    assert result["messages"] == ["установщик открыт в терминале — введи пароль"], result
    assert result["notes"] == ["zapret2: phase=adopted"], result
    assert result["ok"] is True, "deferred — не сбой, ok остаётся true"
    assert result["failed"] == [], result


def test_update_all_merges_notes_without_duplicates(monkeypatch):
    from omavpn_core import updater

    monkeypatch.setattr(
        updater,
        "check",
        lambda **kwargs: {"outdated": ["xray-core", "tgws"], "error": None},
    )

    def fake_update(name, **kwargs):
        return {
            "ok": True,
            "updated": [],
            "failed": [],
            "rolled_back": [],
            "errors": {},
            "notes": ["одинаковая заметка"],
        }

    monkeypatch.setattr(updater, "update_component", fake_update)

    result = updater.update_all()

    assert result["notes"] == ["одинаковая заметка"], "notes не должны дублироваться"



def test_install_sh_versions_snapshot_clears_program_outdated(tmp_path):
    """install.sh пишет versions.json program — cached сразу без outdated.

    Агент публикацию не делал (программа перезапустилась), поэтому кэш
    обязан сверяться со снимком версий при первом чтении.
    """
    prefix = _installed_prefix(tmp_path)
    root = tmp_path / "root"
    state_dir = root / ".local" / "state" / "omavpn"
    state_dir.mkdir(parents=True)
    (state_dir / "updates.json").write_text(json.dumps({
        "checked": 1_796_500_000.0,
        "outdated": ["program"],
        "components": {},
        "program": {"installed": "4.0.10", "latest": "v4.0.11",
                    "outdated": True, "update": True},
        "error": "",
    }), encoding="utf-8")
    (state_dir / "versions.json").write_text(
        json.dumps({"program": "4.0.11"}), encoding="utf-8")

    code = (
        "import json, sys\n"
        "from omavpn_core import updater\n"
        "print(json.dumps(updater.cached(sys.argv[1]), ensure_ascii=False))\n"
    )
    result = _run_in_installed_copy(tmp_path, prefix, root, code)

    assert result["program"]["installed"] == "4.0.11"
    assert result["program"]["outdated"] is False
    assert result["program"]["latest"] == "v4.0.11"
    assert "program" not in result["outdated"]

"""Изоляция CLI по ``OMAVPN_ROOT``: песочница вместо настоящего ``$HOME``.

``bin/bypass-status``, ``bin/omavpn`` и ``bin/omavpn-updater`` — отдельные
скрипты, они не импортируют ``omavpn_core.paths``. Раньше они строили пути от
``expanduser("~")`` всегда, и тест с ``root=tmp_path`` читал настоящий
``~/.cache/omavpn/updates.json`` (падал ``test_empty_cache_keeps_legacy_shape``).

Здесь проверяется контракт: ``OMAVPN_ROOT`` задан — все файлы состояния,
конфига и кэша под ним; не задан — прежнее поведение от ``$HOME``.
Настоящий домашний каталог тесты не читают и не пишут: роль «настоящего
HOME» играет фиктивный каталог в ``tmp_path``.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import subprocess
import sys
import time
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
BYPASS_STATUS = REPO_ROOT / "bin" / "bypass-status"
OMAVPN = REPO_ROOT / "bin" / "omavpn"
UPDATER = REPO_ROOT / "bin" / "omavpn-updater"

#: Метка в кэше обновлений: если она всплыла в выводе статуса — CLI прочитал
#: чужой (фиктивный «домашний») кэш, то есть песочница не работает.
MARKER_VERSION = "9.9.9-isolation-marker"


def _load(path: Path, name: str):
    """Загрузить скрипт без суффикса ``.py`` как модуль (main не запускается)."""
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _env(home: Path, root: Path | None = None) -> dict[str, str]:
    """Окружение подпроцесса: только явное, без унаследованных XDG-переменных."""
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(home),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "PYTHONDONTWRITEBYTECODE": "1",
    }
    if root is not None:
        env["OMAVPN_ROOT"] = str(root)
    return env


def _fake_home_with_marker(tmp_path: Path) -> Path:
    """Фиктивный дом: свежий кэш обновлений с меткой + заглушка CLI.

    Заглушка нужна, чтобы ``resolve_cli`` определил имя приложения (``omavpn``)
    и статус вообще пошёл читать кэш: без CLI ``app`` пустой и кэш не читается.
    """
    home = tmp_path / "fake-home"
    cache = home / ".cache" / "omavpn"
    cache.mkdir(parents=True)
    (cache / "updates.json").write_text(
        json.dumps({
            "checked": time.time(),
            "zapret": {"installed": "1.0.0", "latest": MARKER_VERSION,
                       "update": True},
            "tgwsproxy": {"installed": "1.13.0", "latest": MARKER_VERSION,
                          "update": True},
        }),
        encoding="utf-8",
    )
    stub_dir = home / "bin"
    stub_dir.mkdir()
    stub = stub_dir / "omavpn"
    stub.write_text('#!/bin/sh\nprintf \'{"installed": false}\\n\'\n', encoding="utf-8")
    stub.chmod(0o755)
    return home


def _run_status(home: Path, root: Path | None) -> dict:
    env = _env(home, root)
    env["OMAVPN_CLI"] = str(home / "bin" / "omavpn")
    done = subprocess.run(
        [sys.executable, str(BYPASS_STATUS), "--json"],
        capture_output=True, text=True, timeout=60, env=env,
    )
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout.strip().splitlines()[-1])


def _assert_under(path: str | Path, root: Path) -> None:
    assert Path(path).is_relative_to(root), f"{path} вне песочницы {root}"


def test_bypass_status_sandbox_ignores_home_cache(tmp_path):
    """(а) OMAVPN_ROOT задан: маркер из «домашнего» кэша не читается."""
    home = _fake_home_with_marker(tmp_path)
    sandbox = tmp_path / "sandbox"
    sandbox.mkdir()

    data = _run_status(home, sandbox)

    raw = json.dumps(data, ensure_ascii=False)
    assert MARKER_VERSION not in raw, f"прочитан чужой кэш: {data.get('updates')}"
    assert data.get("updates") in ({}, None) or not data.get("updates")


def test_bypass_status_without_root_keeps_home_behaviour(tmp_path):
    """(б) OMAVPN_ROOT не задан: прежнее поведение — кэш из ``$HOME``."""
    home = _fake_home_with_marker(tmp_path)

    data = _run_status(home, None)

    assert data["updates"]["zapret"]["latest"] == MARKER_VERSION
    assert data["updates"]["tgwsproxy"]["latest"] == MARKER_VERSION


def test_bypass_status_constants_follow_sandbox(sandbox):
    """(в) Константы путей bypass-status начинаются с корня песочницы.

    Корень берём из фикстуры conftest: она уже выставила ``OMAVPN_ROOT`` на
    изолированный каталог, и подменять переменную внутри теста нельзя —
    финализатор фикстуры сверяет её значение.
    """
    module = _load(BYPASS_STATUS, "bypass_status_isolation_probe")

    assert module.HOME == os.path.abspath(str(sandbox))
    for name in ("TGWS_VERSION_FILE", "TGWS_REACH_CACHE", "RESCAN_REQUEST",
                 "HEALTH_LOCK", "ROUTE_AUDIT_LOCK"):
        _assert_under(getattr(module, name), sandbox)


def test_omavpn_constants_follow_sandbox(sandbox):
    """(г) bin/omavpn: HOME/SHARE/CONF/STATE/CACHE и конфиг tg-ws — под корнем."""
    module = _load(OMAVPN, "omavpn_cli_isolation_probe")

    assert module.HOME == sandbox
    for name in ("SHARE", "BIN", "CONF", "STATE", "CACHE", "SETTINGS",
                 "RUNTIME", "TGWS_CONFIG_FILE"):
        _assert_under(getattr(module, name), sandbox)
    for guard_file in module.GUARD_STATE_FILES:
        _assert_under(guard_file, sandbox)


def test_updater_constants_follow_sandbox(sandbox):
    """(г) bin/omavpn-updater: кэш, замок и цели установки — под корнем."""
    module = _load(UPDATER, "omavpn_updater_isolation_probe")

    assert module.HOME == os.path.abspath(str(sandbox))
    for name in ("CACHE_DIR", "CACHE_UPDATER", "CACHE_UPDATES", "ACTIONS_FILE",
                 "UPDATE_LOCK", "SHARE_BIN", "LOCAL_BIN", "PLUGIN_DIR"):
        _assert_under(getattr(module, name), sandbox)


def test_cli_constants_keep_home_without_root(tmp_path, monkeypatch):
    """Без OMAVPN_ROOT все три CLI считают пути от ``$HOME``, как раньше."""
    home = tmp_path / "home"
    home.mkdir()
    monkeypatch.setenv("HOME", str(home))
    for name in ("XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
                 "XDG_RUNTIME_DIR"):
        monkeypatch.delenv(name, raising=False)

    # OMAVPN_ROOT убираем руками и возвращаем до teardown: фикстура sandbox
    # проверяет эту переменную в своём финализаторе, и через monkeypatch её
    # удаление откатилось бы уже после проверки.
    saved_root = os.environ.pop("OMAVPN_ROOT", None)
    try:
        assert "OMAVPN_ROOT" not in os.environ
        bypass = _load(BYPASS_STATUS, "bypass_status_home_probe")
        omavpn = _load(OMAVPN, "omavpn_cli_home_probe")
        updater = _load(UPDATER, "omavpn_updater_home_probe")
    finally:
        if saved_root is not None:
            os.environ["OMAVPN_ROOT"] = saved_root

    assert bypass.HOME == str(home)
    assert omavpn.HOME == home
    assert updater.HOME == str(home)
    _assert_under(bypass.HEALTH_LOCK, home)
    _assert_under(omavpn.STATE, home)
    _assert_under(updater.CACHE_DIR, home)


def test_system_bin_follows_env_in_all_readers(sandbox):
    """SYSTEM_BIN одинаков у CLI, статуса, агента и CLI-обновлятора."""
    omavpn = _load(OMAVPN, "omavpn_cli_sysbin_env")
    updater_cli = _load(UPDATER, "omavpn_updater_sysbin_env")

    assert omavpn.SYSTEM_BIN == sandbox / "system-bin"
    assert updater_cli.SYSTEM_BIN == str(sandbox / "system-bin")
    from omavpn_core import updater as agent_updater

    assert agent_updater._system_bin() == sandbox / "system-bin"


def test_engine_path_is_isolated_and_user_first(sandbox):
    """Проверка версий ядра читает файлы песочницы: xray — user, sing-box — root."""
    updater_cli = _load(UPDATER, "omavpn_updater_engine_isolation")
    _assert_under(updater_cli.SHARE_BIN, sandbox)
    for binary in ("xray", "sing-box"):
        path = updater_cli._engine_path(binary)
        assert Path(path).is_relative_to(sandbox) or path.startswith(
            os.environ["OMAVPN_SYSTEM_BIN"]
        ), f"{binary}: {path} вне песочницы"

    # Файлов нет — xray называет пользовательский путь, sing-box fallback'ом
    # тоже уходит в пользовательский (системного файла в песочнице нет).
    assert updater_cli._engine_path("xray") == os.path.join(updater_cli.SHARE_BIN, "xray")
    assert updater_cli._engine_path("sing-box") == os.path.join(
        updater_cli.SHARE_BIN, "sing-box"
    )


def test_empty_system_bin_means_default_not_cwd(monkeypatch):
    """Пустой OMAVPN_SYSTEM_BIN — дефолт /usr/local/libexec/omavpn, не ''."""
    monkeypatch.setenv("OMAVPN_SYSTEM_BIN", "  ")
    omavpn = _load(OMAVPN, "omavpn_cli_sysbin_empty")
    status = _load(BYPASS_STATUS, "bypass_status_sysbin_empty")
    updater_cli = _load(UPDATER, "omavpn_updater_sysbin_empty")
    from omavpn_core import updater as agent_updater

    assert omavpn.SYSTEM_BIN == Path("/usr/local/libexec/omavpn")
    assert status.SYSTEM_BIN == "/usr/local/libexec/omavpn"
    assert updater_cli.SYSTEM_BIN == "/usr/local/libexec/omavpn"
    assert agent_updater._system_bin() == Path("/usr/local/libexec/omavpn")


def test_net_rebuild_prefers_user_cli_and_honours_sandbox():
    """Worker после сна запускает пользовательский CLI, а не root-копию."""
    text = (REPO_ROOT / "bin" / "omavpn-net-rebuild").read_text(encoding="utf-8")

    assert 'BASE="${OMAVPN_ROOT:-$HOME_DIR}"' in text
    assert 'SYS_BIN="${OMAVPN_SYSTEM_BIN:-/usr/local/libexec/omavpn}"' in text
    assert 'OMAVPN="$BASE/.local/bin/omavpn"' in text
    assert text.index('OMAVPN="$BASE/.local/bin/omavpn"') < text.index('$SYS_BIN/omavpn')
    assert 'SBLOG="$BASE/.local/state/omavpn/singbox.log"' in text
    assert 'SESSION="$BASE/.local/state/omavpn/liveness-session.json"' in text

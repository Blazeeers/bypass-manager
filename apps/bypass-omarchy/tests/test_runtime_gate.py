"""Гейт runtime в ``bin/omavpn-updater`` и выравнивание дедлайнов QML/CLI.

Проверяется поведение до подмены виджета: сверка SHA256 точного набора
модулей и двух CLI, отказ ``ok:false,manual:true`` без записи на диск и без
restart/enable. Всё на синтетических файлах и стабе бандла — сети, systemctl,
install.sh и живых каталогов нет.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import re
import shutil
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
UPDATER = REPO_ROOT / "bin" / "omavpn-updater"
CTL = REPO_ROOT / "bin" / "omavpnctl"
BACKEND_QML = REPO_ROOT / "shell-plugin" / "bypass-status" / "components" / "Backend.qml"

MODULES = {
    "a.py": b"VALUE = 1\n",
    "b.py": b"VALUE = 2\n",
}
BINS = {
    "omavpn-agent": b"#!/usr/bin/env python3\nprint('agent')\n",
    "omavpnctl": b"#!/usr/bin/env python3\nprint('ctl')\n",
}


def _load_module(path: Path, name: str):
    # Файлы без суффикса .py (bin/omavpnctl, bin/omavpn-updater) требуют явный loader.
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def updater(tmp_path, monkeypatch):
    """Скрипт как модуль с путями, переведёнными в tmp_path."""
    module = _load_module(UPDATER, "omavpn_updater_gate_probe")
    home = tmp_path / "home"
    monkeypatch.setattr(module, "HOME", str(home))
    monkeypatch.setattr(module, "LOCAL_BIN", str(home / ".local" / "bin"))
    monkeypatch.setattr(
        module, "PLUGIN_DIR",
        str(home / ".config" / "omarchy" / "plugins" / "io.github.blazeeers.omavpn"),
    )
    monkeypatch.setattr(module, "CACHE_DIR", str(home / ".cache" / "omavpn"))
    # UPDATE_LOCK вычисляется на импорте от HOME: без подмены замок смотрел бы
    # в настоящий /home/u и тесты получали бы «не запущено: ошибка открытия».
    monkeypatch.setattr(module, "UPDATE_LOCK",
                        str(home / ".cache" / "omavpn" / "update.lock"))
    monkeypatch.setattr(module, "log_action", lambda *a, **k: None)
    return module


def _write_bundle(root: Path, version: str, modules=MODULES, bins=BINS,
                  plugin: bool = True) -> Path:
    lib = root / "lib" / "omavpn_core"
    lib.mkdir(parents=True)
    for name, data in modules.items():
        (lib / name).write_bytes(data)
    bindir = root / "bin"
    bindir.mkdir()
    for name, data in bins.items():
        path = bindir / name
        path.write_bytes(data)
    (root / "manifest.json").write_text(
        json.dumps({"version": version, "entryPoints": {"barWidget": "PanelV4.qml"}}),
        encoding="utf-8",
    )
    if plugin:
        plugin_src = root / "shell-plugin" / "bypass-status"
        plugin_src.mkdir(parents=True)
        (plugin_src / "PanelV4.qml").write_text("import QtQuick\nItem {}\n", encoding="utf-8")
        (plugin_src / "manifest.json").write_text(
            json.dumps({"version": version, "entryPoints": {"barWidget": "PanelV4.qml"}}),
            encoding="utf-8",
        )
    return root


def _install_runtime(home: Path, version: str, modules=MODULES, bins=BINS) -> Path:
    lib = home / ".local" / "lib" / "omavpn_core"
    lib.mkdir(parents=True)
    for name, data in modules.items():
        (lib / name).write_bytes(data)
    bindir = home / ".local" / "bin"
    bindir.mkdir(parents=True)
    for name, data in bins.items():
        (bindir / name).write_bytes(data)
    plugin = home / ".config" / "omarchy" / "plugins" / "io.github.blazeeers.omavpn"
    plugin.mkdir(parents=True)
    (plugin / "manifest.json").write_text(json.dumps({"version": version}), encoding="utf-8")
    (plugin / "Panel.qml").write_text("// старый виджет\n", encoding="utf-8")
    return plugin


class _FakeBundle:
    """Стаб RepoBundle: корень — синтетическое дерево, без сети."""

    def __init__(self, root: Path):
        self.root = str(root)
        self.dir = ""
        self.keep = False

    def ensure(self) -> str:
        return ""

    def cleanup(self) -> None:
        pass


def _snapshot(path: Path) -> dict[str, bytes]:
    if not path.is_dir():
        return {}
    return {
        str(item.relative_to(path)): item.read_bytes()
        for item in sorted(path.rglob("*"))
        if item.is_file()
    }


# --- preflight --------------------------------------------------------------
def test_preflight_accepts_identical_runtime(updater, tmp_path):
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0")
    _install_runtime(tmp_path / "home", "4.0.0")

    result = updater._runtime_preflight(str(bundle))

    assert result["ok"] is True, result
    assert result["checked"] == "sha256"
    assert result["modules"] == len(MODULES)
    assert result["clis"] == 2
    assert "manual" not in result


def test_preflight_rejects_extra_module_even_with_equal_version(updater, tmp_path):
    extra = dict(MODULES)
    extra["c.py"] = b"VALUE = 3\n"
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0", modules=extra)
    _install_runtime(tmp_path / "home", "4.0.0")

    result = updater._runtime_preflight(str(bundle))

    assert result["ok"] is False
    assert result.get("manual") is True
    assert "набор модулей" in result["error"].lower()


def test_preflight_rejects_changed_module_content(updater, tmp_path):
    changed = dict(MODULES)
    changed["a.py"] = b"VALUE = 999\n"
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0", modules=changed)
    _install_runtime(tmp_path / "home", "4.0.0")

    result = updater._runtime_preflight(str(bundle))

    assert result["ok"] is False
    assert result.get("manual") is True
    assert "a.py" in result["error"]
    assert "отличается" in result["error"]
    # Сообщение объясняет, что делать: обновить всё одним install.sh.
    assert "install.sh" in result["error"]


def test_preflight_rejects_missing_cli_in_bundle(updater, tmp_path):
    bins = {name: data for name, data in BINS.items() if name != "omavpnctl"}
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0", bins=bins)
    _install_runtime(tmp_path / "home", "4.0.0")

    result = updater._runtime_preflight(str(bundle))

    assert result["ok"] is False
    assert result.get("manual") is True
    assert "bin/omavpnctl" in result["error"]


def test_preflight_rejects_absent_sources(updater, tmp_path):
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0")
    shutil.rmtree(bundle / "lib" / "omavpn_core")
    _install_runtime(tmp_path / "home", "4.0.0")

    result = updater._runtime_preflight(str(bundle))

    assert result["ok"] is False
    assert result.get("manual") is True
    assert "нет lib/omavpn_core" in result["error"]


def test_preflight_rejects_unreadable_installed_runtime(updater, tmp_path):
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0")
    # Установленного lib/omavpn_core нет вовсе — сверять не с чем.
    (tmp_path / "home" / ".local" / "bin").mkdir(parents=True)

    result = updater._runtime_preflight(str(bundle))

    assert result["ok"] is False
    assert result.get("manual") is True
    assert "не удалось прочитать набор модулей" in result["error"].lower()


# --- update_widget: отказ до замены ----------------------------------------
def test_refusal_keeps_plugin_and_runtime_untouched(updater, tmp_path, monkeypatch):
    changed = dict(MODULES)
    changed["a.py"] = b"VALUE = 999\n"
    bundle = _write_bundle(tmp_path / "bundle", "4.1.0", modules=changed)
    plugin = _install_runtime(tmp_path / "home", "4.0.0")
    before_plugin = _snapshot(plugin)
    before_runtime = _snapshot(tmp_path / "home" / ".local" / "lib" / "omavpn_core")
    calls: list[list[str]] = []
    monkeypatch.setattr(updater, "run", lambda cmd, **kw: (calls.append(list(cmd)) or (0, "")))

    result = updater.update_widget(_FakeBundle(bundle))

    assert result["ok"] is False
    assert result.get("manual") is True
    assert "a.py" in result["error"]
    assert _snapshot(plugin) == before_plugin, "каталог виджета изменён при отказе"
    assert _snapshot(tmp_path / "home" / ".local" / "lib" / "omavpn_core") == before_runtime
    assert calls == [], f"при отказе вызваны внешние команды: {calls}"
    assert "restart_required" not in result


def test_equal_version_matching_runtime_verifies_preflight(updater, tmp_path, monkeypatch):
    """Равные версии + совпадающий runtime: замены нет, preflight всё равно вызван.

    Контракт fix2: «уже последняя версия» — успех только после той же
    побайтовой сверки runtime, что и перед подменой виджета. Раньше на равной
    версии preflight не вызывался вовсе (старый тест это и закреплял).
    """
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0")
    plugin = _install_runtime(tmp_path / "home", "4.0.0")
    before_plugin = _snapshot(plugin)
    calls: list[list[str]] = []
    monkeypatch.setattr(updater, "run", lambda cmd, **kw: (calls.append(list(cmd)) or (0, "")))

    result = updater.update_widget(_FakeBundle(bundle))

    assert result["ok"] is True, result
    assert result["updated"] is False
    assert "runtime сверен" in result["message"]
    assert result["runtime"]["checked"] == "sha256"
    assert result["runtime"]["modules"] == len(MODULES)
    assert _snapshot(plugin) == before_plugin, "файлы виджета не трогаются"
    assert calls == [], "внешних команд быть не должно"


def test_equal_version_changed_runtime_is_refused(updater, tmp_path, monkeypatch):
    """Старый контракт отменён: равная версия при разошедшемся runtime — отказ.

    До fix2 на равной версии возвращалось ok:true «уже последняя версия» без
    сверки, и расхождение runtime (локальная сборка, частичная установка)
    оставалось незамеченным. Теперь это ok:false, manual:true, без записи.
    Тест переписан под новый контракт; падение старого варианта не маскируется.
    """
    changed = dict(MODULES)
    changed["a.py"] = b"VALUE = 999\n"
    bundle = _write_bundle(tmp_path / "bundle", "4.0.0", modules=changed)
    plugin = _install_runtime(tmp_path / "home", "4.0.0")
    before_plugin = _snapshot(plugin)
    calls: list[list[str]] = []
    monkeypatch.setattr(updater, "run", lambda cmd, **kw: (calls.append(list(cmd)) or (0, "")))

    result = updater.update_widget(_FakeBundle(bundle))

    assert result["ok"] is False, result
    assert result["manual"] is True
    assert "Содержимое runtime-модуля a.py" in result["error"]
    assert result["version"] == "4.0.0"
    assert _snapshot(plugin) == before_plugin, "виджет не изменён"
    assert calls == [], "при отказе внешние команды не запускаются"


def test_matching_runtime_updates_widget(updater, tmp_path):
    bundle = _write_bundle(tmp_path / "bundle", "4.1.0")
    plugin = _install_runtime(tmp_path / "home", "4.0.0")

    result = updater.update_widget(_FakeBundle(bundle))

    assert result["ok"] is True, result
    assert result["updated"] is True
    assert result["restart_required"] is True
    assert result["runtime"]["checked"] == "sha256"
    assert (plugin / "PanelV4.qml").is_file(), "виджет не скопирован"
    stored = json.loads((plugin / "manifest.json").read_text(encoding="utf-8"))
    assert stored["version"] == "4.1.0"
    # Runtime только сверяется, а не подменяется.
    assert (tmp_path / "home" / ".local" / "lib" / "omavpn_core" / "a.py").read_bytes() == MODULES["a.py"]


# --- код выхода -------------------------------------------------------------
def test_refusal_exits_one_and_marks_manual(updater, tmp_path, monkeypatch, capsys):
    changed = dict(MODULES)
    changed["b.py"] = b"VALUE = 999\n"
    bundle = _write_bundle(tmp_path / "bundle", "4.1.0", modules=changed)
    _install_runtime(tmp_path / "home", "4.0.0")
    monkeypatch.setattr(updater, "RepoBundle", lambda: _FakeBundle(bundle))
    monkeypatch.setattr(updater, "run", lambda cmd, **kw: (_ for _ in ()).throw(
        AssertionError(f"внешняя команда при отказе: {cmd}")))

    code = updater.main(["--update-json", "--only", "widget"])
    stdout = capsys.readouterr().out

    assert code == 1, stdout
    payload = json.loads(stdout.strip().splitlines()[-1])
    assert payload["ok"] is False
    assert payload.get("manual") is True
    assert payload["detail"]["widget"]["manual"] is True
    assert payload["restart_required"] is False


# --- выравнивание дедлайнов QML ↔ CLI --------------------------------------
def _qml_timeouts() -> dict[str, float]:
    text = BACKEND_QML.read_text(encoding="utf-8")
    start = text.index("function _timeoutFor")
    end = text.index("\n  }", start)
    body = text[start:end]
    mapping: dict[str, float] = {}
    for condition, millis in re.findall(
        r"if \((.*?)\)\s*\n?\s*return (\d+)", body, re.S
    ):
        for name in re.findall(r'"([a-z][a-z._]*)"', condition):
            mapping[name] = int(millis) / 1000.0
    return mapping


def test_panel_and_cli_timeouts_agree(updater):
    """Долгие методы имеют один дедлайн в панели и в CLI."""
    qml = _qml_timeouts()
    ctl = _load_module(CTL, "omavpn_ctl_gate_probe")._METHOD_TIMEOUTS

    # Каждый метод CLI, для которого панель задаёт свой дедлайн, совпадает.
    mismatched = {
        name: (seconds, qml[name])
        for name, seconds in ctl.items()
        if name in qml and qml[name] != seconds
    }
    assert not mismatched, mismatched

    # Всё, что панель держит дольше базовых 10 с, CLI тоже должно знать.
    missing = sorted(
        name for name, seconds in qml.items() if seconds > 10 and name not in ctl
    )
    assert not missing, f"CLI оборвёт на 10 с: {missing}"

    for name in ("route.audit_apply", "refilter.update"):
        assert ctl[name] == 320.0, (name, ctl[name])
        assert qml[name] == 320.0, (name, qml[name])

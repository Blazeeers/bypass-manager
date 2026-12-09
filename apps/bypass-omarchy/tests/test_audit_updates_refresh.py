"""Независимый аудит: «после установки панель всё ещё предлагает обновление».

Ветка ``fix/updates-refresh`` добавляет три механизма:

* ``updater.cached`` сверяет ``installed`` с ``<state>/versions.json``;
* ``supervisor.publish_updates`` пишет свежую секцию в снапшот и шлёт
  state-событие сразу после установки;
* ``Api.snapshot`` накладывает свежую секцию поверх снапшота.

Тесты проверяют контракт (вход → выход), а не внутренние имена: кэш с диска,
ответ ``updates.*``, ``state.json`` и события. Живые службы и сеть не нужны.
"""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import socketserver
import subprocess
import tempfile
import threading

import pytest

from omavpn_core import paths, state as state_mod, updater
from omavpn_core.api import Api
from omavpn_core.events import EventBus
from omavpn_core.supervisor import Supervisor

CHECKED = 1_796_500_000.0
XRAY_URL = "https://example.invalid/Xray-linux-64.zip"
XRAY_SHA = "a" * 64
ZAPRET_URL = "https://example.invalid/zapret2-v1.0.8.tar.gz"
ZAPRET_SHA = "b" * 64


def _state_file(root: Path, name: str) -> Path:
    return paths.ensure_dir(paths.state_dir(root)) / name


def _seed_cache(
    root: Path,
    *,
    outdated: list[str],
    components: dict[str, dict],
    program: dict | None = None,
) -> None:
    payload = {
        "checked": CHECKED,
        "outdated": outdated,
        "components": components,
        "error": "",
    }
    if program is not None:
        payload["program"] = program
    _state_file(root, "updates.json").write_text(
        json.dumps(payload, ensure_ascii=False), encoding="utf-8"
    )


def _write_versions(root: Path, data: dict) -> None:
    _state_file(root, "versions.json").write_text(
        json.dumps(data, ensure_ascii=False), encoding="utf-8"
    )


# --- сценарий 1: кэш честен сразу после установки ---------------------------


def test_cache_drops_installed_but_keeps_really_outdated(sandbox):
    """program и xray установлены — с обновления снимаются, zapret остаётся."""
    _seed_cache(
        sandbox,
        outdated=["program", "xray-core", "zapret"],
        components={
            "xray-core": {
                "installed": "26.3.27", "latest": "v26.11.9",
                "outdated": True, "update": True,
                "url": XRAY_URL, "sha256": XRAY_SHA,
            },
            "zapret": {
                "installed": "1.0.0", "latest": "v1.0.8",
                "outdated": True, "update": True,
                "url": ZAPRET_URL, "sha256": ZAPRET_SHA,
            },
        },
        program={
            "installed": "4.0.10", "latest": "v4.0.11",
            "outdated": True, "update": True,
        },
    )
    _write_versions(sandbox, {
        "program": "4.0.11",
        "xray-core": "26.11.9",
        "sing-box": "1.14.1",
        "tgws": "",
        "zapret": "1.0.0",  # всё ещё старый пакет
    })

    result = Api(root=sandbox).call("updates.get")

    assert result["outdated"] == ["zapret"], result["outdated"]
    # Установленная версия берётся из снимка, latest не теряется.
    assert result["program"]["installed"] == "4.0.11"
    assert result["program"]["latest"] == "v4.0.11"
    assert result["program"]["outdated"] is False
    assert result["components"]["xray-core"]["installed"] == "26.11.9"
    assert result["components"]["xray-core"]["outdated"] is False
    # Адреса и хеши чужих компонентов не пострадали.
    assert result["components"]["xray-core"]["url"] == XRAY_URL
    assert result["components"]["xray-core"]["sha256"] == XRAY_SHA
    assert result["components"]["zapret"]["url"] == ZAPRET_URL
    assert result["components"]["zapret"]["sha256"] == ZAPRET_SHA
    # Реально устаревший компонент остаётся в списке и с прежней версией.
    assert result["components"]["zapret"]["installed"] == "1.0.0"
    assert result["components"]["zapret"]["outdated"] is True
    # Отметка времени и отсутствие ошибки не переписаны сверкой.
    assert result["checked"] == CHECKED
    assert result["error"] == ""

    # Тот же ответ у прямого чтения кэша (его использует снапшот и QML).
    direct = updater.cached(sandbox)
    assert direct["outdated"] == ["zapret"]
    assert direct["program"]["installed"] == "4.0.11"


def test_cache_drops_xray_when_only_xray_is_installed(sandbox):
    """Изолированный кейс xray: одна причина падения на тест."""
    _seed_cache(
        sandbox,
        outdated=["xray-core"],
        components={
            "xray-core": {
                "installed": "26.3.27", "latest": "v26.11.9",
                "outdated": True, "update": True,
                "url": XRAY_URL, "sha256": XRAY_SHA,
            },
        },
        program={"installed": "4.0.11", "latest": "v4.0.11", "outdated": False},
    )
    _write_versions(sandbox, {"xray-core": "26.11.9"})

    result = updater.cached(sandbox)

    assert result["components"]["xray-core"]["installed"] == "26.11.9"
    assert result["components"]["xray-core"]["outdated"] is False
    assert result["components"]["xray-core"]["update"] is False
    assert result["outdated"] == []


def test_legacy_xray_key_in_versions_snapshot_is_understood(sandbox):
    """Старый снимок пишет ``xray`` — сверка обязана его увидеть."""
    _seed_cache(
        sandbox,
        outdated=["xray-core"],
        components={
            "xray-core": {
                "installed": "26.3.27", "latest": "v26.11.9",
                "outdated": True, "update": True,
            },
        },
    )
    _write_versions(sandbox, {"xray": "26.11.9"})

    result = updater.cached(sandbox)

    assert result["components"]["xray-core"]["installed"] == "26.11.9"
    assert result["outdated"] == []


# --- сценарий 2: установка через API публикует свежий снапшот -------------


def test_update_component_publishes_state_without_supervisor_tick(sandbox):
    """xray установлен: ответ, state.json, событие и snapshot — без xray."""
    artifact = b"xray-artifact-bytes"
    digest = hashlib.sha256(artifact).hexdigest()
    _seed_cache(
        sandbox,
        outdated=["xray-core", "zapret"],
        components={
            "xray-core": {
                "installed": "26.3.27", "latest": "v26.11.9",
                "outdated": True, "update": True,
                "url": XRAY_URL, "sha256": digest,
            },
            "zapret": {
                "installed": "1.0.0", "latest": "v1.0.8",
                "outdated": True, "update": True,
                "url": ZAPRET_URL, "sha256": ZAPRET_SHA,
            },
        },
        program={"installed": "4.0.11", "latest": "v4.0.11", "outdated": False},
    )

    def downloader(url, dest):
        path = Path(dest)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(artifact)
        return path

    def installer(name, path, root):
        # Так делает делегированный install.sh: фиксирует фактическую версию.
        _write_versions(Path(root), {"xray-core": "26.11.9"})
        return {"ok": True}

    bus = EventBus()
    events: list[dict] = []
    bus.subscribe(callback=events.append)
    supervisor = Supervisor(
        root=sandbox, bus=bus, status_enabled=False, health_enabled=False,
        traffic_enabled=False, liveness_enabled=False,
        collector=lambda *args, **kwargs: {},
    )
    api = Api(
        root=sandbox, bus=bus, supervisor=supervisor,
        installer=installer, downloader=downloader,
        verify=lambda *args, **kwargs: {"ok": True},
    )

    result = api.call("updates.update_component", {"name": "xray-core"})

    assert result["ok"] is True, result
    assert result["updated"] == ["xray-core"], result

    snapshot = state_mod.load_state(sandbox)
    section = snapshot["updates"]
    assert section["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in section["outdated"]
    # Не тронутый установкой zapret остался в списке.
    assert "zapret" in section["outdated"]

    published = [event for event in events if event.get("type") == "state"]
    assert published, f"state-событие не отправлено: {events!r}"
    assert published[-1]["state"]["updates"]["components"]["xray-core"]["outdated"] is False

    # Панель, открытая после установки, тоже видит свежую секцию.
    assert api.snapshot()["updates"]["outdated"] == ["zapret"]
    # И новый экземпляр API без supervisor: источник — диск, а не тик.
    fresh_api = Api(root=sandbox)
    assert fresh_api.snapshot()["updates"]["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in fresh_api.call("status.snapshot")["updates"]["outdated"]


# --- сценарий 3: program через делегированный install.sh -------------------


def test_delegated_program_install_refreshes_cache(sandbox, monkeypatch):
    """Установленная раскладка: CLI обновляет program — кэш честен без тика.

    В checkout рядом с пакетом есть ``install.sh``, и настоящая ветка
    делегирования (``_program_from_installed_copy``) недостижима. Поэтому
    корень проекта подменяется пустым каталогом (как ``~/.local/lib``
    установленной копии), а в песочнице лежит настоящий ``omavpn-updater``:
    агент должен разобрать его JSON и записать версию в ``versions.json``.
    """
    _seed_cache(
        sandbox,
        outdated=["program"],
        components={},
        program={
            "installed": "4.0.10", "latest": "v4.0.11",
            "outdated": True, "update": True,
        },
    )
    versions = _state_file(sandbox, "versions.json")
    cli = sandbox / ".local" / "bin" / "omavpn-updater"
    cli.parent.mkdir(parents=True, exist_ok=True)
    # Снимок версий пишет установщик; CLI сообщает, что установка прошла.
    cli.write_text(
        "#!/bin/sh\n"
        f"cat > {shlex.quote(str(versions))} <<'JSON'\n"
        '{"program": "4.0.11"}\n'
        "JSON\n"
        'printf \'%s\\n\' \'{"ok":true,"updated":true,"version":"4.0.11"}\'\n',
        encoding="utf-8",
    )
    cli.chmod(0o755)
    installed_prefix = sandbox / "prefix"
    installed_prefix.mkdir()
    monkeypatch.setattr(updater, "_project_root", lambda: installed_prefix)

    api = Api(root=sandbox)  # installer=None → ветка делегирования

    result = api.call("updates.update_component", {"name": "program"})

    assert result["ok"] is True, result
    assert result["updated"] == ["program"], result
    assert result["failed"] == [], result
    assert json.loads(versions.read_text(encoding="utf-8")) == {"program": "4.0.11"}
    cached = updater.cached(sandbox)
    assert cached["program"]["installed"] == "4.0.11"
    assert cached["program"]["latest"] == "v4.0.11"
    assert cached["program"]["outdated"] is False
    assert cached["outdated"] == []
    assert api.snapshot()["updates"]["program"]["outdated"] is False


# --- сценарий 5: сравнение установленной и последней версии -----------------


def test_newer_installed_version_is_not_offered_as_outdated(sandbox):
    """4.0.12 при latest v4.0.11: флаг снят, откат на старую версию не предложен."""
    _seed_cache(
        sandbox,
        outdated=["program"],
        components={},
        program={
            "installed": "4.0.10", "latest": "v4.0.11",
            "outdated": True, "update": True,
        },
    )
    _write_versions(sandbox, {"program": "4.0.12"})

    result = updater.cached(sandbox)

    assert result["program"]["installed"] == "4.0.12"
    # latest — то, что нашла проверка: подменять его установленным нельзя.
    assert result["program"]["latest"] == "v4.0.11"
    assert result["program"]["outdated"] is False
    assert result["program"]["update"] is False
    assert result["outdated"] == []


def test_xray_version_with_leading_zero_is_current(sandbox):
    """26.11.09 и v26.11.9 — одна версия, а не повод обновляться."""
    _seed_cache(
        sandbox,
        outdated=["xray-core"],
        components={
            "xray-core": {
                "installed": "26.3.27", "latest": "v26.11.9",
                "outdated": True, "update": True,
            },
        },
    )
    _write_versions(sandbox, {"xray-core": "26.11.09"})

    result = updater.cached(sandbox)

    assert result["components"]["xray-core"]["installed"] == "26.11.09"
    assert result["components"]["xray-core"]["latest"] == "v26.11.9"
    assert result["components"]["xray-core"]["outdated"] is False
    assert result["outdated"] == []


def test_truly_older_version_stays_outdated(sandbox):
    """4.0.10 при latest v4.0.11 — обновление остаётся предложенным."""
    _seed_cache(
        sandbox,
        outdated=["program"],
        components={},
        program={
            "installed": "4.0.10", "latest": "v4.0.11",
            "outdated": True, "update": True,
        },
    )
    _write_versions(sandbox, {"program": "4.0.10"})

    result = updater.cached(sandbox)

    assert result["program"]["installed"] == "4.0.10"
    assert result["program"]["outdated"] is True
    assert result["program"]["update"] is True
    assert result["outdated"] == ["program"]


def test_unparseable_installed_version_keeps_previous_flags(sandbox):
    """Неразбираемая версия — не «актуально»: флаги и latest не переписаны."""
    _seed_cache(
        sandbox,
        outdated=["program"],
        components={},
        program={
            "installed": "4.0.10", "latest": "v4.0.11",
            "outdated": True, "update": True,
        },
    )
    _write_versions(sandbox, {"program": "custom-build"})

    result = updater.cached(sandbox)

    assert result["program"]["installed"] == "custom-build"
    assert result["program"]["latest"] == "v4.0.11"
    assert result["program"]["outdated"] is True
    assert result["outdated"] == ["program"]


def test_unparseable_but_equal_versions_are_considered_current(sandbox):
    """Прежнее поведение для не-чисел: точное совпадение текста — актуально."""
    _seed_cache(
        sandbox,
        outdated=["program"],
        components={},
        program={
            "installed": "4.0.10", "latest": "nightly-build",
            "outdated": True, "update": True,
        },
    )
    _write_versions(sandbox, {"program": "nightly-build"})

    result = updater.cached(sandbox)

    assert result["program"]["installed"] == "nightly-build"
    assert result["program"]["outdated"] is False
    assert result["outdated"] == []

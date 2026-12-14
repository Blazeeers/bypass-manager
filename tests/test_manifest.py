"""Валидатор манифеста: структура, формат sha256, правила §5.2.

Сеть не используется; реальный манифест проверяется как файл репозитория.
"""

from __future__ import annotations

import copy
import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))

from validate_manifest import load_manifest, validate  # noqa: E402

# Аудит d5d0ed4, Q03: манифест — часть пакета ядра.
REAL_MANIFEST = ROOT / "src" / "bypass_manager" / "manifest" / "components.json"


def minimal_manifest() -> dict:
    return {
        "schema_version": 1,
        "components": {
            "xray": {
                "repo": "XTLS/Xray-core",
                "pinned": "26.3.27",
                "assets": {
                    "linux/amd64": {
                        "file": "Xray-linux-64.zip",
                        "sha256": "a" * 64,
                    },
                },
            },
        },
    }


class TestRealManifest:
    def test_real_manifest_valid(self) -> None:
        errors, _todos = validate(load_manifest(REAL_MANIFEST))
        assert errors == []

    def test_real_manifest_has_no_forbidden_pins(self) -> None:
        manifest = load_manifest(REAL_MANIFEST)
        for name, component in manifest["components"].items():
            pinned = str(component.get("pinned") or "")
            assert pinned not in ("latest", "latest-checked"), name


def test_minimal_valid() -> None:
    errors, todos = validate(minimal_manifest())
    assert errors == []
    assert todos == []


def test_missing_components() -> None:
    manifest = {"schema_version": 1}
    errors, _ = validate(manifest)
    assert any("components" in e for e in errors)


def test_bad_schema_version() -> None:
    manifest = minimal_manifest()
    manifest["schema_version"] = 0
    errors, _ = validate(manifest)
    assert any("schema_version" in e for e in errors)


def test_bad_sha256_format() -> None:
    manifest = minimal_manifest()
    manifest["components"]["xray"]["assets"]["linux/amd64"]["sha256"] = \
        "ABCDEF" + "0" * 58
    errors, _ = validate(manifest)
    assert any("sha256" in e for e in errors)


def test_todo_sha_is_checklist_not_error() -> None:
    manifest = minimal_manifest()
    manifest["components"]["xray"]["assets"]["linux/amd64"]["sha256"] = "TODO"
    errors, todos = validate(manifest)
    assert errors == []
    assert any("TODO" in t for t in todos)


def test_latest_pinned_forbidden() -> None:
    manifest = minimal_manifest()
    manifest["components"]["xray"]["pinned"] = "latest-checked"
    errors, _ = validate(manifest)
    assert any("latest-checked" in e for e in errors)


def test_unsafe_file_name_assets_form() -> None:
    # Ревью-проход 09.12.2026: подменённый манифест не должен уводить
    # запись за целевой каталог («../evil»).
    manifest = minimal_manifest()
    manifest["components"]["xray"]["assets"]["linux/amd64"]["file"] = \
        "../evil"
    errors, _ = validate(manifest)
    assert any("небезопасное имя" in e for e in errors)


def test_unsafe_file_name_file_form() -> None:
    manifest = minimal_manifest()
    manifest["components"]["evil"] = {
        "repo": "a/b", "pinned": "1.0", "file": ".hidden"}
    errors, _ = validate(manifest)
    assert any("небезопасное имя" in e for e in errors)


def test_safe_file_names_accepted() -> None:
    manifest = minimal_manifest()
    manifest["components"]["xray"]["assets"]["linux/amd64"]["file"] = \
        "Xray-linux-64.zip"
    errors, _ = validate(manifest)
    assert not any("небезопасное имя" in e for e in errors)


def test_missing_pinned_is_error_not_silent_pass() -> None:
    # Аудит 09.12.2026: без pinned компонент формы assets/file проходил
    # валидацию молча — это ошибка.
    manifest = minimal_manifest()
    del manifest["components"]["xray"]["pinned"]
    errors, _ = validate(manifest)
    assert any("нет pinned" in e for e in errors)


def test_unknown_component_form() -> None:
    manifest = minimal_manifest()
    manifest["components"]["weird"] = {"repo": "a/b", "pinned": "1.0"}
    errors, _ = validate(manifest)
    assert any("неизвестная форма" in e for e in errors)


def test_bad_asset_key() -> None:
    manifest = minimal_manifest()
    manifest["components"]["xray"]["assets"]["linux"] = \
        manifest["components"]["xray"]["assets"].pop("linux/amd64")
    errors, _ = validate(manifest)
    assert any("os/arch" in e for e in errors)


def test_platform_form_zapret_like() -> None:
    manifest = minimal_manifest()
    manifest["components"]["zapret"] = {
        "windows": {"repo": "a/b", "pinned": "TODO"},
        "linux": {"repo": "c/d", "mode": "manual", "pinned": "1.0"},
    }
    errors, todos = validate(manifest)
    assert errors == []
    assert any("zapret.windows" in t for t in todos)


def test_broken_json_file(tmp_path: Path) -> None:
    path = tmp_path / "components.json"
    path.write_text("{битый json", encoding="utf-8")
    with pytest.raises(ValueError):
        load_manifest(path)


def test_manifest_roundtrip_is_stable() -> None:
    # JSON-файл читается и пишется stdlib без потерь (формат выбран именно
    # ради этого — PLAN.md §5.1).
    manifest = load_manifest(REAL_MANIFEST)
    assert json.loads(json.dumps(manifest, ensure_ascii=False)) == manifest
    assert copy.deepcopy(manifest) == manifest

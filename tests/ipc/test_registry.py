"""Тесты реестра методов: валидация параметров, зеркало, обработчики (§4.1)."""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from bypass_manager.daemon import registry
from bypass_manager.daemon.errors import IpcError

ROOT = Path(__file__).resolve().parents[2]
REGISTRY_JSON = ROOT / "contracts" / "ipc" / "v1" / "registry.json"


class TestValidateParams:
    def test_required_present(self) -> None:
        registry.validate_params("core.hello", {
            "client": "c", "client_version": "1", "api_versions": [1],
            "required": [], "channel": "commands"})

    def test_missing_required(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            registry.validate_params("core.hello", {"client": "c"})
        assert exc_info.value.kind == "INVALID_PARAMS"

    def test_unknown_field_rejected(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            registry.validate_params("state.get", {"extra": 1})
        assert exc_info.value.kind == "INVALID_PARAMS"

    def test_enum_membership(self) -> None:
        with pytest.raises(IpcError):
            registry.validate_params("core.hello", {
                "client": "c", "client_version": "1", "api_versions": [1],
                "required": [], "channel": "wrong"})

    def test_type_mismatch(self) -> None:
        with pytest.raises(IpcError):
            registry.validate_params("jobs.get", {"job_id": 123})

    def test_bool_not_integer(self) -> None:
        with pytest.raises(IpcError):
            registry.validate_params("jobs.list", {"limit": True})

    def test_unknown_method(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            registry.validate_params("no.such", {})
        assert exc_info.value.kind == "METHOD_NOT_FOUND"


class TestRegistryConsistency:
    def test_every_method_has_validator_fields(self) -> None:
        for name, spec in registry.REGISTRY.items():
            for field in ("service", "family", "min_api", "capability",
                          "op_type", "channels", "resources", "params",
                          "errors", "masking"):
                assert field in spec, f"{name}: нет поля {field}"

    def test_error_kinds_are_known(self) -> None:
        from bypass_manager.daemon import protocol
        for name, spec in registry.REGISTRY.items():
            for kind in spec["errors"]:
                assert kind in protocol.ERROR_CODES, \
                    f"{name}: неизвестный kind ошибки {kind}"

    def test_channels_are_valid(self) -> None:
        from bypass_manager.daemon import protocol
        for name, spec in registry.REGISTRY.items():
            for channel in spec["channels"]:
                assert channel in protocol.CHANNELS, \
                    f"{name}: неизвестный канал {channel}"


class TestRegistryMirror:
    def test_registry_json_matches_python(self) -> None:
        """Зеркало registry.json не должно расходиться с Python-реестром."""
        assert REGISTRY_JSON.exists(), "запустите tools/gen_ipc_registry.py"
        doc = json.loads(REGISTRY_JSON.read_text(encoding="utf-8"))
        assert doc["api_version"] == 1
        assert set(doc["methods"]) == set(registry.REGISTRY)
        for name, spec in registry.REGISTRY.items():
            mirror = doc["methods"][name]
            assert mirror["service"] == spec["service"], name
            assert mirror["op_type"] == spec["op_type"], name
            assert set(mirror["params"]) == set(spec["params"]), name
            assert mirror["errors"] == list(spec["errors"]), name


class TestHandlerConsistency:
    def test_daemon_handlers_match_core_registry(self) -> None:
        from bypass_manager.daemon import handlers
        problems = registry.check_handlers(
            handlers.daemon_handler_names(), service="core")
        assert problems == [], "\n".join(problems)

    def test_updater_methods_exist(self) -> None:
        updater_methods = registry.all_methods("updater")
        assert "updater.install" in updater_methods
        assert "updater.rollback" in updater_methods

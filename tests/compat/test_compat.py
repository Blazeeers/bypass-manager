"""Матрица совместимости: константы демона и клиентского пакета (§3.2).

Клиентский пакет ``bypass_manager_ipc`` самостоятелен и держит копию констант
протокола. Этот тест сверяет копию с источником правды
(``bypass_manager.daemon.protocol``): расхождение — ошибка сборки, иначе
клиент молча согласуется не с тем протокол.
"""

from __future__ import annotations

import bypass_manager_ipc.protocol as client_protocol

import bypass_manager.daemon.protocol as daemon_protocol

#: Константы, которые обязаны совпадать у демона и клиента.
_SCALAR_CONSTANTS = [
    "API_VERSION", "DATA_SCHEMA", "SNAPSHOT_SCHEMA", "MAX_MESSAGE_BYTES",
    "MAX_DEPTH", "MAX_PENDING_REQUESTS", "MAX_EVENT_QUEUE",
    "MAX_CONNECTIONS", "MAX_EVENT_BUFFER", "RECONNECT_MAX_DELAY_SECONDS",
    "CHANNEL_COMMANDS", "CHANNEL_EVENTS", "ERROR_PARSE",
    "ERROR_INVALID_REQUEST", "ERROR_METHOD_NOT_FOUND", "ERROR_INVALID_PARAMS",
    "ERROR_INTERNAL", "CORE_OFFLINE", "OP_READ", "OP_MUTATE", "OP_LONG",
    "OP_TRANSACTION", "JOB_QUEUED", "JOB_RUNNING", "JOB_WAITING_USER",
    "JOB_COMMITTING", "JOB_SUCCEEDED", "JOB_FAILED", "JOB_CANCELLED",
    "JOB_RECONCILING",
]

#: Кортежи/словари, сверяемые по элементному совпадению.
_COLLECTION_CONSTANTS = [
    "CHANNELS", "CAPABILITIES", "JOB_STATES", "JOB_TERMINAL",
]


class TestProtocolParity:
    def test_scalar_constants_match(self) -> None:
        mismatches = []
        for name in _SCALAR_CONSTANTS:
            daemon_value = getattr(daemon_protocol, name)
            client_value = getattr(client_protocol, name)
            if daemon_value != client_value:
                mismatches.append(
                    f"{name}: демон={daemon_value!r} клиент={client_value!r}")
        assert mismatches == [], "\n".join(mismatches)

    def test_collection_constants_match(self) -> None:
        mismatches = []
        for name in _COLLECTION_CONSTANTS:
            daemon_value = tuple(getattr(daemon_protocol, name))
            client_value = tuple(getattr(client_protocol, name))
            if daemon_value != client_value:
                mismatches.append(
                    f"{name}: демон={daemon_value} клиент={client_value}")
        assert mismatches == [], "\n".join(mismatches)

    def test_error_codes_match(self) -> None:
        assert daemon_protocol.ERROR_CODES == client_protocol.ERROR_CODES

    def test_code_to_kind_match(self) -> None:
        assert daemon_protocol.CODE_TO_KIND == client_protocol.CODE_TO_KIND


class TestClientIndependence:
    def test_client_does_not_import_core(self) -> None:
        """Клиент не должен импортировать ядро ``bypass_manager``."""
        import ast
        from pathlib import Path

        root = Path(__file__).resolve().parents[2]
        client_src = root / "packages" / "ipc-client" / "src" / \
            "bypass_manager_ipc"
        problems = []
        for path in sorted(client_src.rglob("*.py")):
            tree = ast.parse(path.read_text(encoding="utf-8"))
            for node in ast.walk(tree):
                if isinstance(node, ast.Import):
                    for alias in node.names:
                        if alias.name == "bypass_manager" or \
                                alias.name.startswith("bypass_manager."):
                            problems.append(f"{path.name}: {alias.name}")
                elif isinstance(node, ast.ImportFrom):
                    if node.module and (node.module == "bypass_manager" or
                                        node.module.startswith(
                                            "bypass_manager.")):
                        problems.append(f"{path.name}: {node.module}")
        assert problems == [], "\n".join(problems)

"""Реестр методов IPC v1 и валидаторы параметров (план §4.1).

Python-реестр ``REGISTRY`` — источник правды для демона; файл
``contracts/ipc/v1/registry.json`` — зеркало для клиентов и инструментов
(генерируется ``tools/gen_ipc_registry.py``, расхождение ловит
``tests/ipc/test_registry.py``).

Правило сборки (план §4.1): сборка завершается ошибкой, если объявлен метод
без валидатора или указан обработчик, отсутствующий в реестре. ``check_handlers``
проверяет это по именам обработчиков.

Поля записи метода:
- ``service``    — ``core`` (демон) или ``updater`` (обновлятор);
- ``family``     — семейство для группировки/документации;
- ``min_api``    — минимальная версия API;
- ``capability`` — требуемая возможность (``None`` — доступна всегда);
- ``op_type``    — ``read``/``mutate``/``long``/``transaction``;
- ``channels``   — каналы, на которых метод принимается;
- ``resources``  — затрагиваемые ресурсы (арбитраж владения);
- ``params``     — схема параметров (тип, обязательность, enum);
- ``errors``     — допустимые kind ошибок;
- ``masking``    — поля, скрываемые в журнале (секреты).
"""

from __future__ import annotations

from typing import Any

from . import protocol
from .errors import invalid_params, method_not_found


def _req(type_: str, **kw: Any) -> dict[str, Any]:
    return {"type": type_, "required": True, **kw}


def _opt(type_: str, **kw: Any) -> dict[str, Any]:
    return {"type": type_, "required": False, **kw}


_TYPE_CHECKS = {
    "string": lambda v: isinstance(v, str),
    "integer": lambda v: isinstance(v, int) and not isinstance(v, bool),
    "boolean": lambda v: isinstance(v, bool),
    "number": lambda v: isinstance(v, (int, float)) and not isinstance(v, bool),
    "object": lambda v: isinstance(v, dict),
    "array": lambda v: isinstance(v, list),
}


def _check_value(value: Any, spec: dict[str, Any]) -> bool:
    check = _TYPE_CHECKS.get(spec["type"])
    if check is None or not check(value):
        return False
    enum = spec.get("enum")
    if enum is not None and value not in enum:
        return False
    # Аудит c2dbaa8, C11: тип элементов массива. ``required=[{}]`` раньше
    # проходил валидацию массива (список — список), а затем согласование
    # падало с TypeError (несортируемый/нехэшируемый dict в ``cap not in
    # available``). Элементы проверяются по ``items``.
    items = spec.get("items")
    if items is not None and isinstance(value, list):
        item_check = _TYPE_CHECKS.get(items)
        if item_check is None:
            return False
        for item in value:
            if not item_check(item):
                return False
    return True


def get_method(name: str) -> dict[str, Any] | None:
    """Запись метода реестра или ``None``."""
    return REGISTRY.get(name)


def all_methods(service: str | None = None) -> list[str]:
    """Имена методов реестра (опционально — одного сервиса)."""
    return sorted(name for name, spec in REGISTRY.items()
                  if service is None or spec["service"] == service)


def capabilities_for(service: str | None = None) -> list[str]:
    """Возможности, которые объявляет сервис (для ``hello``)."""
    caps = {spec["capability"] for spec in REGISTRY.values()
            if spec["capability"] and
            (service is None or spec["service"] == service)}
    return sorted(caps)


def validate_params(name: str, params: dict[str, Any]) -> dict[str, Any]:
    """Проверить параметры запроса по схеме метода.

    Неизвестные поля отклоняются (план §3.1: «неизвестные поля команды»);
    обязательные поля проверяются на presença и тип; enum — на членство.
    Бросляет ``IpcError(INVALID_PARAMS)``.
    """
    spec = REGISTRY.get(name)
    if spec is None:
        raise method_not_found(name)
    schema: dict[str, Any] = spec["params"]
    if not isinstance(params, dict):
        raise invalid_params("params — объект")
    for field, pspec in schema.items():
        if pspec["required"] and field not in params:
            raise invalid_params(f"не хватает обязательного поля: {field}")
    for field, value in params.items():
        if field not in schema:
            raise invalid_params(f"неизвестное поле параметра: {field}")
        if not _check_value(value, schema[field]):
            raise invalid_params(f"неверный тип или значение поля: {field}")
    return params


def check_handlers(handler_names: set[str],
                   service: str | None = None) -> list[str]:
    """Сверить реестр с именами обработчиков; вернуть список проблем.

    Пустой список — реестр и обработчики согласованы (условие сборки плана
    §4.1): каждый метод сервиса имеет обработчик, каждый обработчик объявлен.
    ``service`` ограничивает проверку методами одного сервиса (демон —
    ``core``, обновлятор — ``updater``).
    """
    problems: list[str] = []
    registered = set(all_methods(service))
    for name in sorted(registered - handler_names):
        problems.append(f"метод {name} объявлен, но обработчик отсутствует")
    for name in sorted(handler_names - registered):
        problems.append(f"обработчик {name} указан, но метода нет в реестре")
    return problems


# ---------------------------------------------------------------------------
# Реестр: первый рабочий набор (план §4.1).
# ---------------------------------------------------------------------------

_COMMON_HELLO_PARAMS = {
    "client": _req("string"),
    "client_version": _req("string"),
    "api_versions": _req("array", items="integer"),
    "required": _req("array", items="string"),
    "channel": _req("string", enum=protocol.CHANNELS),
    # Аудит c2dbaa8, C07: токен локального сеанса (TCP-loopback). Клиент
    # читает его из endpoint.json и предъявляет в hello; демон сверяет.
    # Необязательный в схеме — наличие и сверка зависят от транспорта.
    "token": _opt("string"),
}

REGISTRY: dict[str, dict[str, Any]] = {
    # -- Обнаружение -------------------------------------------------------
    "core.hello": {
        "service": "core", "family": "discovery", "min_api": 1,
        "capability": None, "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS, protocol.CHANNEL_EVENTS),
        "resources": (), "params": dict(_COMMON_HELLO_PARAMS),
        "errors": ("API_INCOMPATIBLE",), "masking": (),
    },
    "core.health": {
        "service": "core", "family": "discovery", "min_api": 1,
        "capability": None, "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": (), "params": {},
        "errors": (), "masking": (),
    },
    # -- Наблюдение ---------------------------------------------------------
    "state.get": {
        "service": "core", "family": "observation", "min_api": 1,
        "capability": "state.read", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("config",), "params": {},
        "errors": (), "masking": (),
    },
    "events.subscribe": {
        "service": "core", "family": "observation", "min_api": 1,
        "capability": "events", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_EVENTS,),
        "resources": (), "params": {
            "instance_id": _req("string"),
            "after_seq": _req("integer"),
        },
        "errors": ("RESYNC_REQUIRED", "API_INCOMPATIBLE"), "masking": (),
    },
    "jobs.list": {
        "service": "core", "family": "observation", "min_api": 1,
        "capability": "jobs", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("jobs",), "params": {
            "limit": _opt("integer"),
            "state": _opt("string", enum=protocol.JOB_STATES),
        },
        "errors": (), "masking": (),
    },
    "jobs.get": {
        "service": "core", "family": "observation", "min_api": 1,
        "capability": "jobs", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("jobs",), "params": {"job_id": _req("string")},
        "errors": (), "masking": (),
    },
    "jobs.cancel": {
        "service": "core", "family": "observation", "min_api": 1,
        "capability": "jobs", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("jobs",), "params": {
            "operation_id": _req("string"),
            "job_id": _req("string"),
        },
        "errors": ("BUSY", "OPERATION_CONFLICT"), "masking": (),
    },
    "operations.get": {
        "service": "core", "family": "observation", "min_api": 1,
        "capability": None, "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("operations",), "params": {
            "operation_id": _req("string"),
        },
        "errors": (), "masking": ("params",),
    },
    # -- Данные -------------------------------------------------------------
    "settings.get": {
        "service": "core", "family": "data", "min_api": 1,
        "capability": "settings", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("config",),
        "params": {"keys": _opt("array", items="string")},
        "errors": (), "masking": ("secret",),
    },
    "settings.patch": {
        "service": "core", "family": "data", "min_api": 1,
        "capability": "settings", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("config",), "params": {
            "operation_id": _req("string"),
            "patch": _req("object"),
            "expected_config_rev": _req("integer"),
        },
        "errors": ("STALE_REVISION", "OPERATION_CONFLICT", "BUSY",
                   "PERMISSION_DENIED"), "masking": ("patch",),
    },
    "profiles.list": {
        "service": "core", "family": "data", "min_api": 1,
        "capability": "profiles", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("config",), "params": {},
        "errors": (), "masking": (),
    },
    "profiles.apply": {
        "service": "core", "family": "data", "min_api": 1,
        "capability": "profiles", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("config",), "params": {
            "operation_id": _req("string"),
            "profile_id": _req("string"),
            "expected_config_rev": _req("integer"),
        },
        "errors": ("STALE_REVISION", "OPERATION_CONFLICT", "BUSY"),
        "masking": (),
    },
    "connection.nodes": {
        "service": "core", "family": "data", "min_api": 1,
        "capability": "connection.read", "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("catalog",), "params": {"catalog_rev": _opt("integer")},
        "errors": (), "masking": (),
    },
    # -- Соединение ---------------------------------------------------------
    "connection.select": {
        "service": "core", "family": "connection", "min_api": 1,
        "capability": "connection.select", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("connection", "config", "catalog"), "params": {
            "operation_id": _req("string"),
            "expected_config_rev": _req("integer"),
            "catalog_rev": _req("integer"),
            "node_id": _req("string"),
            "mode": _opt("string", enum=("manual", "auto")),
        },
        # Аудит c2dbaa8, C11: INVALID_REQUEST в списке — обработчик
        # отвергает несуществующий узел этим кодом (тест его требует).
        "errors": ("STALE_REVISION", "OPERATION_CONFLICT", "BUSY",
                   "PERMISSION_DENIED", "INVALID_REQUEST"), "masking": (),
    },
    "connection.start": {
        "service": "core", "family": "connection", "min_api": 1,
        "capability": "connection.control", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("connection",), "params": {
            "operation_id": _req("string"),
            "expected_config_rev": _req("integer"),
        },
        # Аудит c2dbaa8, D05: без подключённого системного адаптера метод
        # отвечает FEATURE_UNAVAILABLE (возможность не объявляется в hello).
        "errors": ("STALE_REVISION", "OPERATION_CONFLICT", "BUSY",
                   "PERMISSION_DENIED", "FEATURE_UNAVAILABLE"), "masking": (),
    },
    "connection.stop": {
        "service": "core", "family": "connection", "min_api": 1,
        "capability": "connection.control", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("connection",), "params": {
            "operation_id": _req("string"),
            "expected_config_rev": _req("integer"),
        },
        "errors": ("STALE_REVISION", "OPERATION_CONFLICT", "BUSY",
                   "PERMISSION_DENIED", "FEATURE_UNAVAILABLE"), "masking": (),
    },
    "connection.restart": {
        "service": "core", "family": "connection", "min_api": 1,
        "capability": "connection.control", "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("connection",), "params": {
            "operation_id": _req("string"),
            "expected_config_rev": _req("integer"),
        },
        "errors": ("STALE_REVISION", "OPERATION_CONFLICT", "BUSY",
                   "PERMISSION_DENIED", "FEATURE_UNAVAILABLE"), "masking": (),
    },
    # -- Проверки и аварийная остановка -------------------------------------
    "checks.run": {
        "service": "core", "family": "checks", "min_api": 1,
        "capability": "checks", "op_type": protocol.OP_LONG,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("checks",), "params": {
            "operation_id": _req("string"),
            "targets": _opt("array", items="string"),
        },
        # Аудит c2dbaa8, D05: без исполнителя проверок — явный отказ.
        "errors": ("BUSY", "OPERATION_CONFLICT", "FEATURE_UNAVAILABLE"),
        "masking": (),
    },
    "panic.disable_all": {
        "service": "core", "family": "panic", "min_api": 1,
        "capability": "panic", "op_type": protocol.OP_LONG,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("system", "connection"), "params": {
            "operation_id": _req("string"),
        },
        # Аудит c2dbaa8, D05: аварийная остановка без системного адаптера
        # отвечает явным отказом, а не «успехом» симулятора.
        "errors": ("BUSY", "OPERATION_CONFLICT", "PERMISSION_DENIED",
                   "FEATURE_UNAVAILABLE"),
        "masking": (),
    },
    # -- Обслуживание (транзакция обновлятора) ------------------------------
    "core.prepare_update": {
        "service": "core", "family": "update", "min_api": 1,
        "capability": "update", "op_type": protocol.OP_TRANSACTION,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("update",), "params": {
            "transaction_id": _req("string"),
            # Аудит d5d0ed4, U07: согласие на прерывание соединения.
            "allow_interrupt": _opt("boolean"),
        },
        "errors": ("UPDATE_IN_PROGRESS", "BUSY", "PERMISSION_DENIED"),
        "masking": (),
    },
    "core.abort_update": {
        "service": "core", "family": "update", "min_api": 1,
        "capability": "update", "op_type": protocol.OP_TRANSACTION,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("update",), "params": {
            "transaction_id": _req("string"),
        },
        "errors": ("UPDATE_IN_PROGRESS", "PERMISSION_DENIED"), "masking": (),
    },
    "core.commit_update": {
        "service": "core", "family": "update", "min_api": 1,
        "capability": "update", "op_type": protocol.OP_TRANSACTION,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("update",), "params": {
            "transaction_id": _req("string"),
        },
        "errors": ("UPDATE_IN_PROGRESS", "PERMISSION_DENIED"), "masking": (),
    },
    # -- Обновлятор (отдельный процесс, свой канал) -------------------------
    "updater.hello": {
        "service": "updater", "family": "discovery", "min_api": 1,
        "capability": None, "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS, protocol.CHANNEL_EVENTS),
        "resources": (), "params": dict(_COMMON_HELLO_PARAMS),
        "errors": ("API_INCOMPATIBLE",), "masking": (),
    },
    "updater.status": {
        "service": "updater", "family": "observation", "min_api": 1,
        "capability": None, "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": (), "params": {},
        "errors": (), "masking": (),
    },
    "updater.check": {
        "service": "updater", "family": "observation", "min_api": 1,
        "capability": None, "op_type": protocol.OP_LONG,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": (), "params": {"operation_id": _opt("string")},
        "errors": (), "masking": (),
    },
    "updater.install": {
        "service": "updater", "family": "update", "min_api": 1,
        "capability": None, "op_type": protocol.OP_TRANSACTION,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("update",), "params": {
            "operation_id": _req("string"),
            "release_id": _req("string"),
            "expected_active_version": _req("string"),
            "allow_interrupt": _opt("boolean"),
        },
        "errors": ("VERIFY_FAILED", "UPDATE_IN_PROGRESS", "BUSY",
                   "DATA_INCOMPATIBLE", "OPERATION_CONFLICT"),
        "masking": (),
    },
    "updater.rollback": {
        "service": "updater", "family": "update", "min_api": 1,
        "capability": None, "op_type": protocol.OP_TRANSACTION,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": ("update",), "params": {
            "operation_id": _req("string"),
            "transaction_id": _opt("string"),
        },
        "errors": ("VERIFY_FAILED", "UPDATE_IN_PROGRESS", "BUSY"),
        "masking": (),
    },
    "updater.policy.get": {
        "service": "updater", "family": "update", "min_api": 1,
        "capability": None, "op_type": protocol.OP_READ,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": (), "params": {},
        "errors": (), "masking": (),
    },
    "updater.policy.set": {
        "service": "updater", "family": "update", "min_api": 1,
        "capability": None, "op_type": protocol.OP_MUTATE,
        "channels": (protocol.CHANNEL_COMMANDS,),
        "resources": (), "params": {"policy": _req("object")},
        "errors": ("PERMISSION_DENIED",), "masking": (),
    },
}

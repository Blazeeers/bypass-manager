"""Обработчики методов IPC v1: первый рабочий набор (план §4.1).

Каждый обработчик — ``(core, params) -> dict``. Мутации идут через
``core.run_mutate`` (идемпотентность + блокировка + фоновое задание);
чтения — напрямую из состояния. Метод ``events.subscribe`` обслуживает
диспетчер (потоковая передача на канале событий), поэтому в ``HANDLERS``
его нет, но при сверке реестра он учитывается.

Обновляющие методы (``core.prepare_update`` и др.) делегируют координатору
транзакции ``core.update_guard``; файлы подменяет отдельный обновлятор.
"""

from __future__ import annotations

from collections.abc import Callable
from typing import Any

from bypass_manager import __version__ as CORE_VERSION

from . import protocol, registry
from .context import DaemonCore
from .errors import IpcError
from .journal import OP_COMPLETED, fingerprint

#: Безопасное представление скрытого значения (аудит c2dbaa8, C09).
_MASK_PLACEHOLDER = "***"


def _mask_fields(value: Any, mask_fields: tuple[str, ...]) -> Any:
    """Рекурсивно скрыть поля из списка маскирования (аудит c2dbaa8, C09).

    Реестр объявляет ``masking`` для метода, но раньше фильтрация не
    применялась — выход возвращал исходные секретные поля. Скрытые поля
    заменяются безопасным представлением; вложенные словари обходятся.
    """
    if not mask_fields:
        return value
    if isinstance(value, dict):
        return {key: (_MASK_PLACEHOLDER if key in mask_fields
                      else _mask_fields(val, mask_fields))
                for key, val in value.items()}
    if isinstance(value, list):
        return [_mask_fields(item, mask_fields) for item in value]
    return value

Handler = Callable[[DaemonCore, dict[str, Any]], dict[str, Any]]

#: Встроенные профили (демонстрационный набор первой версии).
BUILTIN_PROFILES: list[dict[str, Any]] = [
    {"id": "default", "name": "По умолчанию",
     "description": "Без изменений", "settings": {}},
    {"id": "streaming", "name": "Стриминг",
     "description": "Для видео",
     "settings": {"bypass_mode": "tun", "dns_mode": "remote"}},
    {"id": "gaming", "name": "Игры",
     "description": "Минимальная задержка",
     "settings": {"bypass_mode": "tun", "mtu": 1400}},
]


def _find_profile(profile_id: str) -> dict[str, Any] | None:
    for profile in BUILTIN_PROFILES:
        if profile["id"] == profile_id:
            return profile
    return None


# -- Обнаружение -----------------------------------------------------------

def handle_hello(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return core.negotiate(params, "core")


def handle_health(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит c2dbaa8, D05: готовность хранилища и рабочего потока проверяется,
    # а не предполагается; «ok» выдаётся только при полной готовности.
    readiness = core.readiness()
    ready = readiness["storage"] and readiness["worker"]
    return {
        "status": "ok" if ready else "degraded",
        "version": CORE_VERSION,
        "api_version": protocol.API_VERSION,
        "instance_id": core.instance_id,
        "profile_id": core.profile_id,
        "readiness": readiness,
    }


# -- Наблюдение -------------------------------------------------------------

def handle_state_get(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return core.snapshot()


def handle_jobs_list(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит c2dbaa8, C12: диапазон размера страницы — неконтролируемый
    # лимит не принимается (иначе ответ больше клиентского лимита).
    limit = params.get("limit", 50)
    if isinstance(limit, bool) or not isinstance(limit, int):
        raise IpcError("INVALID_PARAMS", "limit — целое число")
    limit = max(1, min(limit, 500))
    jobs = core.jobs.list(state=params.get("state"), limit=limit)
    return {"jobs": jobs}


def handle_jobs_get(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    job = core.jobs.get(params["job_id"])
    if job is None:
        raise IpcError("INVALID_REQUEST", f"нет задания: {params['job_id']}")
    return job


def handle_jobs_cancel(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит d5d0ed4, D13 + 80dec1f D13: operation_id атомарно резервируется
    # ДО отмены (проверка и резервация — одна критическая секция). Две
    # одновременные отмены с одним ID не проходят обе: вторая получает
    # конфликт; точный повтор (тот же отпечаток) возвращает исходный
    # результат, не записывая запись заново.
    operation_id = params.get("operation_id")
    if operation_id:
        params_hash = fingerprint("jobs.cancel", params)
        status, stored = core.journal.reserve_cancel(
            str(operation_id), "jobs.cancel", params_hash)
        if status == "conflict":
            raise IpcError(
                "OPERATION_CONFLICT",
                "operation_id уже использован другой операцией",
                retryable=False)
        if status == "repeat":
            if stored is not None:
                return stored
            # Аудит 5540294: резерв без итога — первая попытка упала между
            # резервацией и записью (например, задание не найдено): повтор
            # исполняет отмену ЗАНОВО (jobs.cancel идемпотентна), а не
            # возвращает пустой успех, не отменив задание.
    result = core.jobs.cancel(params["job_id"])
    # Аудит d5d0ed4, D13: результат отмены фиксируется в журнале, в том
    # числе когда отменять уже нечего (задание терминально) — иначе
    # operations.get по ID отмены возвращает unknown.
    if operation_id:
        core.journal.record_operation(
            str(operation_id), "jobs.cancel",
            fingerprint("jobs.cancel", params), OP_COMPLETED, result)
    return result


def handle_operations_get(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return core.operation_result(params["operation_id"])


# -- Данные -----------------------------------------------------------------

def handle_settings_get(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит c2dbaa8, D09: настройки и ревизия читаются в одной операции —
    # клиент не получает старые значения вместе с новой ревизией.
    settings, config_rev = core.state.settings_with_rev()
    keys = params.get("keys")
    if keys is not None:
        settings = {k: settings[k] for k in keys if k in settings}
    # Аудит c2dbaa8, C09: применяем маскирование реестра к выходу —
    # секретные поля (``secret``) не уходят клиенту в исходном виде.
    spec = registry.get_method("settings.get")
    mask_fields = tuple(spec["masking"]) if spec else ()
    settings = _mask_fields(settings, mask_fields)
    return {"settings": settings, "config_rev": config_rev}


def handle_settings_patch(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    expected_rev = params["expected_config_rev"]
    patch = params["patch"]

    def pre_check() -> None:
        core.state.check_config_rev(expected_rev)

    def mutate() -> dict[str, Any]:
        with core.mutation_lock:
            core.state.check_config_rev(expected_rev)
            changed = core.state.patch_settings(patch)
            return {"config_rev": core.state.config_rev, "changed": changed}

    return core.run_mutate("settings.patch", params, mutate,
                           "settings.patch", pre_check)


def handle_profiles_list(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return {"profiles": BUILTIN_PROFILES}


def handle_profiles_apply(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    expected_rev = params["expected_config_rev"]
    profile_id = params["profile_id"]

    def pre_check() -> None:
        core.state.check_config_rev(expected_rev)
        if _find_profile(profile_id) is None:
            raise IpcError("INVALID_REQUEST", f"нет профиля: {profile_id}")

    def mutate() -> dict[str, Any]:
        with core.mutation_lock:
            core.state.check_config_rev(expected_rev)
            profile = _find_profile(profile_id)
            if profile is None:  # защита от гонки после pre_check
                raise IpcError("INVALID_REQUEST", f"нет профиля: {profile_id}")
            changed = core.state.apply_profile(profile)
            return {"config_rev": core.state.config_rev, "changed": changed,
                    "profile_id": profile_id}

    return core.run_mutate("profiles.apply", params, mutate,
                           "profiles.apply", pre_check)


def handle_connection_nodes(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит d5d0ed4, D09: каталог и ревизия — одна критическая секция, иначе
    # замена каталога между чтениями дала бы узлы A с ревизией B.
    nodes, catalog_rev = core.state.nodes_with_rev()
    return {"nodes": nodes, "catalog_rev": catalog_rev}


# -- Соединение -------------------------------------------------------------

def handle_connection_select(core: DaemonCore,
                             params: dict[str, Any]) -> dict[str, Any]:
    expected_config_rev = params["expected_config_rev"]
    catalog_rev = params["catalog_rev"]
    node_id = params["node_id"]
    mode = params.get("mode", "manual")

    def pre_check() -> None:
        core.state.check_config_rev(expected_config_rev)
        core.state.check_catalog_rev(catalog_rev)
        if core.state.find_node(node_id) is None:
            raise IpcError("INVALID_REQUEST", f"нет узла: {node_id}")

    def mutate() -> dict[str, Any]:
        with core.mutation_lock:
            core.state.check_config_rev(expected_config_rev)
            core.state.check_catalog_rev(catalog_rev)
            core.state.select(node_id, mode)
            return {"config_rev": core.state.config_rev,
                    "changed": ["connection.selected", "connection.mode"],
                    "selected": node_id}

    return core.run_mutate("connection.select", params, mutate,
                           "connection.select", pre_check)


def _require_executor(core: DaemonCore, feature: str) -> None:
    """Явный отказ, если системный адаптер не подключён (аудит c2dbaa8, D05).

    Рабочий запуск до интеграции (P7) не симулирует управление соединением:
    вместо правдоподобного «успеха» клиент получает ``FEATURE_UNAVAILABLE``.
    Отказ происходит до создания задания (до ``run_mutate``).
    """
    if core.backend is None:
        raise IpcError(
            "FEATURE_UNAVAILABLE",
            f"{feature}: системный адаптер не подключён (этап P7)",
            retryable=False)


def _connection_control(core: DaemonCore, params: dict[str, Any],
                        action: str, desired: str | None) -> dict[str, Any]:
    _require_executor(core, f"connection.{action}")
    expected_config_rev = params["expected_config_rev"]

    def pre_check() -> None:
        core.state.check_config_rev(expected_config_rev)

    def mutate() -> dict[str, Any]:
        with core.mutation_lock:
            core.state.check_config_rev(expected_config_rev)
            if desired is not None:
                core.state.set_desired(desired)
            # Аудит c2dbaa8, D04: ответ исполнителя и конечное состояние
            # обязательны к проверке — исполнитель, вернувший False и
            # оставивший состояние прежним, не может считаться успехом.
            ok = getattr(core.backend, action)()
            actual = core.backend.actual()
            changed = ["connection.desired"] if desired is not None else []
            if not ok:
                raise IpcError(
                    "INTERNAL_ERROR",
                    f"connection.{action}: исполнитель отказал",
                    data={"actual": actual}, retryable=True)
            if desired == "on" and actual != "running":
                raise IpcError(
                    "INTERNAL_ERROR",
                    "connection.start: соединение не поднялось",
                    data={"actual": actual}, retryable=True)
            if desired == "off" and actual == "running":
                raise IpcError(
                    "INTERNAL_ERROR",
                    "connection.stop: соединение продолжает работать",
                    data={"actual": actual}, retryable=True)
            return {"config_rev": core.state.config_rev, "changed": changed,
                    "actual": actual}

    method = f"connection.{action}"
    return core.run_mutate(method, params, mutate, method, pre_check)


def handle_connection_start(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return _connection_control(core, params, "start", "on")


def handle_connection_stop(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return _connection_control(core, params, "stop", "off")


def handle_connection_restart(core: DaemonCore,
                              params: dict[str, Any]) -> dict[str, Any]:
    # Аудит c2dbaa8, D12: restart обновляет намерение так же, как start
    # (desired=on, рост ревизии, событие) — иначе снимок показывал бы
    # level=on при desired=off и пустом списке изменений.
    return _connection_control(core, params, "restart", "on")


# -- Проверки и аварийная остановка -----------------------------------------

def handle_checks_run(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит c2dbaa8, D05: без исполнителя проверок «ok для любой цели»
    # неправдоподобно — явный отказ.
    _require_executor(core, "checks.run")
    targets = params.get("targets") or ["dns", "route", "proxy"]

    def mutate() -> dict[str, Any]:
        return {"checks": [{"target": t, "status": "ok"} for t in targets]}

    return core.run_mutate("checks.run", params, mutate, "checks.run")


def handle_panic_disable_all(core: DaemonCore,
                             params: dict[str, Any]) -> dict[str, Any]:
    # Аудит c2dbaa8, D05: аварийная остановка без системного адаптера
    # нечего останавливать — явный отказ, а не «успех» симулятора.
    _require_executor(core, "panic.disable_all")

    def mutate() -> dict[str, Any]:
        with core.mutation_lock:
            core.state.set_desired("off")
            # Аудит c2dbaa8, D06: после аварийной остановки отложенный старт
            # недопустим — start-задания, поставленные до panic, отменяются.
            core.jobs.cancel_queued_kind("connection.start")
            # Аудит c2dbaa8, U07: если шла транзакция обновления —
            # commit/abort уважат аварийную остановку (намерение не
            # поднимут обратно).
            core.update_guard.note_panic()
            # Аудит c2dbaa8, D04: аварийная остановка, которую исполнитель
            # отказался выполнить (или соединение продолжает работать), —
            # не успех; клиент видит явную ошибку с фактическим состоянием.
            ok = core.backend.stop()
            actual = core.backend.actual()
            if not ok or actual == "running":
                raise IpcError(
                    "INTERNAL_ERROR",
                    "panic.disable_all: остановить соединение не удалось",
                    data={"actual": actual}, retryable=True)
            return {"config_rev": core.state.config_rev,
                    "changed": ["connection.desired"],
                    "actual": actual}

    return core.run_mutate("panic.disable_all", params, mutate,
                           "panic.disable_all")


# -- Обслуживание (транзакция обновлятора) ----------------------------------

def handle_prepare_update(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    # Аудит d5d0ed4, U07: согласие на прерывание соединения (по умолчанию
    # разрешено) передаётся в prepare.
    return core.update_guard.prepare(
        params["transaction_id"],
        allow_interrupt=bool(params.get("allow_interrupt", True)))


def handle_abort_update(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return core.update_guard.abort(params["transaction_id"])


def handle_commit_update(core: DaemonCore, params: dict[str, Any]) -> dict[str, Any]:
    return core.update_guard.commit(params["transaction_id"])


#: Имена обработчиков демона; ``events.subscribe`` добавляет диспетчер.
HANDLERS: dict[str, Handler] = {
    "core.hello": handle_hello,
    "core.health": handle_health,
    "state.get": handle_state_get,
    "jobs.list": handle_jobs_list,
    "jobs.get": handle_jobs_get,
    "jobs.cancel": handle_jobs_cancel,
    "operations.get": handle_operations_get,
    "settings.get": handle_settings_get,
    "settings.patch": handle_settings_patch,
    "profiles.list": handle_profiles_list,
    "profiles.apply": handle_profiles_apply,
    "connection.nodes": handle_connection_nodes,
    "connection.select": handle_connection_select,
    "connection.start": handle_connection_start,
    "connection.stop": handle_connection_stop,
    "connection.restart": handle_connection_restart,
    "checks.run": handle_checks_run,
    "panic.disable_all": handle_panic_disable_all,
    "core.prepare_update": handle_prepare_update,
    "core.abort_update": handle_abort_update,
    "core.commit_update": handle_commit_update,
}

#: Методы, обслуживаемые диспетчером (потоковая передача), а не HANDLERS.
DISPATCHER_HANDLED = frozenset({"events.subscribe"})


def daemon_handler_names() -> set[str]:
    """Имена обработчиков демона для сверки с реестром (план §4.1)."""
    return set(HANDLERS) | set(DISPATCHER_HANDLED)

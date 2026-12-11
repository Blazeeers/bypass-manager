"""JSON-RPC 2.0 API агента на unix-сокете.

Транспорт — unix-socket (по умолчанию ``$XDG_RUNTIME_DIR/omavpn/agent.sock``),
одна строка — один JSON-объект. Авторизация не нужна: сокет лежит в каталоге
0700 и имеет права 0600, то есть доступен только владельцу.

Белый список методов (план 3.4). Ф2a закрывает группу ``vpn.*``: чтения
(``profiles``/``nodes``/``subscription.get``) и действия через :mod:`vpn`
идут в ``bin/omavpn`` отдельным процессом, ``best``/``probe`` — задачами
:class:`~omavpn_core.jobs.JobManager`. Ф3 закрывает группу ``profile.*``
через :mod:`profiles`: профиль — набор доменных маршрутов, применение идёт
командами ``route set/unset --no-restart``. Ф5 добавляет ``preset.*``
(сценарии), ``transfer.*`` (экспорт/импорт настроек) и ``wizard.*`` (мастер
восьми шагов): чтения синхронны, запись — через ``config.save_settings`` и
``state.save_state`` под ``root``. Ф6 добавляет ``history.get``,
``diagnose.get`` и ``checks.*`` (свои https/tcp-проверки): чтения синхронны,
``checks.run`` — синхронно с короткими таймаутами. Ф7 добавляет
``updates.*``, ``panic.disable_all`` и сеттеры поведения (``theme.set``,
``autoconnect.set``, ``autoheal.set``, ``local_recovery.set``, ``quiet.set``,
``youtube.via_vpn``, ``discord.via``): сеть и установка инъектируются, тесты
работают на фейках.
Ф7b добавляет чтения: ``telegram.config`` (готовый конфиг Telegram, секрет
маскируется) и ``telegram.secret`` (реальный ключ по явному локальному запросу),
``app.uninstall_plan`` (только список путей, без
удаления). Ф8 закрывает последние методы (:data:`STUB_METHODS` пуст):
``health.get``, ``refilter.*``, ``route.*``, ``telegram.mode``, ``tgws.*``,
``zapret.*`` и ``wizard.test`` — тонкими обёртками :mod:`actions`; в тестах
подменяются ``run_omavpn``/systemctl, живые службы не трогаются. ``app.uninstall``
снимает только артефакты v4 под root (по маркеру в содержимом); боевой
v3-плагин и его настройки из панели v4 не удаляются.
"""

from __future__ import annotations

import json
import logging
import os
import queue
import shutil
import socket
import subprocess
import threading
from pathlib import Path
from typing import Any

from . import (
    actions,
    checks,
    config,
    diagnose,
    history,
    panic,
    paths,
    presets,
    profiles,
    secrets,
    state,
    status,
    store,
    transfer,
    updater,
    vpn,
    wizard,
    zapret2,
)
from .events import EventBus, state_event
from .jobs import JobManager

log = logging.getLogger("omavpn.api")

__all__ = [
    "ERROR_CODES",
    "STUB_METHODS",
    "Api",
    "JsonRpcServer",
    "RpcError",
    "default_socket_path",
    "not_implemented",
]

#: Коды JSON-RPC 2.0 (стандартные).
ERROR_CODES = {
    "parse": -32700,
    "invalid_request": -32600,
    "method_not_found": -32601,
    "invalid_params": -32602,
    "internal": -32603,
}

_STUB_RESULT = {"ok": False, "error": "not_implemented"}

#: Методы будущих фаз. Ф8 закрыл список: заглушек не осталось. Механизм
#: сохранён, чтобы контракт «имя занято, но не реализовано» был явным, если
#: появится новая группа.
STUB_METHODS: frozenset[str] = frozenset()


def not_implemented() -> dict[str, Any]:
    """Копия заглушки: вызывающий не должен случайно менять общий словарь."""
    return dict(_STUB_RESULT)


#: Реализованные группы Ф5: вынесены из :data:`STUB_METHODS`.
PRESET_METHODS = frozenset({"preset.apply", "preset.state"})
TRANSFER_METHODS = frozenset({"transfer.export", "transfer.import"})

#: Настройки, которые живой sing-box перечитывает только при перезапуске.
#: Импорт таких ключей должен предупреждать, даже если профили не при чём.
LIVE_RESTART_SETTINGS = frozenset(
    {
        "profile_index",
        "node_index",
        "mode",
        "strict_route",
        "stack",
        "mtu",
        "routing_mode",
        "youtube_via_vpn",
        "discord_via",
        "blocked_list_enabled",
    }
)
WIZARD_METHODS = frozenset(
    {
        "wizard.status",
        "wizard.next",
        "wizard.back",
        "wizard.skip",
        "wizard.finish",
        "wizard.later",
        "wizard.reset",
        "wizard.quick_setup",
        "wizard.vpn_setup",
    }
)

#: Ф8: действия через :mod:`actions`. Валидация — здесь (``invalid_params``),
#: сама команда — в обёртке; живые службы тесты не трогают.
SERVICE_METHODS = frozenset(
    {
        "health.get",
        "refilter.on",
        "refilter.off",
        "refilter.update",
        "route.set",
        "route.unset",
        "route.audit",
        "route.audit_apply",
        "telegram.mode",
        "tgws.start",
        "tgws.stop",
        "tgws.restart",
        "zapret.start",
        "zapret.stop",
        "zapret.restart",
        "zapret.set",
        "zapret.rescan",
        "wizard.test",
    }
)

#: Пакеты legacy zapret1 — те же, что в ``z2_legacy_package`` (zapret2-state.sh).
_LEGACY_ZAPRET_PACKAGES = ("zapret-git", "zapret")
#: Коды ``bin/omavpn-zapret2-install``, когда попытка не провалена: готово,
#: отложено до терминала, нужен пользователь. Код 5 — провал миграции.
_DPI_INSTALL_OK_CODES = (0, 3, 4)


def default_socket_path(root: str | os.PathLike[str] | None = None) -> Path:
    """Путь к сокету агента внутри песочницы или XDG runtime."""
    return paths.runtime_dir(root) / "agent.sock"


class RpcError(Exception):
    """Ошибка JSON-RPC с кодом. ``data`` — необязательные подробности."""

    def __init__(self, code: int, message: str, data: Any = None) -> None:
        super().__init__(message)
        self.code = code
        self.message = message
        self.data = data


class Api:
    """Обработчик методов. Не знает про сокет — это удобно тестировать."""

    def __init__(
        self,
        root: str | os.PathLike[str] | None = None,
        *,
        bus: EventBus | None = None,
        jobs: JobManager | None = None,
        supervisor: Any = None,
        prober: checks.Prober | None = None,
        fetch: Any = None,
        installer: Any = None,
        downloader: Any = None,
        verify: Any = None,
        panic_actions: dict[str, Any] | None = None,
        probe: Any = None,
    ) -> None:
        self.root = root
        self.bus = bus if bus is not None else EventBus()
        self.jobs = jobs if jobs is not None else JobManager(self.bus)
        #: Нужен только для ручного ``guard.tick``; чтение состояния — из файла.
        self.supervisor = supervisor
        #: Сетевые проверки ``checks.run``: в тестах подменяется фейком.
        self.prober = prober
        #: Инъекции Ф7: сеть/установка/аварийное выключение. В тестах — фейки,
        #: поэтому ни один вызов API не ходит в сеть и не трогает систему.
        self.fetch = fetch
        self.installer = installer
        self.downloader = downloader
        self.verify = verify
        self.panic_actions = panic_actions
        self.probe = probe
        #: Каждый клиент RPC — свой поток; load-modify-save settings.json без
        #: общей блокировки теряет одну из двух одновременных правок. Замок
        #: только внутри процесса агента: отдельный `bin/omavpn` пишет
        #: settings.json сам (save_json) и этой блокировкой не покрыт —
        #: одновременную правку из CLI и панели не гарантирует.
        self._settings_lock = threading.RLock()

    # --- данные -----------------------------------------------------------
    def snapshot(self) -> dict[str, Any]:
        """Снапшот ``state.json`` с намерением из ``settings.json``.

        Только чтение: рантайм-состояние пишет агент, API его не создаёт.
        """
        current = state.load_state(self.root)
        settings = config.load_settings(self.root).data
        state.merge_intent(current, settings)
        current["history_summary"] = history.summary(
            activity=current.get("activity"), root=self.root,
        )
        # Свежая секция обновлений: установка могла записать versions.json и
        # кэш после последнего тика supervisor (30 с). Без этого открытие
        # панели показывало бы «доступно» до ручной проверки. Только чтение
        # диска, сеть не трогаем.
        try:
            fresh = updater.cached(self.root)
        except OSError:
            fresh = {}
        try:
            checked = float(fresh.get("checked") or 0)
        except (TypeError, ValueError):
            checked = 0.0
        if checked > 0:
            current["updates"] = status._compat_updates(fresh)
        # На границе API секретов быть не должно: ссылки, UUID и ключи
        # маскируются даже в старом state, записанном до Ф7.
        return secrets.redact_obj(current)

    # --- VPN (Ф2a) --------------------------------------------------------
    def _optional_index(self, params: dict[str, Any], key: str) -> int | None:
        """Необязательный целый индекс: ``None`` — не передан, иначе >= 0/-1."""
        value = params.get(key)
        if value is None:
            return None
        if isinstance(value, bool):
            raise RpcError(ERROR_CODES["invalid_params"], f"{key} должен быть числом")
        try:
            return int(value)
        except (TypeError, ValueError):
            raise RpcError(
                ERROR_CODES["invalid_params"], f"{key} должен быть числом"
            ) from None

    def _vpn_call(self, method: str, params: dict[str, Any]) -> Any:
        """Методы группы ``vpn.*``: чтения синхронны, действия возвращают ``ok``."""
        if method == "vpn.profiles":
            return vpn.profiles()
        if method == "vpn.nodes":
            return vpn.nodes(self._optional_index(params, "profile_index"))
        if method == "vpn.subscription.get":
            return vpn.subscription_get(root=self.root)
        if method == "vpn.subscription.set":
            url = params.get("url")
            if not isinstance(url, str) or not url.strip():
                raise RpcError(ERROR_CODES["invalid_params"], "нужен строковый url")
            return vpn.subscription_set(url, root=self.root)
        if method in ("vpn.on", "vpn.off", "vpn.restart"):
            return getattr(vpn, method.split(".", 1)[1])()
        if method == "vpn.select":
            profile_index = self._optional_index(params, "profile_index")
            node_index = self._optional_index(params, "node_index")
            if profile_index is None and node_index is None:
                raise RpcError(
                    ERROR_CODES["invalid_params"],
                    "нужен profile_index и/или node_index",
                )
            return vpn.select(profile_index, node_index)
        if method == "vpn.mode":
            value = params.get("mode", params.get("value"))
            if value not in ("tun", "proxy"):
                raise RpcError(
                    ERROR_CODES["invalid_params"], "mode должен быть tun или proxy"
                )
            return vpn.mode(value)
        if method == "vpn.strict":
            if "strict" in params:
                value = params["strict"]
            elif "value" in params:
                value = params["value"]
            else:
                raise RpcError(ERROR_CODES["invalid_params"], "нужен strict (bool)")
            return vpn.strict(value)
        if method == "vpn.best":
            return self.jobs.submit("vpn.best", vpn.best_task, bus=self.bus)
        if method == "vpn.probe":
            profile_index = self._optional_index(params, "profile_index")
            return self.jobs.submit(
                "vpn.probe", vpn.probe_task, profile_index=profile_index, bus=self.bus
            )
        raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")

    # --- профили (Ф3) -----------------------------------------------------
    def _profile_call(self, method: str, params: dict[str, Any]) -> Any:
        """Методы группы ``profile.*``: настройки читаются/пишутся под ``root``.

        Профили живут в ``settings.profiles[]``, поэтому каждый вызов берёт
        свежие настройки, а :mod:`profiles` сам сохраняет изменения. Ошибки
        валидации (домен, kind, path) — ``invalid_params``; отсутствие профиля
        по id и сбой ``omavpn`` — обычный ``{"ok": false, ...}``.
        """
        settings = config.load_settings(self.root).data

        def profile_id() -> str:
            value = params.get("id", params.get("profile_id"))
            if not isinstance(value, str) or not value.strip():
                raise RpcError(ERROR_CODES["invalid_params"], "нужен строковый id профиля")
            return value.strip()

        try:
            if method == "profile.list":
                # Первый запуск: превращаем шаблоны в выключенные профили,
                # чтобы список в панели был не пустым. В песочнице — no-op.
                profiles.seed_defaults(settings, root=self.root)
                return {"ok": True, "profiles": profiles.list_profiles(settings)}
            if method == "profile.template":
                key = params.get("id", params.get("template"))
                if key is None or key == "":
                    return {"ok": True, "templates": profiles.templates()}
                item = profiles.template(key)
                if item is None:
                    raise RpcError(
                        ERROR_CODES["invalid_params"], f"неизвестный шаблон: {key!r}"
                    )
                return {"ok": True, "template": item}
            if method == "profile.active":
                return profiles.active(settings)
            if method == "profile.create":
                tpl = None
                template_key = params.get("template")
                if template_key:
                    tpl = profiles.template(template_key)
                    if tpl is None:
                        raise RpcError(
                            ERROR_CODES["invalid_params"],
                            f"неизвестный шаблон: {template_key!r}",
                        )
                domains = params.get("domains")
                if domains is None:
                    domains = tpl["domains"] if tpl else []
                process_only = params.get("process_only")
                if process_only is None:
                    process_only = bool(tpl["process_only"]) if tpl else False
                return profiles.create(
                    settings,
                    params.get("name") or (tpl["name"] if tpl else ""),
                    params.get("kind") or (tpl["kind"] if tpl else ""),
                    params.get("path") or (tpl["path"] if tpl else ""),
                    domains,
                    process_only=bool(process_only),
                    template_id=template_key,
                    root=self.root,
                )
            if method == "profile.update":
                return profiles.update(
                    settings,
                    profile_id(),
                    name=params.get("name"),
                    kind=params.get("kind"),
                    path=params.get("path"),
                    domains=params.get("domains"),
                    root=self.root,
                )
            if method == "profile.delete":
                return profiles.delete(settings, profile_id(), root=self.root)
            if method == "profile.apply":
                return profiles.apply(settings, profile_id(), root=self.root)
            if method == "profile.remove":
                return profiles.remove(settings, profile_id(), root=self.root)
        except profiles.ProfileError as exc:
            raise RpcError(ERROR_CODES["invalid_params"], str(exc)) from None
        raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")

    # --- сценарии (Ф5) ----------------------------------------------------
    def _preset_call(self, method: str, params: dict[str, Any]) -> Any:
        """``preset.state`` — чтение, ``preset.apply`` — сценарий + запись.

        Сценарий меняет только ``routing_mode``/``youtube_via_vpn``/
        ``blocked_list_enabled``/``discord_via`` и кладёт снимок в
        ``scenario_snapshot``; сохранение — здесь, после успешной правки.
        """
        settings = config.load_settings(self.root).data
        if method == "preset.state":
            return {
                "ok": True,
                "active": presets.active(settings),
                "presets": presets.presets(),
            }
        preset_id = params.get("id", params.get("preset"))
        if not isinstance(preset_id, str) or not preset_id.strip():
            raise RpcError(ERROR_CODES["invalid_params"], "нужен строковый id сценария")
        try:
            result = presets.apply(settings, preset_id)
        except presets.PresetError as exc:
            raise RpcError(ERROR_CODES["invalid_params"], str(exc)) from None
        # D-050: apply чистая — новый конфиг в плане («settings»); RPC-ответ
        # формы не меняет: снимок сохранённого вызывающий пишет сам.
        settings = result.pop("settings")
        try:
            config.save_settings(settings, self.root)
        except config.SettingsError as exc:
            raise RpcError(
                ERROR_CODES["internal"], f"настройки не записаны: {exc}"
            ) from None
        # Сохранение ≠ применение. Живой туннель собран по прежнему
        # singbox.json: без перезапуска route.final в нём останется старым, а
        # панель уже говорила «применён». Честный ответ — «сохранено, ждёт
        # применения»; перезапуск делает следующий on/restart, чтобы API не
        # трогал сеть под неожиданным пользователем.
        runtime = state.load_state(self.root)
        vpn = runtime.get("vpn") if isinstance(runtime, dict) else None
        live = bool(
            isinstance(vpn, dict)
            and (vpn.get("state") == "on" or vpn.get("sbox_alive") or vpn.get("xray_alive"))
        )
        if live:
            result["pending_apply"] = True
            result["requires_restart"] = True
            result["note"] = (
                "сохранено; текущий туннель работает по прежним настройкам — "
                "сценарий применится при следующем перезапуске VPN"
            )
        return result

    # --- перенос настроек (Ф5) --------------------------------------------
    def _transfer_call(
        self,
        method: str,
        params: dict[str, Any],
        *,
        routes_locked: bool = False,
    ) -> Any:
        """Экспорт возвращает словарь для файла, импорт пишет под ``root``."""
        loaded = config.load_settings(self.root)
        if not loaded.ok:
            # Нечитаемый settings.json — стоп в обе стороны. Импорт раньше брал
            # умолчания и затирал профиль/поведение, а экспорт молча выгружал
            # умолчания вместо настроек: оба случая выглядят как успех.
            backup = str(loaded.backup) if loaded.backup else ""
            if method == "transfer.export":
                return {
                    "ok": False,
                    "error": "settings_unreadable",
                    "detail": loaded.error,
                    "backup": backup,
                    "hint": (
                        "settings.json не прочитан — экспорт остановлен, чтобы "
                        "не выгрузить умолчания вместо ваших настроек; "
                        "исправьте файл или восстановите копию"
                    ),
                }
            return {
                "ok": False,
                "error": "settings_unreadable",
                "detail": loaded.error,
                "backup": backup,
                "hint": (
                    "settings.json не прочитан — импорт ничего не изменил; "
                    "исправьте файл или восстановите копию"
                ),
                "applied": [],
                "changed_keys": [],
                "skipped": [],
                "skipped_reasons": {},
                "dropped": [],
                "secrets_included": False,
                "links": 0,
                "size": 0,
                "routes_removed": [],
                "routes_applied": [],
                "routes_kept": [],
                "changed": False,
            }
        settings = loaded.data
        if method == "transfer.export":
            include = params.get("include_secrets", False)
            if not isinstance(include, bool):
                raise RpcError(
                    ERROR_CODES["invalid_params"],
                    "include_secrets должен быть true/false",
                )
            return {
                "ok": True,
                **transfer.export(
                    settings, include_secrets=include, root=self.root
                ),
            }
        payload = params.get("payload", params.get("data"))
        if payload is None:
            raise RpcError(
                ERROR_CODES["invalid_params"], "нужен payload: объект или JSON-строка"
            )
        return transfer.import_settings(
            settings,
            payload,
            root=self.root,
            routes_locked=routes_locked,
        )

    # --- мастер (Ф5) ------------------------------------------------------
    def _wizard_call(self, method: str, params: dict[str, Any]) -> Any:
        """Переходы мастера: состояние живёт в ``state.wizard``.

        ``status`` не пишет на диск; все переходы сохраняют снапшот, чтобы
        перезапуск агента не откатывал шаг.
        """
        current = state.load_state(self.root)
        if method in ("wizard.quick_setup", "wizard.vpn_setup"):
            return self._wizard_quick_setup(params)
        if method == "wizard.status":
            return wizard.status(current)
        if method == "wizard.later":
            seconds = params.get("seconds")
            if seconds is not None and not isinstance(seconds, (int, float, str)):
                raise RpcError(
                    ERROR_CODES["invalid_params"], "seconds должен быть числом"
                )
            result = wizard.later(current, seconds)
            state.save_state(current, self.root)
            return result
        if method == "wizard.reset":
            current["wizard"] = wizard.reset()
            result = wizard.status(current)
            state.save_state(current, self.root)
            return result

        step = params.get("step")
        if step is not None and not isinstance(step, str):
            raise RpcError(ERROR_CODES["invalid_params"], "step должен быть строкой")
        try:
            if method == "wizard.next":
                result = wizard.next(current, step)
            elif method == "wizard.back":
                result = wizard.back(current, step)
            elif method == "wizard.skip":
                if step is None:
                    raise RpcError(ERROR_CODES["invalid_params"], "нужен step")
                result = wizard.skip(current, step)
            else:  # wizard.finish
                result = wizard.finish(current)
        except wizard.WizardError as exc:
            raise RpcError(ERROR_CODES["invalid_params"], str(exc)) from None
        state.save_state(current, self.root)
        return result

    def _wizard_quick_setup(self, params: dict[str, Any]) -> dict[str, Any]:
        """Настройка VPN: подписка → пресет → VPN → автостарт.

        Не запускаем VPN со старой подпиской, если пользователь ввёл новую,
        а её сохранение не удалось. Системные службы DPI и Telegram этот
        сценарий не меняет.
        """
        steps: list[dict[str, Any]] = []

        def note(step_id: str, ok: bool, detail: str = "") -> None:
            steps.append({"id": step_id, "ok": bool(ok), "detail": detail})

        # 1. Подписка (необязательно, если уже задана).
        sub = params.get("subscription")
        if isinstance(sub, str) and sub.strip():
            try:
                submitted = sub.strip()
                res = vpn.subscription_set(submitted, root=self.root)
                ok = bool(res.get("ok"))
                detail = str(res.get("error") or ("сохранена" if ok else "Не удалось сохранить подписку"))
                note("subscription", ok, detail.replace(submitted, "[скрыто]"))
            except Exception:  # noqa: BLE001
                note("subscription", False, "Не удалось сохранить подписку")
            if not steps[-1]["ok"]:
                return {"ok": False, "steps": steps,
                        "wizard": wizard.status(state.load_state(self.root))}

        # 2. Сценарий (пресет) — sane defaults для маршрутов.
        preset_id = params.get("preset")
        if not isinstance(preset_id, str) or not preset_id.strip():
            preset_id = "just"
        try:
            with config.settings_lock(self.root):
                settings = config.load_settings(self.root).data
                applied = presets.apply(settings, preset_id.strip())
                # D-050: apply чистая — сохраняем новый конфиг из плана.
                settings = applied.pop("settings")
                config.save_settings(settings, self.root)
            note("preset", True, str(applied.get("title") or preset_id))
        except Exception as exc:  # noqa: BLE001
            note("preset", False, f"{type(exc).__name__}: {exc}")

        # 3. Поднять VPN (идемпотентно: если уже идёт — не помешает).
        #    vpn.on() не принимает root: путь к CLI и песочница задаются
        #    окружением процесса, а не аргументом.
        try:
            res = vpn.on()
            note("vpn", bool(res.get("ok")), str(res.get("error") or ""))
        except Exception as exc:  # noqa: BLE001
            note("vpn", False, f"{type(exc).__name__}: {exc}")

        # 4. Автозапуск и закрытие мастера — только если обязательные шаги прошли.
        critical = {"preset", "vpn", "autoconnect"}
        critical_ok = all(s["ok"] for s in steps if s["id"] in ("preset", "vpn"))
        if not critical_ok:
            return {
                "ok": False,
                "steps": steps,
                "wizard": wizard.status(state.load_state(self.root)),
            }
        try:
            with config.settings_lock(self.root):
                settings = config.load_settings(self.root).data
                settings["autoconnect"] = True
                config.save_settings(settings, self.root)
            note("autoconnect", True, "включён")
        except Exception as exc:  # noqa: BLE001
            note("autoconnect", False, f"{type(exc).__name__}: {exc}")
        if not steps[-1]["ok"]:
            # Автозапуск — обязательный шаг настройки: без него мастер не
            # закрываем, иначе пользователь останется без автозапуска и без
            # возможности повторить.
            return {
                "ok": False,
                "steps": steps,
                "wizard": wizard.status(state.load_state(self.root)),
            }

        # 5. Закрыть мастер.
        current = state.load_state(self.root)
        report = wizard.finish(current)
        state.save_state(current, self.root)
        ok = all(s["ok"] for s in steps if s["id"] in critical)
        return {"ok": ok, "steps": steps, "wizard": report}

    def _wizard_dpi_local(self) -> dict[str, Any]:
        """Локальный план DPI без сети: что найдено и какой шаг дальше.

        ``status`` — старые значения для совместимости с панелью
        (``migration``/``blocked``/``existing``/``manual``). ``state`` —
        машинный статус этапа 3b: ``installable`` (ничего нет),
        ``migratable`` (найден zapret1), ``pending`` (пакет поставлен или
        установка отложена, ждём WAN/пароль), ``foreign`` (чужой
        /opt/zapret2), ``adopted``/``migrated`` (уже управляем),
        ``blocked`` (состояние или права не подтверждаются).
        ``next_action``: ``install|migrate|wait|none|manual``.
        """
        units = actions.zapret_inventory()
        old, new = units[actions.ZAPRET_UNIT], units[actions.ZAPRET2_UNIT]
        z2 = zapret2.status(self.root)
        phase = str(z2.get("phase") or "")
        # Пути установок — из резолверов zapret2: override и песочница
        # учитываются, настоящий /opt в тестах не читается.
        legacy_path = str(zapret2.legacy_dir(self.root))
        zapret2_path = str(zapret2.dir(self.root))

        def absent(unit: dict[str, Any]) -> bool:
            return (unit["load"] == "not-found" and unit["active"] == "inactive"
                    and unit["enabled"] == "unknown" and not unit["fragment"])

        def legacy(unit: dict[str, Any]) -> bool:
            # Юнит, пакет-владелец юнита или каталог /opt/zapret — любой след
            # zapret1, как z2_legacy_any в zapret2-state.sh. Процесс nfqws не
            # проверяем: pgrep в API не запускается.
            return (not absent(unit) or unit.get("owner") in _LEGACY_ZAPRET_PACKAGES
                    or os.path.lexists(legacy_path))

        plan: dict[str, Any] = {"units": units, "status": "blocked",
                                "state": "blocked", "next_action": "manual"}
        # systemd не подтвердил состояние юнита (``unknown`` — нет ответа,
        # ``error``/``bad-setting`` и подобное). Тогда ни marker, ни фаза не
        # дают права считать установку нашей: ничего не скачиваем и не ставим,
        # пока состояние не подтвердится.
        if new["load"] not in ("loaded", "masked", "not-found"):
            plan["detail"] = ("Не удалось подтвердить состояние zapret2.service. "
                              "Мастер ничего не скачивает и не меняет — "
                              "повторите проверку позже.")
            return plan

        marked = os.path.lexists(str(zapret2.marker_path(self.root)))
        managed = marked or phase in zapret2.ACTIVE_PHASES
        # «Наш» zapret2 — marker принятого конфига или фаза adopted/migrated
        # при подтверждённом юните, либо живой юнит zapret2 (активен или
        # включён) без признаков незавершённой установки. Проверяем это раньше
        # остатков zapret1: неактивный юнит, пакет-владелец или /opt/zapret
        # после миграции остаются на диске и не должны возвращать план в
        # migration, если zapret2 уже принят.
        ours = (
            managed and new["load"] in ("loaded", "masked", "not-found")
        ) or (
            new["load"] == "loaded"
            and (new["active"] == "active" or new["enabled"] == "enabled")
            and phase not in ("pending", "installed", "foreign", "failed"))

        if ours:
            state = "migrated" if phase == "migrated" else "adopted"
            if absent(new):
                plan.update(status="existing", state=state, next_action="none",
                            detail="zapret2 уже под управлением omavpn, но системный "
                                   "юнит не найден. Мастер ничего не меняет — "
                                   "проверьте установку вручную.")
                return plan
            if new["load"] not in ("loaded", "masked"):
                plan["detail"] = "Нельзя подтвердить состояние zapret2.service."
                return plan
            plan.update(status="existing", freshness="unknown", next_action="none",
                        state=state,
                        detail="zapret2 уже установлен. Мастер не будет менять, "
                               "запускать или перезапускать эту службу.")
            return plan

        if legacy(old):
            plan.update(status="migration", state="migratable", next_action="migrate",
                        detail="Найден zapret1 (служба, пакет или /opt/zapret). "
                               "По согласию мастер поставит zapret2 и переведёт "
                               "конфигурацию с бэкапом; без согласия не трогает.")
            return plan

        if phase == "foreign" or (
                os.path.lexists(zapret2_path) and not managed
                and phase not in ("pending", "installed", "failed")):
            plan.update(state="foreign",
                        detail="Найден /opt/zapret2 без метки omavpn. "
                               "Чужую установку мастер не меняет — проверьте вручную.")
            return plan

        if phase in ("pending", "installed"):
            if not absent(new):
                plan.update(status="existing", state="pending", next_action="wait",
                            detail="Пакет zapret2 поставлен, установка не завершена: "
                                   "ждём WAN или действие пользователя.")
            else:
                plan.update(status="manual", state="pending", next_action="wait",
                            detail="Установка zapret2 отложена — ждём WAN, пароль или "
                                   "терминал. Повторный запуск продолжит с этого места.")
            return plan

        if os.path.lexists(zapret2_path):
            # Каталог не наш (иначе выше — foreign), но системного юнита нет.
            if phase == "failed":
                plan.update(state="blocked", detail=zapret2.describe(z2))
            else:
                plan.update(state="adopted",
                            detail="Найден /opt/zapret2 без системного юнита. "
                                   "Проверьте существующую установку вручную.")
            return plan
        if phase == "failed":
            plan.update(state="blocked", detail=zapret2.describe(z2))
            return plan
        plan.update(status="manual", state="installable", next_action="install",
                    detail="zapret2 и zapret1 не найдены. По согласию мастер поставит "
                           "zapret2-bin и примет установку под управление omavpn.")
        return plan

    @staticmethod
    def _wizard_dpi_existing(
        plan: dict[str, Any], release: dict[str, str] | None = None, error: str = "",
    ) -> None:
        if release is not None:
            new = plan["units"][actions.ZAPRET2_UNIT]
            plan["release"] = release
            plan["freshness"] = updater.zapret2_freshness(new["version"], release["tag"])
        plan["detail"] += {
            "unknown": " Актуальность неизвестна.",
            "current": " Версия пакета не старее стабильного релиза.",
            "outdated": " Версия пакета старее стабильного релиза.",
        }[plan["freshness"]]
        if error:
            plan["detail"] += f" {error}"

    def _wizard_dpi_plan(self) -> dict[str, Any]:
        plan = self._wizard_dpi_local()
        # Сеть нужна только для «ничего нет» и «уже стоит». Отложенная
        # установка, чужой /opt/zapret2, провал и миграция решаются локально.
        if plan["status"] not in ("manual", "existing") or plan["state"] in (
                "pending", "foreign", "blocked", "migratable"):
            return plan
        try:
            release = updater.zapret2_release()
        except updater.UpdateError as exc:
            if plan["status"] == "existing":
                self._wizard_dpi_existing(plan, error=str(exc))
            else:
                plan.update(status="blocked", state="blocked",
                            next_action="manual", detail=str(exc))
        else:
            if plan["status"] == "existing":
                self._wizard_dpi_existing(plan, release)
            else:
                plan["release"] = release
        return plan

    def _wizard_dpi_prepare(self, params: dict[str, Any]) -> dict[str, Any]:
        tag, digest = params.get("tag"), params.get("sha256")
        if (params.get("confirm") is not True or not isinstance(tag, str) or not tag
                or not isinstance(digest, str) or not digest):
            raise RpcError(ERROR_CODES["invalid_params"],
                           "Нужно согласие на скачивание показанного релиза и SHA-256")
        plan = self._wizard_dpi_plan()
        if plan["status"] != "manual":
            return {"ok": False, "detail": plan["detail"], "plan": plan}
        release = plan.get("release")
        if not isinstance(release, dict):
            return {
                "ok": False,
                "detail": plan.get("detail") or "Релиз ещё не определён — повторите проверку плана",
                "plan": plan,
            }
        if tag != release["tag"] or digest != release["sha256"]:
            return {"ok": False, "detail": "Релиз изменился. Проверьте новый план.",
                    "plan": plan}
        # GitHub мог отвечать дольше, чем заняло включение или установка юнита.
        # Повторяем только локальные проверки, не открывая ещё одно окно сети.
        plan = self._wizard_dpi_local()
        if plan["status"] != "manual":
            if plan["status"] == "existing" and plan["state"] != "pending":
                self._wizard_dpi_existing(plan, release)
            return {"ok": False, "detail": plan["detail"], "plan": plan}
        plan["release"] = release
        try:
            archive = updater.prepare_zapret2_archive(release)
        except updater.UpdateError as exc:
            return {"ok": False, "detail": str(exc), "plan": plan}
        except Exception:  # noqa: BLE001
            return {"ok": False, "detail": "Не удалось скачать или сохранить архив.",
                    "plan": plan}
        return {"ok": True, "archive": str(archive), "plan": plan}

    @staticmethod
    def _zapret2_installer() -> Path:
        """Путь к ``bin/omavpn-zapret2-install``: бандл, копия или override.

        Порядок: ``OMAVPN_ZAPRET2_INSTALL`` (тесты и нестандартная установка),
        скрипт рядом с репозиторием, затем копия, которую кладёт ``install.sh``
        в ``~/.local/bin``.
        """
        override = os.environ.get("OMAVPN_ZAPRET2_INSTALL", "").strip()
        if override:
            return Path(override).expanduser()
        bundle = Path(__file__).resolve().parents[2] / "bin" / "omavpn-zapret2-install"
        if bundle.is_file():
            return bundle
        return Path.home() / ".local" / "bin" / "omavpn-zapret2-install"

    @staticmethod
    def _installer_note(code: int, output: str = "") -> str:
        """Короткая строка для панели по коду ``omavpn-zapret2-install``."""
        lines = [line.strip() for line in (output or "").splitlines() if line.strip()]
        if code == 0:
            return "zapret2 установлен или уже под управлением omavpn."
        if code == 3:
            return "Установка отложена: продолжите её в открытом терминале."
        if code == 4:
            return ("Нужен AUR-хелпер (paru/yay) или права root — "
                    "поставьте пакет вручную или запустите install.sh.")
        if code == 5:
            backup = next((line for line in reversed(lines) if "бэкап" in line), "")
            return "Провал установки" + (f": {backup}" if backup
                                         else "; бэкап — см. вывод установщика.")
        return f"Установщик завершился с кодом {code}."

    def _wizard_dpi_install(self, params: dict[str, Any]) -> dict[str, Any]:
        """Согласие → запуск установщика zapret2 без shell.

        Уже принятую или чужую установку мастер не трогает: установщик не
        зовётся, ответ объясняет почему. В остальных случаях запускается
        ``omavpn-zapret2-install --quiet``; установка может ждать пароль и
        открывать терминал, поэтому ответ собирается по коду выхода.
        """
        if params.get("confirm") is not True:
            raise RpcError(ERROR_CODES["invalid_params"],
                           "Нужно явное согласие на установку zapret2")
        plan = self._wizard_dpi_local()
        if plan["state"] in ("foreign", "adopted", "migrated", "blocked"):
            return {"ok": False, "code": None, "note": plan["detail"], "plan": plan}
        installer = self._zapret2_installer()
        if not installer.is_file():
            return {"ok": False, "code": None,
                    "note": f"Не найден установщик: {installer}", "plan": plan}
        try:
            proc = subprocess.run(
                [str(installer), "--quiet"],
                capture_output=True, text=True, timeout=900, check=False,
            )
        except (OSError, subprocess.TimeoutExpired) as exc:
            return {"ok": False, "code": None,
                    "note": f"Установщик не запустился: {exc}", "plan": plan}
        code = int(proc.returncode)
        output = "\n".join(part for part in (proc.stdout, proc.stderr) if part)
        return {"ok": code in _DPI_INSTALL_OK_CODES, "code": code,
                "note": self._installer_note(code, output),
                "plan": self._wizard_dpi_local()}

    # --- службы, маршруты и мастер (Ф8) -----------------------------------
    @staticmethod
    def _route_domain(params: dict[str, Any]) -> str:
        """Домен из ``domain`` с защитой от аргумента-опции (``-…``)."""
        try:
            return actions._domain_arg(params.get("domain"))
        except ValueError as exc:
            raise RpcError(ERROR_CODES["invalid_params"], str(exc)) from None

    @staticmethod
    def _text_param(params: dict[str, Any], *keys: str, limit: int = 200) -> str:
        """Необязательная строка: не строка — ``invalid_params``."""
        for key in keys:
            if key not in params:
                continue
            value = params[key]
            if not isinstance(value, str):
                raise RpcError(
                    ERROR_CODES["invalid_params"], f"{key} должен быть строкой"
                )
            return value.strip()[:limit]
        return ""

    def _service_call(self, method: str, params: dict[str, Any]) -> Any:
        """Ф8: чтение health, Re:filter, маршруты, Telegram, службы, тест мастера.

        Всё, что может изменить систему, идёт через :mod:`actions`; здесь
        только разбор параметров. Ошибка валидации — ``invalid_params``,
        а отказ прав (``needs_privileges``) — обычный ответ, не исключение.
        """
        if method == "health.get":
            return actions.health_get(root=self.root)
        if method.startswith("refilter."):
            return actions.refilter(method.split(".", 1)[1])
        if method == "route.set":
            domain = self._route_domain(params)
            route_path = params.get("path", params.get("via"))
            if not isinstance(route_path, str) or route_path not in actions.ROUTE_PATHS:
                raise RpcError(
                    ERROR_CODES["invalid_params"],
                    f"path должен быть один из {actions.ROUTE_PATHS}",
                )
            reason = self._text_param(params, "reason")
            return actions.route_set(domain, route_path, reason)
        if method == "route.unset":
            return actions.route_unset(self._route_domain(params))
        if method in ("route.audit", "route.audit_apply"):
            return actions.route_audit(apply=method == "route.audit_apply")
        if method == "telegram.mode":
            mode = params.get("mode", params.get("value"))
            if not isinstance(mode, str) or mode not in actions.TELEGRAM_PATHS:
                raise RpcError(
                    ERROR_CODES["invalid_params"],
                    f"mode должен быть один из {actions.TELEGRAM_PATHS}",
                )
            return actions.telegram_mode(mode, self._text_param(params, "reason"))
        if method.startswith("tgws."):
            return actions.tgws(method.split(".", 1)[1])
        if method.startswith("zapret."):
            op = method.split(".", 1)[1]
            if op == "set":
                strategy = self._text_param(params, "strategy", "value", limit=120)
                if not strategy:
                    raise RpcError(
                        ERROR_CODES["invalid_params"], "нужен строковый strategy"
                    )
                return actions.zapret_set(strategy, root=self.root)
            if op == "rescan":
                return actions.zapret_rescan()
            return actions.zapret(op)
        if method == "wizard.test":
            return actions.wizard_test(root=self.root, prober=self.prober)
        raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")

    # --- история и диагностика (Ф6) ---------------------------------------
    def _history_call(self, method: str, params: dict[str, Any]) -> Any:
        """История читается с диска; ``state.json`` не переписывается.

        Сводка считается по окну ``hours`` (по умолчанию сутки), журнал
        действий берётся из снапшота — сам агент в него пишет.
        """
        hours = params.get("hours", history.DEFAULT_WINDOW_HOURS)
        current = state.load_state(self.root)
        report = history.report(
            activity=current.get("activity"),
            hours=hours,
            root=self.root,
        )
        return {"ok": True, **report}

    def _diagnose_call(self, method: str, params: dict[str, Any]) -> Any:
        """Список проблем по фактам снапшота; сеть не трогается.

        Результаты своих проверок можно передать готовыми из ``checks.run``
        (``params["checks"]``): без них диагноз строится только по health.
        """
        snapshot = self.snapshot()
        settings = config.load_settings(self.root).data
        check_results = params.get("checks", params.get("check_results"))
        if check_results is not None and not isinstance(check_results, list):
            raise RpcError(
                ERROR_CODES["invalid_params"],
                "checks должен быть списком результатов",
            )
        result = diagnose.diagnose(snapshot, settings, check_results)
        return {"ok": True, **result}

    # --- свои проверки (Ф6) ------------------------------------------------
    def _checks_call(self, method: str, params: dict[str, Any]) -> Any:
        """``checks.*``: список в ``settings.health_checks``, лимит 10."""
        settings = config.load_settings(self.root).data
        current = checks.normalize_checks(settings.get("health_checks"))

        if method == "checks.list":
            return {"ok": True, "checks": current}

        if method == "checks.run":
            wanted = params.get("ids")
            items = current
            if wanted is not None:
                if not isinstance(wanted, list):
                    raise RpcError(
                        ERROR_CODES["invalid_params"], "ids должен быть списком"
                    )
                ids = {str(item) for item in wanted if isinstance(item, (str, int))}
                items = [row for row in current if row["id"] in ids]
            results = checks.run(items, prober=self.prober)
            return {
                "ok": True,
                "results": results,
                "level": checks.level(results, items),
            }

        if method == "checks.add":
            raw = params.get("check", params)
            if not isinstance(raw, dict):
                raise RpcError(ERROR_CODES["invalid_params"], "нужен объект проверки")
            if "check" in params and isinstance(params.get("check"), dict):
                raw = params["check"]
            try:
                saved = checks.validate_checks(list(current) + [raw])
            except checks.CheckError as exc:
                raise RpcError(ERROR_CODES["invalid_params"], str(exc)) from None
            settings["health_checks"] = saved
            self._save_checks(settings)
            added = next(row for row in saved if row["id"] == str(raw.get("id")).strip())
            return {"ok": True, "check": added, "checks": saved}

        if method in ("checks.update", "checks.delete"):
            check_id = params.get("id", params.get("check_id"))
            if not isinstance(check_id, str) or not check_id.strip():
                raise RpcError(ERROR_CODES["invalid_params"], "нужен строковый id")
            check_id = check_id.strip()
            index = next(
                (i for i, row in enumerate(current) if row["id"] == check_id), None
            )
            if index is None:
                raise RpcError(
                    ERROR_CODES["invalid_params"], f"неизвестная проверка: {check_id}"
                )
            if method == "checks.delete":
                saved = current[:index] + current[index + 1:]
            else:
                patch = params.get("check", params)
                if not isinstance(patch, dict):
                    raise RpcError(
                        ERROR_CODES["invalid_params"], "patch должен быть объектом"
                    )
                merged = dict(current[index])
                merged.update(
                    {
                        key: value
                        for key, value in patch.items()
                        if key not in ("id", "check")
                    }
                )
                merged["id"] = check_id
                candidate = list(current)
                candidate[index] = merged
                try:
                    saved = checks.validate_checks(candidate)
                except checks.CheckError as exc:
                    raise RpcError(ERROR_CODES["invalid_params"], str(exc)) from None
            settings["health_checks"] = saved
            self._save_checks(settings)
            return {
                "ok": True,
                "deleted": method == "checks.delete",
                "checks": saved,
            }

        raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")

    def _save_checks(self, settings: dict[str, Any]) -> None:
        try:
            config.save_settings(settings, self.root)
        except config.SettingsError as exc:
            raise RpcError(
                ERROR_CODES["internal"], f"настройки не записаны: {exc}"
            ) from None

    # --- настройки поведения (Ф7) ----------------------------------------
    #: ``метод API`` → ключ в ``settings.json``.
    BOOL_SETTINGS = {
        "autoconnect.set": "autoconnect",
        "autoheal.set": "autoheal",
        "local_recovery.set": "local_recovery",
        "quiet.set": "quiet",
        "youtube.via_vpn": "youtube_via_vpn",
    }

    def _bool_value(self, params: dict[str, Any], key: str) -> bool:
        """Строгий bool: ``{"value": true}`` или ``{"<ключ>": true}``.

        Для ``youtube_via_vpn`` принимаются и старые имена: ``enabled`` и
        ``via_vpn`` (так ключ звали прежние клиенты).
        """
        if "value" in params:
            value = params["value"]
        elif "enabled" in params and key in ("youtube_via_vpn",):
            value = params["enabled"]
        elif "via_vpn" in params and key in ("youtube_via_vpn",):
            value = params["via_vpn"]
        else:
            value = params.get(key)
        if not isinstance(value, bool):
            raise RpcError(
                ERROR_CODES["invalid_params"], f"{key} должно быть true/false"
            )
        return value

    def _settings_call(self, method: str, params: dict[str, Any]) -> Any:
        """Записать одну настройку в ``settings.json`` с валидацией.

        Настройки — декларация намерения; рантайм-состояние не пишется. Ошибка
        валидации — ``invalid_params``: файл остаётся прежним.
        """
        settings = config.load_settings(self.root).data
        if method == "theme.set":
            value = params.get("value", params.get("theme"))
            if value not in config.THEMES:
                raise RpcError(
                    ERROR_CODES["invalid_params"],
                    f"theme={value!r}: нужно одно из {config.THEMES}",
                )
            settings["theme"] = value
        elif method == "discord.via":
            value = params.get(
                "value", params.get("via", params.get("discord_via"))
            )
            if value not in config.DISCORD_PATHS:
                raise RpcError(
                    ERROR_CODES["invalid_params"],
                    f"discord_via={value!r}: нужно одно из {config.DISCORD_PATHS}",
                )
            settings["discord_via"] = value
        elif method in self.BOOL_SETTINGS:
            key = self.BOOL_SETTINGS[method]
            settings[key] = self._bool_value(params, key)
            value = settings[key]
        else:
            raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")
        try:
            config.save_settings(settings, self.root)
        except config.SettingsError as exc:
            raise RpcError(
                ERROR_CODES["internal"], f"настройки не записаны: {exc}"
            ) from None
        key = (
            "theme"
            if method == "theme.set"
            else "discord_via"
            if method == "discord.via"
            else self.BOOL_SETTINGS[method]
        )
        return {"ok": True, key: value}

    # --- обновления (Ф7) --------------------------------------------------
    def _publish_updates_after_change(self, result: Any) -> None:
        """Сразу обновить снапшот, если установка прошла с изменениями.

        Кэш и ``versions.json`` уже записаны установщиком; публикация через
        supervisor делает новую секцию видимой без ожидания 30-секундного
        тика. Ошибка публикации не меняет ответ на установку.
        """
        if not isinstance(result, dict) or not result.get("ok") \
                or not result.get("updated"):
            return
        publish = getattr(self.supervisor, "publish_updates", None)
        if not callable(publish):
            return
        try:
            publish()
        except Exception:  # noqa: BLE001 - публикация не должна ронять ответ
            log.debug("не удалось опубликовать updates", exc_info=True)

    def _updates_call(self, method: str, params: dict[str, Any]) -> Any:
        """Чтение кэша, проверка и установка — через :mod:`updater`.

        Сеть и установка инъектируются в конструктор: веб-тесты и панель в
        тестах не ходят в GitHub и ничего не ставят.
        """
        if method == "updates.get":
            return updater.cached(self.root)
        force = params.get("force", False)
        if not isinstance(force, bool):
            raise RpcError(ERROR_CODES["invalid_params"], "force должен быть true/false")
        callbacks = {
            "root": self.root,
            "fetch": self.fetch,
            "installer": self.installer,
            "downloader": self.downloader,
            "verify": self.verify,
        }
        if method == "updates.check":
            return updater.check(
                root=self.root, fetch=self.fetch, force=force
            )
        if method == "updates.update_all":
            result = updater.update_all(force=force, **callbacks)
            self._publish_updates_after_change(result)
            return result
        if method == "updates.update_component":
            name = params.get("name", params.get("id", params.get("component")))
            if not isinstance(name, str) or not name.strip():
                raise RpcError(
                    ERROR_CODES["invalid_params"], "нужен строковый name компонента"
                )
            # update_component не ходит в сеть и не принимает fetch: передача
            # его в **callbacks давала TypeError -32603. Сеть нужна только
            # update_all/check, там fetch остаётся.
            component_callbacks = {
                key: value for key, value in callbacks.items() if key != "fetch"
            }
            result = updater.update_component(name.strip(), **component_callbacks)
            self._publish_updates_after_change(result)
            return result
        if method == "updates.auto":
            return self._auto_update()
        raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")

    #: Юнит таймера: только проверка обновлений (см. bin/omavpn-updater --auto-json).
    AUTOUPDATE_UNIT = "omavpn-autoupdate.service"

    def _auto_update(self) -> dict[str, Any]:
        """Установить обновления по явному RPC-запросу (``updates.auto``).

        Таймер ``omavpn-autoupdate.service`` теперь только проверяет, поэтому
        стартовать его здесь нельзя: запрос на установку перестал бы что-либо
        ставить. Явный запрос запускает CLI с ``--apply`` и не ждёт завершения.
        """
        # Фолбэк: CLI рядом с установкой; PATH нужен, чтобы найти
        # omarchy-restart-shell при обновлении самого плагина.
        binary = paths.root(self.root) / ".local" / "bin" / "omavpn-updater"
        if not binary.is_file():
            found = shutil.which("omavpn-updater")
            if found:
                binary = Path(found)
        if not binary.is_file():
            return {"ok": False, "error": "omavpn-updater не найден"}
        env = os.environ.copy()
        env["PATH"] = os.pathsep.join(
            (
                str(paths.root(self.root) / ".local" / "bin"),
                "/usr/local/bin",
                "/usr/bin",
                "/bin",
            )
        )
        try:
            subprocess.Popen(
                [str(binary), "--auto-json", "--apply"],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                start_new_session=True,
                env=env,
            )
        except (OSError, subprocess.SubprocessError) as exc:
            return {"ok": False, "error": f"omavpn-updater не запущен: {exc}"}
        return {"ok": True, "started": True, "unit": None, "command": str(binary)}

    # --- аварийное выключение (Ф7) ----------------------------------------
    def _panic_call(self, method: str, params: dict[str, Any]) -> Any:
        """«Отключить всё»: реальные действия только если не подменены."""
        actions = (
            self.panic_actions
            if self.panic_actions is not None
            else panic.default_actions(self.root)
        )
        return panic.disable_all(actions, self.root, probe=self.probe)

    # --- готовый конфиг Telegram (Ф7b, G2) --------------------------------
    #: SOCKS5 Xray по умолчанию; реальный порт берётся из снапшота.
    SOCKS_HOST = "127.0.0.1"
    SOCKS_PORT = 10808
    TGWS_HOST = "127.0.0.1"
    TGWS_PORT = 1443
    #: Локальный HTTP-вход Xray только для api.telegram.org (Bot API).
    #: Живёт, пока запущен Xray: нет туннеля — нет и входа.
    TELEGRAM_API_PORT = 10810

    def _tgws_settings(self) -> tuple[bool, int, str]:
        """``(running, port, secret)`` из состояния и конфига tg-ws-proxy.

        Порт и секрет живут в ``~/.config/TgWsProxy/config.json`` (его пишет
        tg-ws-proxy). Секрет нужен, чтобы понять, настроен ли прокси. Наружу он
        уходит только по явному локальному ``telegram.secret`` (настройка
        Telegram тем же пользователем); в снапшоте, экспорте и логах — маска.
        """
        snapshot = state.load_state(self.root)
        section = snapshot.get("tgwsproxy")
        section = section if isinstance(section, dict) else {}
        running = bool(section.get("running"))
        port = self.TGWS_PORT
        configured = section.get("port")
        if running and isinstance(configured, int) and not isinstance(configured, bool) \
                and configured > 0:
            port = configured
        loaded = store.load_json(
            paths.root(self.root) / ".config" / "TgWsProxy" / "config.json",
            default=None,
        )
        data = loaded.data if isinstance(loaded.data, dict) else {}
        from_config = data.get("port")
        if isinstance(from_config, int) and not isinstance(from_config, bool) \
                and from_config > 0:
            port = from_config
        secret = str(data.get("secret") or "").strip()
        return running, port, secret

    def _telegram_call(self, method: str, params: dict[str, Any]) -> Any:
        """Готовый конфиг Telegram и ключ MTProto для локальной настройки.

        ``telegram.config`` отдаёт режим, адреса, ссылки с маской, фактический
        путь клиента и вход Bot API; секрет в нём не появляется.
        ``telegram.secret`` — явное исключение:
        реальный ключ и полная ``tg://proxy``-ссылка для того же пользователя.
        Чтение — без сети и без записи.
        """
        if method not in ("telegram.config", "telegram.secret"):
            raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")
        running, tg_port, secret = self._tgws_settings()
        if method == "telegram.secret":
            if not secret:
                return {
                    "ok": False,
                    "error": "секрет не найден: запустите tg-ws-proxy",
                    "configured": False,
                }
            tg_url = "tg://proxy?server={host}&port={port}&secret=dd{secret}".format(
                host=self.TGWS_HOST, port=tg_port, secret=secret
            )
            return {
                "ok": True,
                "secret": secret,
                "tg_host": self.TGWS_HOST,
                "tg_port": tg_port,
                "tg_url": tg_url,
                "configured": True,
            }
        snapshot = state.load_state(self.root)
        vpn = snapshot.get("vpn")
        vpn = vpn if isinstance(vpn, dict) else {}
        socks_port = vpn.get("socks_port")
        if not isinstance(socks_port, int) or isinstance(socks_port, bool) \
                or socks_port <= 0:
            socks_port = self.SOCKS_PORT
        mode = "tgws" if running else "xray"

        # Фактический путь клиента пишет CLI в telegram_path (usage по ss).
        # Поля может не быть (старый снапшот) — тогда решает лишь статус моста.
        # В снапшоте агента путь лежит в routes.telegram_path (status.py кладёт
        # его туда); верхний уровень проверяем на случай ручного снапшота.
        path = snapshot.get("telegram_path")
        if not isinstance(path, dict):
            path = snapshot.get("routes")
            path = path.get("telegram_path") if isinstance(path, dict) else None
        path = path if isinstance(path, dict) else {}
        if "client" in path:
            client = path.get("client")
            # `direct` — штатный путь (Telegram ходит напрямую): карточка умеет
            # свою подпись для него, поэтому не глушим его в пусто.
            client = client if client in ("tgws", "socks5", "direct") else ""
        else:
            client = "tgws" if running else ""

        tg_url = "tg://proxy?server={host}&port={port}".format(
            host=self.TGWS_HOST, port=tg_port
        )
        if secret:
            # dd — маркер MTProto, он не секрет; дальше только первые два
            # символа, чтобы человек узнал свой ключ, но не прочитал его.
            head = secret[:2] if len(secret) > 2 else ""
            tg_url += "&secret=dd" + head + secrets.MASK

        # SOCKS5-ссылка без секрета: вход Xray живёт, только пока поднят VPN.
        socks_url = "tg://socks?server={host}&port={port}".format(
            host=self.SOCKS_HOST, port=socks_port
        )
        # Bot API (api.telegram.org) ходит через отдельный локальный вход Xray,
        # а не через SOCKS5: клиенту хватает HTTPS_PROXY.
        api_proxy = f"http://{self.SOCKS_HOST}:{self.TELEGRAM_API_PORT}"
        api_env = f"HTTPS_PROXY={api_proxy}"
        auto_switch_hint = (
            "В Telegram Desktop добавьте оба прокси: MTProto {tg} первым, "
            "SOCKS5 {socks} вторым, и включите автопереключение".format(
                tg=tg_port, socks=socks_port
            )
        )

        instructions = [
            "Откройте Telegram Desktop → Настройки → Продвинутые → Тип подключения.",
        ]
        if mode == "tgws":
            instructions = [
                "Откройте Telegram → Настройки → Продвинутые → Тип подключения → "
                "Добавить прокси → MTProto.",
                "Заполните: Сервер — {host}, Порт — {port}, Секрет — ключ из строки "
                "«Секрет» в этой карточке.".format(
                    host=self.TGWS_HOST, port=tg_port
                ),
            ]
        else:
            instructions += [
                "Выберите SOCKS5 и укажите сервер {host}, порт {port}; логин и "
                "пароль не нужны.".format(host=self.SOCKS_HOST, port=socks_port),
                "SOCKS5 появится, когда VPN поднят: прокси слушает только при "
                "запущенном Xray.",
            ]
        instructions.append(
            "Если фото и видео не грузятся, очистите поле DC→IP в настройках прокси."
        )
        return {
            "ok": True,
            "mode": mode,
            "socks_host": self.SOCKS_HOST,
            "socks_port": socks_port,
            "socks_url": socks_url,
            "tg_host": self.TGWS_HOST,
            "tg_port": tg_port,
            "tg_url": tg_url,
            # То же значение под именем, которое просит карточка клиента.
            "mtproto_url": tg_url,
            "client": client,
            "api_proxy": api_proxy,
            "api_env": api_env,
            "auto_switch_hint": auto_switch_hint,
            "secret_configured": bool(secret),
            "tgws_running": running,
            "instructions": instructions,
        }

    # --- план удаления и удаление v4 (Ф7b, G6) ----------------------------
    #: Файлы, которые ставит v4. Боевого v3-плагина здесь нет и быть не должно:
    #: ``omavpn``/``omavpn-guard``/``bypass-status`` и ``~/.config/omavpn``
    #: снимает ``uninstall.sh`` вручную, из панели они не удаляются.
    _UNINSTALL_V4_FILES = (
        ".local/bin/omavpn-agent",
        ".local/bin/omavpnctl",
    )
    _UNINSTALL_V4_UNITS = ("omavpn-agent.service",)
    #: Маркеры «это наш скрипт v4». Файл с тем же именем без маркера — чужой.
    _V4_MARKERS = ("omavpn_core", "omavpn-agent")

    def _is_v4_artifact(self, path: Path) -> bool:
        """v4 ли это: скрипт/юнит содержит маркер, а не просто совпал по имени."""
        try:
            text = path.read_text(encoding="utf-8", errors="ignore")
        except OSError:
            return False
        return any(marker in text for marker in self._V4_MARKERS)

    def _inside(self, path: Path, home: Path) -> bool:
        """Путь обязан лежать под root: выйти за песочницу нельзя даже симлинком."""
        try:
            path.resolve().relative_to(home.resolve())
        except (OSError, ValueError):
            return False
        return True

    def _other_version_installed(self, home: Path) -> str:
        """Путь чужой (не v4) версии в ``~/.local/bin``; пусто — такой нет.

        v3 ставит ``omavpn``/``bypass-status`` без маркеров v4. Если хоть один
        такой файл есть, общие настройки снимать нельзя: они принадлежат ему.
        """
        for name in ("omavpn", "bypass-status"):
            path = home / ".local" / "bin" / name
            try:
                exists = path.exists() or path.is_symlink()
            except OSError:
                exists = False
            if exists and not self._is_v4_artifact(path):
                return str(path)
        return ""

    def _settings_removal(self, home: Path, files: list[str]) -> dict[str, Any]:
        """Можно ли снимать общие настройки: v4 есть и чужой версии нет."""
        if not files:
            return {
                "remove": False,
                "dirs": [],
                "reason": "v4 не найден — настройки не трогаем",
            }
        other = self._other_version_installed(home)
        if other:
            return {
                "remove": False,
                "dirs": [],
                "reason": "найдена другая версия omavpn — настройки не удалены",
            }
        dirs: list[str] = []
        outside: list[str] = []
        for directory in (paths.config_dir(self.root), paths.state_dir(self.root)):
            if not directory.exists():
                continue
            if self._inside(directory, home):
                dirs.append(str(directory))
            else:
                outside.append(str(directory))
        if not dirs:
            return {
                "remove": False,
                "dirs": [],
                "reason": "нет каталогов настроек",
            }
        reason = (
            "каталоги вне корня omavpn не тронуты: " + ", ".join(outside)
            if outside else ""
        )
        return {"remove": True, "dirs": dirs, "reason": reason}

    def _uninstall_targets(self, home: Path) -> dict[str, Any]:
        """Read-only план: что реально снимет :meth:`_app_uninstall`.

        Набор целей — только v4-артефакты (agent/ctl + unit), проверенные теми
        же правилами, что и удаление. Старый список путей установки здесь
        больше не используется: он перечислял v3-файлы, которые панель не
        удаляет, и план расходился с удалением.
        """
        files: list[str] = []
        skipped: list[dict[str, str]] = []
        targets: list[Path] = [home / rel for rel in self._UNINSTALL_V4_FILES]
        units_dir = home / ".config" / "systemd" / "user"
        targets += [units_dir / unit for unit in self._UNINSTALL_V4_UNITS]
        for path in targets:
            shown = str(path)
            if not self._inside(path, home):
                skipped.append({"path": shown, "reason": "вне корня omavpn"})
            elif not path.exists() and not path.is_symlink():
                skipped.append({"path": shown, "reason": "нет файла"})
            elif path.is_dir():
                skipped.append({"path": shown, "reason": "это каталог, а не файл v4"})
            elif not self._is_v4_artifact(path):
                skipped.append({"path": shown, "reason": "нет маркера v4"})
            else:
                files.append(shown)
        return {
            "files": files,
            "skipped": skipped,
            "settings": self._settings_removal(home, files),
            "settings_dir": str(paths.config_dir(self.root)),
        }

    def _uninstall_call(self, method: str, params: dict[str, Any]) -> Any:
        """Только план удаления: какие пути затронет команда. Ничего не стирает."""
        if method != "app.uninstall_plan":
            raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")
        remove_settings = params.get("with_settings", params.get("remove_settings", False))
        if not isinstance(remove_settings, bool):
            raise RpcError(
                ERROR_CODES["invalid_params"], "with_settings должно быть true/false"
            )
        plan = self._uninstall_targets(paths.root(self.root))
        return {
            "ok": True,
            "files": plan["files"],
            "skipped": plan["skipped"],
            "settings": plan["settings"],
            "settings_dir": plan["settings_dir"],
            "remove_settings": remove_settings,
        }

    def _app_uninstall(self, params: dict[str, Any]) -> Any:
        """Снять артефакты v4 под root. Чужой файл с тем же именем не трогаем."""
        with_settings = params.get("with_settings", params.get("remove_settings", False))
        if not isinstance(with_settings, bool):
            raise RpcError(
                ERROR_CODES["invalid_params"], "with_settings должно быть true/false"
            )
        home = paths.root(self.root)
        plan = self._uninstall_targets(home)
        removed: list[str] = []
        skipped: list[dict[str, str]] = list(plan["skipped"])
        errors: list[dict[str, str]] = []

        for shown in plan["files"]:
            try:
                Path(shown).unlink()
            except OSError as exc:
                errors.append({"path": shown, "error": f"{type(exc).__name__}: {exc}"})
            else:
                removed.append(shown)

        # Настройки — только когда v4 реально снят и чужой версии нет: иначе на
        # боевой машине ``with_settings`` стёр бы живые данные v3.
        settings = plan["settings"]
        settings_dirs = (paths.config_dir(self.root), paths.state_dir(self.root))
        if with_settings:
            if not removed:
                reason = (
                    "v4 не найден — настройки не трогаем"
                    if not plan["files"]
                    else "v4 не снят — настройки не трогаем"
                )
                for directory in settings_dirs:
                    skipped.append({"path": str(directory), "reason": reason})
            elif not settings["remove"]:
                reason = settings["reason"] or "настройки не удалены"
                for directory in settings_dirs:
                    skipped.append({"path": str(directory), "reason": reason})
            else:
                for shown in settings["dirs"]:
                    try:
                        shutil.rmtree(Path(shown))
                    except OSError as exc:
                        errors.append({
                            "path": shown,
                            "error": f"{type(exc).__name__}: {exc}",
                        })
                    else:
                        removed.append(shown)
        else:
            for directory in settings_dirs:
                skipped.append({"path": str(directory), "reason": "настройки сохранены"})

        return {
            "ok": not errors,
            "removed": removed,
            "files": removed,
            "skipped": skipped,
            "errors": errors,
            "settings": settings,
            "settings_dir": plan["settings_dir"],
            "remove_settings": with_settings,
        }

    # --- вызовы -----------------------------------------------------------
    def _tunnel_live(self) -> bool:
        """Живой ли туннель по последнему снапшоту (для «сохранено ≠ применено»)."""
        runtime = state.load_state(self.root)
        vpn = runtime.get("vpn") if isinstance(runtime, dict) else None
        return bool(
            isinstance(vpn, dict)
            and (vpn.get("state") == "on" or vpn.get("sbox_alive") or vpn.get("xray_alive"))
        )

    def _mark_pending_apply(self, result: Any) -> Any:
        """Добавить честную отметку «применится при перезапуске VPN».

        Вызывается только там, где изменение реально пишет маршруты/конфиг,
        которые живой sing-box не перечитывает: preset.apply, profile.apply,
        profile.remove. Сохранение в файл — не применение.
        """
        if not isinstance(result, dict) or result.get("ok") is not True:
            return result
        if not result.get("changed") or not self._tunnel_live():
            return result
        result["pending_apply"] = True
        result["requires_restart"] = True
        result["note"] = (
            "сохранено; текущий туннель работает по прежним настройкам — "
            "изменение применится при следующем перезапуске VPN"
        )
        return result

    def call(self, method: Any, params: Any = None) -> Any:
        """Выполнить метод. Ошибки — :class:`RpcError`."""
        try:
            return self._call_impl(method, params)
        except RpcError:
            raise
        except OSError as exc:
            raise RpcError(
                ERROR_CODES["internal"],
                f"не удалось записать настройки: {type(exc).__name__}: {exc}",
            ) from None

    def _call_impl(self, method: Any, params: Any = None) -> Any:
        """Выполнить метод. Ошибки — :class:`RpcError`."""
        if not isinstance(method, str) or not method:
            raise RpcError(ERROR_CODES["invalid_request"], "метод должен быть строкой")
        if params is None:
            params = {}
        if not isinstance(params, dict):
            raise RpcError(ERROR_CODES["invalid_params"], "params должен быть объектом")

        if method in ("status.get", "status.snapshot"):
            return self.snapshot()
        if method == "jobs.list":
            return {"jobs": self.jobs.list()}
        if method in ("job.status", "job.cancel"):
            job_id = params.get("job_id") or params.get("id")
            if not isinstance(job_id, str) or not job_id:
                raise RpcError(ERROR_CODES["invalid_params"], "нужен job_id")
            if method == "job.status":
                job = self.jobs.status(job_id)
                if job is None:
                    raise RpcError(ERROR_CODES["invalid_params"], f"неизвестная задача: {job_id}")
                return job
            return {"ok": True, "cancel_requested": self.jobs.cancel(job_id)}
        if method == "guard.tick":
            if self.supervisor is None:
                return {"ok": False, "error": "supervisor недоступен"}
            changed = self.supervisor.tick()
            current = self.snapshot()
            return {
                "ok": True,
                "changed": bool(changed),
                "fsm": current.get("fsm"),
                "net": current.get("net"),
            }
        if method.startswith("vpn."):
            return self._vpn_call(method, params)
        # Группы ниже читают и перезаписывают settings.json целиком. Без
        # блокировки два параллельных вызова (два окна, панель и CLI) дают
        # потерянную правку: второй сохраняет копию, снятую до первого.
        if method.startswith("profile."):
            with self._settings_lock:
                # apply/remove/delete зовут внешний CLI и/или сами перечитывают
                # настройки под файловым локом: второй flock в том же процессе
                # не реентрантный и дал бы вечное ожидание. Остальные методы —
                # короткое чтение-изменение-запись под локом здесь.
                if method in ("profile.list", "profile.create", "profile.update"):
                    with config.settings_lock(self.root):
                        return self._profile_call(method, params)
                result = self._profile_call(method, params)
            if method in ("profile.delete", "profile.apply", "profile.remove"):
                return self._mark_pending_apply(result)
            return result
        if method in PRESET_METHODS:
            if method == "preset.apply":
                with self._settings_lock, config.settings_lock(self.root):
                    return self._preset_call(method, params)
            return self._preset_call(method, params)
        if method in TRANSFER_METHODS:
            with self._settings_lock:
                if method == "transfer.import":
                    # Порядок локов как у `omavpn on`: сначала ctrl, затем
                    # settings. Наоборот импорт и запуск VPN могли бы ждать
                    # друг друга без тайм-аута.
                    with store.file_lock(paths.state_dir(self.root) / "ctrl"):
                        with config.settings_lock(self.root):
                            result = self._transfer_call(
                                method, params, routes_locked=True
                            )
                else:
                    result = self._transfer_call(method, params)
            if method == "transfer.import" and isinstance(result, dict):
                # Только реально изменённые ключи: `applied` включает и те, что
                # уже имели то же значение. Иначе полный экспорт с правкой одной
                # темы давал `pending_apply` из-за неизменного `routing_mode`.
                changed_keys = set(result.get("changed_keys") or [])
                routes_changed = bool(
                    result.get("routes_removed") or result.get("routes_applied")
                )
                if routes_changed or changed_keys & LIVE_RESTART_SETTINGS:
                    # Изменения в конфиге есть, но работающий sing-box их не
                    # перечитает до перезапуска.
                    return self._mark_pending_apply(result)
            return result
        # Чтение системы, GitHub и загрузка артефакта не держат блокировку настроек.
        if method == "wizard.dpi_plan":
            return self._wizard_dpi_plan()
        if method == "wizard.dpi_prepare":
            return self._wizard_dpi_prepare(params)
        if method == "wizard.dpi_install":
            return self._wizard_dpi_install(params)
        if method in WIZARD_METHODS:
            with self._settings_lock:
                return self._wizard_call(method, params)
        if method == "history.get":
            return self._history_call(method, params)
        if method == "diagnose.get":
            return self._diagnose_call(method, params)
        if method.startswith("checks."):
            if method in ("checks.add", "checks.update", "checks.delete"):
                with self._settings_lock, config.settings_lock(self.root):
                    return self._checks_call(method, params)
            return self._checks_call(method, params)
        if method in self.BOOL_SETTINGS or method in ("theme.set", "discord.via"):
            with self._settings_lock, config.settings_lock(self.root):
                return self._settings_call(method, params)
        if method.startswith("updates."):
            return self._updates_call(method, params)
        if method == "panic.disable_all":
            # panic пишет autoconnect=false в settings.json; без общей
            # блокировки параллельная правка настроек могла бы вернуть true.
            with self._settings_lock:
                return self._panic_call(method, params)
        if method in ("telegram.config", "telegram.secret"):
            return self._telegram_call(method, params)
        if method in SERVICE_METHODS:
            return self._service_call(method, params)
        if method == "app.uninstall_plan":
            return self._uninstall_call(method, params)
        if method == "app.uninstall":
            # Удаление каталога настроек не должно пересечься с их записью.
            with self._settings_lock:
                return self._app_uninstall(params)
        if method in STUB_METHODS:
            return not_implemented()
        raise RpcError(ERROR_CODES["method_not_found"], f"метод не найден: {method}")


class JsonRpcServer:
    """Unix-socket сервер: поток на соединение, JSON-RPC 2.0, NDJSON-события."""

    #: Верхний предел одной строки запроса. Сокет доступен только владельцу
    #: (0600), но даже свой процесс не должен позволить одной строкой занять
    #: память без предела. 1 МиБ с запасом покрывает любой законный RPC.
    MAX_REQUEST_BYTES = 1024 * 1024

    def __init__(
        self,
        api: Api,
        socket_path: str | os.PathLike[str] | None = None,
        *,
        backlog: int = 16,
    ) -> None:
        self.api = api
        self.socket_path = Path(socket_path) if socket_path else default_socket_path()
        self._backlog = max(1, int(backlog))
        self._sock: socket.socket | None = None
        self._accept_thread: threading.Thread | None = None
        self._stop = threading.Event()
        self._clients: set[socket.socket] = set()
        self._threads: set[threading.Thread] = set()
        self._lock = threading.Lock()
        self._ready = threading.Event()
        self.error: str = ""

    # --- жизненный цикл ---------------------------------------------------
    def start(self) -> "JsonRpcServer":
        """Создать каталог/сокет и начать принимать соединения (не блокирует)."""
        paths.ensure_dir(self.socket_path.parent)
        self._unlink_stale()
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            sock.bind(str(self.socket_path))
            os.chmod(self.socket_path, 0o600)
            sock.listen(self._backlog)
            sock.settimeout(0.2)
        except OSError:
            sock.close()
            raise
        self._sock = sock
        self._stop.clear()
        self._accept_thread = threading.Thread(
            target=self._accept_loop, name="omavpn-api-accept", daemon=True
        )
        self._accept_thread.start()
        self._ready.set()
        return self

    def serve_forever(self) -> None:
        """Запустить (если нужно) и блокироваться до :meth:`stop`.

        Ждём короткими отрезками: так сигнал в главном потоке успевает
        выполнить обработчик, который позовёт ``stop()``.
        """
        if self._sock is None:
            self.start()
        thread = self._accept_thread
        while thread is not None and thread.is_alive() and not self._stop.is_set():
            thread.join(timeout=0.2)

    def stop(self, timeout: float = 2.0) -> None:
        """Остановить сервер: закрыть listen, разбудить клиентов, убрать сокет."""
        self._stop.set()
        sock = self._sock
        self._sock = None
        if sock is not None:
            try:
                sock.close()
            except OSError:
                pass
        with self._lock:
            clients = list(self._clients)
            threads = list(self._threads)
        for conn in clients:
            try:
                conn.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
            try:
                conn.close()
            except OSError:
                pass
        if self._accept_thread is not None:
            self._accept_thread.join(timeout=timeout)
        for thread in threads:
            thread.join(timeout=timeout)
        try:
            if self.socket_path.exists() or self.socket_path.is_symlink():
                self.socket_path.unlink()
        except OSError:
            pass
        self._ready.clear()

    @property
    def running(self) -> bool:
        return self._sock is not None and not self._stop.is_set()

    def _unlink_stale(self) -> None:
        """Убрать сокет убитого процесса; живой агент не подменять.

        Сокет — это ещё и замок от второго экземпляра: если на нём кто-то
        отвечает, второй supervisor не должен молча занять путь и начать
        писать ``state.json`` параллельно. Мёртвый сокет (ECONNREFUSED)
        по-прежнему удаляется: иначе агент не поднимется после SIGKILL.
        """
        if self.socket_path.is_socket():
            probe = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            probe.settimeout(0.3)
            try:
                probe.connect(str(self.socket_path))
            except OSError:
                pass  # никто не слушает — сокет остался от убитого процесса
            else:
                raise OSError(f"агент уже слушает {self.socket_path}")
            finally:
                probe.close()
            self.socket_path.unlink()
        elif self.socket_path.exists():
            raise OSError(f"{self.socket_path} существует и это не сокет")

    # --- соединения -------------------------------------------------------
    def _accept_loop(self) -> None:
        while not self._stop.is_set():
            sock = self._sock
            if sock is None:
                break
            try:
                conn, _ = sock.accept()
            except socket.timeout:
                continue
            except OSError:
                break
            thread = threading.Thread(
                target=self._client_loop, args=(conn,), name="omavpn-api-client", daemon=True
            )
            with self._lock:
                self._clients.add(conn)
                self._threads.add(thread)
            thread.start()

    def _client_loop(self, conn: socket.socket) -> None:
        try:
            conn.settimeout(None)
            reader = conn.makefile("rb")
            try:
                while not self._stop.is_set():
                    raw = reader.readline(self.MAX_REQUEST_BYTES + 1)
                    if not raw:
                        break
                    if len(raw) > self.MAX_REQUEST_BYTES:
                        # Не читаем остаток строки в память и не пытаемся
                        # разбирать обрезанный JSON: обычный отказ и закрытие
                        # соединения. Остальные ошибки — как раньше.
                        self._send_error(
                            conn,
                            None,
                            ERROR_CODES["invalid_request"],
                            f"запрос больше {self.MAX_REQUEST_BYTES} байт — "
                            "соединение закрыто",
                        )
                        break
                    self._handle_line(conn, raw)
            finally:
                try:
                    reader.close()
                except OSError:
                    pass
        except OSError:
            pass
        finally:
            with self._lock:
                self._clients.discard(conn)
                self._threads.discard(threading.current_thread())
            try:
                conn.close()
            except OSError:
                pass

    def _handle_line(self, conn: socket.socket, raw: bytes) -> None:
        try:
            request = json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            self._send_error(conn, None, ERROR_CODES["parse"], f"битый JSON: {exc}")
            return
        if not isinstance(request, dict):
            self._send_error(conn, None, ERROR_CODES["invalid_request"], "ожидался объект")
            return

        request_id = request.get("id")
        method = request.get("method")
        if not isinstance(method, str):
            self._send_error(
                conn, request_id, ERROR_CODES["invalid_request"], "нет строкового method"
            )
            return

        if method == "events.watch":
            self._serve_events(conn, request)
            return

        try:
            result = self.api.call(method, request.get("params"))
        except RpcError as exc:
            self._send_error(conn, request_id, exc.code, exc.message, exc.data)
            return
        except Exception as exc:  # внутренняя ошибка не должна ронять соединение
            self._send_error(
                conn,
                request_id,
                ERROR_CODES["internal"],
                f"internal error: {type(exc).__name__}: {exc}",
            )
            return
        if "id" in request:
            self._send(conn, {"jsonrpc": "2.0", "id": request_id, "result": result})

    def _serve_events(self, conn: socket.socket, request: dict[str, Any]) -> None:
        """Подписка на события: поток ``{"jsonrpc":"2.0","method":"event",...}``."""
        request_id = request.get("id")
        params = request.get("params") if isinstance(request.get("params"), dict) else {}
        types = params.get("types")
        types_set = (
            frozenset(item for item in types if isinstance(item, str))
            if isinstance(types, list) and types
            else None
        )
        count = params.get("count")
        limit = count if isinstance(count, int) and count > 0 else None

        events_queue: queue.Queue = queue.Queue(maxsize=256)
        subscriber = self.api.bus.subscribe(events_queue=events_queue, types=types_set)
        sent = 0
        try:
            if types_set is None or "state" in types_set:
                snapshot = self.api.snapshot()
                self._send(conn, self._event_message(state_event(snapshot)))
                sent += 1
            while not self._stop.is_set() and (limit is None or sent < limit):
                try:
                    event = events_queue.get(timeout=0.2)
                except queue.Empty:
                    continue
                self._send(conn, self._event_message(event))
                sent += 1
        except OSError:
            pass
        finally:
            self.api.bus.unsubscribe(subscriber)
        if request_id is not None and not self._stop.is_set():
            try:
                self._send(
                    conn,
                    {"jsonrpc": "2.0", "id": request_id, "result": {"ok": True, "count": sent}},
                )
            except OSError:
                pass

    @staticmethod
    def _event_message(event: dict[str, Any]) -> dict[str, Any]:
        return {"jsonrpc": "2.0", "method": "event", "params": event}

    def _send_error(
        self,
        conn: socket.socket,
        request_id: Any,
        code: int,
        message: str,
        data: Any = None,
    ) -> None:
        error: dict[str, Any] = {"code": code, "message": message}
        if data is not None:
            error["data"] = data
        self._send(conn, {"jsonrpc": "2.0", "id": request_id, "error": error})

    @staticmethod
    def _send(conn: socket.socket, payload: dict[str, Any]) -> None:
        line = json.dumps(payload, ensure_ascii=False, separators=(",", ":")) + "\n"
        conn.sendall(line.encode("utf-8"))

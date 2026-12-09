"""Перенос настроек между профилями: экспорт и импорт JSON (Ф5).

Файл переноса содержит только ключи ``config.DEFAULT_SETTINGS``. По умолчанию
секретов в нём нет: адрес подписки — это ключ доступа, и он попадает в файл
лишь с явным ``include_secrets=True``. Строки, похожие на ссылки серверов,
маскируются через :mod:`secrets` даже без этой галочки. Штатная подписка
хранится не в ``settings.json``, а отдельным файлом ``paths.subscription_path``:
при ``include_secrets=True`` она читается оттуда на экспорте и пишется обратно
на импорте — в обе стороны и по тому же явному согласию.

Импорт ничего не ломает при плохом входе:

* до разбора отсекается слишком большой вход (``MAX_BYTES``) и слишком много
  ссылок (``MAX_LINKS``);
* каждый ключ проверяется отдельно тем же ``config.validate_settings``, что и
  обычная запись; мусор уходит в ``skipped`` с причиной;
* перед записью делается копия ``settings.json.bak-<ts>``;
* пустой или битый файл не стирает текущие настройки: нет применённых
  ключей — нет записи.

Сетевых запросов модуль не делает: только работа с локальными файлами через
:mod:`paths` и :mod:`store`, поэтому песочница ``OMAVPN_ROOT`` соблюдается.
"""

from __future__ import annotations

import copy
import json
import os
import re
import time
from typing import Any

from . import config, paths, secrets
from .store import backup_file

__all__ = [
    "FORMAT_VERSION",
    "MAX_BYTES",
    "MAX_LINKS",
    "SECRET_KEYS",
    "export",
    "import_settings",
]

#: Версия формата файла переноса. Импорт понимает только её.
FORMAT_VERSION = 1
APP_NAME = "omavpn"

#: Лимиты из Windows 2.0.2/2.0.3 (G7): больше — отказ, конфиг не трогаем.
MAX_BYTES = 512 * 1024
MAX_LINKS = 500

#: Ключи настроек, в которых лежат доступы к серверам. Без галочки в файл не
#: попадают никогда, при импорте без пометки ``secrets_included`` — тоже.
SECRET_KEYS = ("subscription_url", "subscription")

#: Ссылки серверов: нужны только для подсчёта лимита, а не для разбора.
_LINK_RE = re.compile(
    r"(?:vless|vmess|trojan|ss|ssr|hysteria2|hy2|tuic)://[^\s\"'<>`,;]+",
    re.IGNORECASE,
)

#: Служебные ключи файла, которые не переносятся как настройки.
_META_KEYS = ("schema",)


def _subscription_state(root: str | os.PathLike[str] | None = None) -> tuple[str, str]:
    """Действующий адрес подписки и причина, если файл не прочитан.

    Ленивый импорт ``vpn``: он тянет CLI-обёртки, а этому модулю нужны только
    чтение/запись файла подписки. Никаких подпроцессов здесь не запускается.
    Битый файл не роняет экспорт: адрес пуст, причина уходит в ``warnings``.
    """
    from . import vpn

    result = vpn.subscription_get(root=root)
    if not isinstance(result, dict):
        return "", ""
    url = result.get("url")
    url = url if isinstance(url, str) else ""
    error = "" if result.get("ok", True) else str(result.get("error") or "")
    return url, error


def _canonical_subscription(exported: dict[str, Any]) -> None:
    """Свести подписку в переносе к одному годному ключу ``subscription_url``.

    Старые ``settings.json`` могли хранить адрес дважды: современный
    ``subscription_url`` и legacy-дубль ``subscription``. Оба кандидата
    проверяются тем же валидатором, что и на импорте
    (:func:`_coerce_subscription`), иначе мусор в современном ключе вытеснил
    бы рабочий legacy-адрес, и перенос потерял бы единственную подписку.
    Порядок: ``subscription_url``, затем ``subscription``. Ни один не годится
    — ключей подписки в переносе нет: невалидный адрес не экспортируется.
    """
    legacy = exported.pop("subscription", None)
    modern = exported.pop("subscription_url", None)
    for candidate in (modern, legacy):
        ok, url, _reason = _coerce_subscription(candidate)
        if ok:
            exported["subscription_url"] = url
            return


def _write_subscription(
    url: str,
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Записать подписку атомарно (0600) через тот же путь, что и API.

    ``vpn.subscription_set`` проверяет URL и уважает ``OMAVPN_SUB_URL``;
    результат ``{ok, error}`` возвращается как есть.
    """
    from . import vpn

    return vpn.subscription_set(url, root=root)


def export(
    settings: dict[str, Any],
    include_secrets: bool = False,
    *,
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Собрать переносимый словарь настроек.

    Возвращает ``{version, app, exported_at, secrets_included, settings}``.
    Без ``include_secrets`` убираются ключи из :data:`SECRET_KEYS`, а остальные
    значения проходят :func:`secrets.redact_obj` — ссылки и UUID в файл не
    утекают. С галочкой значения сохраняются как есть: файл равен копии
    доступов, и пользователь должен понимать, что делает.

    Подписка живёт отдельным файлом, а не в ``settings.json``: с галочкой её
    действующий адрес попадает в ``settings.subscription_url``. Без галочки
    файл подписки не читается вовсе. Перенос с секретами содержит не больше
    одного канонического ``subscription_url``: адрес файла главнее, а без
    файла берётся первый годный из ``subscription_url``/legacy
    ``subscription``. Адрес проверяется тем же валидатором, что и на импорте
    (:func:`_coerce_subscription`); невалидный или пустой не экспортируется,
    дубль ``subscription`` в файл не попадает. Если файл подписки не прочитан
    (не UTF-8, нет прав) или содержит невалидный адрес, экспорт не падает:
    оба ключа из старых настроек убираются, он не подтверждён, — а причина
    лежит в ``warnings``.
    """
    source = settings if isinstance(settings, dict) else {}
    exported: dict[str, Any] = {}
    warnings: list[str] = []
    for key, value in source.items():
        if key in _META_KEYS:
            continue
        if not include_secrets and key in SECRET_KEYS:
            continue
        exported[key] = copy.deepcopy(value)
    if include_secrets:
        # Файл — канонический источник: settings.subscription_url из старых
        # файлов остаётся, только если подписки на диске нет.
        subscription, subscription_error = _subscription_state(root)
        if subscription:
            # ``subscription_get`` отдаёт содержимое файла как есть, поэтому
            # проверяем его тем же валидатором, что и импорт: мусор в файле
            # не должен попасть в перенос и сломать ``update``.
            ok, url, reason = _coerce_subscription(subscription)
            # Файл каноничнее настроек: оба ключа из settings убираются,
            # чтобы legacy-дубль не перебил свежий адрес на импорте (он
            # пишет подписку в порядке ключей файла).
            for key in SECRET_KEYS:
                exported.pop(key, None)
            if ok:
                exported["subscription_url"] = url
            else:
                warnings.append(f"подписка в файле невалидна: {reason}")
        elif subscription_error:
            # Один нечитаемый файл подписки не должен отменять экспорт
            # остальных настроек; причина видна в отчёте.
            warnings.append(f"подписка не прочитана: {subscription_error}")
            # Подтвердить адрес нечем, поэтому старый subscription_url (и его
            # дубль subscription) из настроек в файл не попадает: иначе
            # «подписки нет» в warnings соседствовало бы с адресом в settings.
            for key in SECRET_KEYS:
                exported.pop(key, None)
        else:
            # Файла подписки нет, но settings могли прийти из старой версии
            # с двумя ключами. Перенос оставляет один, иначе import_settings
            # запишет их по порядку, и старый адрес перебьёт новый.
            _canonical_subscription(exported)
    else:
        exported = secrets.redact_obj(exported)
    result = {
        "version": FORMAT_VERSION,
        "app": APP_NAME,
        "exported_at": int(time.time()),
        "secrets_included": bool(include_secrets),
        "settings": exported,
    }
    if warnings:
        result["warnings"] = warnings
    return result


def _fail(error: str, **extra: Any) -> dict[str, Any]:
    """Отчёт об отказе: ничего не записано, настройки целы."""
    report = {
        "ok": False,
        "error": error,
        "applied": [],
        "skipped": [],
        "skipped_reasons": {},
        "dropped": [],
        "backup": "",
        "secrets_included": False,
    }
    report.update(extra)
    return report


def _decode(payload: Any) -> tuple[dict[str, Any] | None, int, str]:
    """Разобрать вход и посчитать его размер: ``(data, bytes, error)``.

    Размер считается по UTF-8 до разбора, поэтому огромная строка не
    превращается в дерево объектов. Для готового словаря размер — его
    сериализация; это дороже, но лимит нужен и для вызова из API.
    """
    if isinstance(payload, (bytes, bytearray)):
        raw = bytes(payload)
        if len(raw) > MAX_BYTES:
            return None, len(raw), "payload_too_large"
        try:
            data = json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError, RecursionError):
            # Глубоко вложенный JSON валит парсер по лимиту рекурсии; это
            # такой же негодный вход, как синтаксическая ошибка.
            return None, len(raw), "invalid_json"
        return (data if isinstance(data, dict) else None), len(raw), (
            "" if isinstance(data, dict) else "invalid_payload"
        )
    if isinstance(payload, str):
        raw = payload.encode("utf-8")
        if len(raw) > MAX_BYTES:
            return None, len(raw), "payload_too_large"
        try:
            data = json.loads(payload)
        except (ValueError, RecursionError):
            return None, len(raw), "invalid_json"
        return (data if isinstance(data, dict) else None), len(raw), (
            "" if isinstance(data, dict) else "invalid_payload"
        )
    if isinstance(payload, dict):
        try:
            size = len(
                json.dumps(payload, ensure_ascii=False).encode("utf-8")
            )
        except (TypeError, ValueError, RecursionError):
            return None, 0, "invalid_payload"
        if size > MAX_BYTES:
            return None, size, "payload_too_large"
        return copy.deepcopy(payload), size, ""
    return None, 0, "invalid_payload"


def _count_links(value: Any) -> int:
    """Сколько ссылок серверов внутри значения (рекурсивно по dict/list)."""
    if isinstance(value, str):
        return len(_LINK_RE.findall(value))
    if isinstance(value, dict):
        return sum(_count_links(item) for item in value.values())
    if isinstance(value, (list, tuple)):
        return sum(_count_links(item) for item in value)
    return 0


def _coerce(key: str, value: Any, default: Any) -> tuple[bool, Any, str, int]:
    """Привести значение из файла к типу умолчания.

    Возвращает ``(подходит, значение, причина, отброшено)``. ``отброшено`` —
    сколько элементов списка выкинуто как не-словари.
    """
    if isinstance(default, bool):
        if isinstance(value, bool):
            return True, value, "", 0
        if isinstance(value, int) and value in (0, 1):
            return True, bool(value), "", 0
        if isinstance(value, str):
            text = value.strip().lower()
            if text in ("true", "false"):
                return True, text == "true", "", 0
        return False, None, "ожидалось true/false", 0
    if isinstance(default, int):
        if isinstance(value, bool):
            return False, None, "ожидалось целое число", 0
        if isinstance(value, int):
            return True, value, "", 0
        if isinstance(value, str):
            try:
                return True, int(value.strip()), "", 0
            except ValueError:
                return False, None, "ожидалось целое число", 0
        return False, None, "ожидалось целое число", 0
    if isinstance(default, str):
        if not isinstance(value, str):
            return False, None, "ожидалось строковое значение", 0
        return True, value.strip(), "", 0
    if isinstance(default, list):
        if not isinstance(value, list):
            return False, None, "ожидался список", 0
        kept = [item for item in value if isinstance(item, dict)]
        if value and not kept:
            # Непустой список без единого объекта — это не намеренное «очистить
            # всё», а мусор из чужого файла. Иначе ["Office"] вместо профиля
            # стирал бы рабочие профили; пустой [] по-прежнему очищает.
            return False, None, "в списке нет ни одного объекта", 0
        return True, kept, "", len(value) - len(kept)
    if default is None:
        # ``mtu`` и ``scenario_snapshot``: None — «не задано», иначе тип
        # проверит ``validate_settings``.
        return True, value, "", 0
    return False, None, "неизвестный тип значения", 0


def _coerce_subscription(value: Any) -> tuple[bool, str, str]:
    """Проверить адрес подписки из файла переноса.

    Возвращает ``(подходит, url, причина)``. Проверка та же, что у ручной
    записи подписки: иначе мусор в файле сломал бы ``update`` и автозапуск.
    """
    if not isinstance(value, str):
        return False, "", "ожидалась строковая ссылка подписки"
    from . import vpn

    try:
        return True, vpn.valid_subscription_url(value), ""
    except ValueError as exc:
        return False, "", str(exc)


def _coerce_profiles(value: Any) -> tuple[bool, Any, str, int]:
    """Проверить список профилей из файла переноса.

    Объект — ещё не профиль: ``{}`` раньше проходил проверку списка и затирал
    рабочий профиль вместе с маршрутами. Проверяем каждый элемент как профиль
    (:func:`profiles.validate_import_profile`), запрещаем повторяющиеся ``id``
    и домены. Мусорные не-объекты по-прежнему отбрасываются, но если объектов
    нет вовсе, поле не применяется — как и для ``["Office"]``.
    """
    if not isinstance(value, list):
        return False, None, "ожидался список", 0
    items = [item for item in value if isinstance(item, dict)]
    removed = len(value) - len(items)
    if value and not items:
        return False, None, "в списке нет ни одного объекта", 0
    from . import profiles as profiles_mod

    cleaned: list[dict[str, Any]] = []
    ids: set[str] = set()
    domains: set[str] = set()
    for index, item in enumerate(items):
        try:
            profile = profiles_mod.validate_import_profile(item)
        except profiles_mod.ProfileError as exc:
            return False, None, f"профиль #{index + 1}: {exc}", 0
        profile_id = str(profile["id"])
        if profile_id in ids:
            return False, None, f"id профиля {profile_id!r} повторяется", 0
        ids.add(profile_id)
        for domain in profile.get("domains") or []:
            if domain in domains:
                return False, None, f"домен {domain!r} занят двумя профилями", 0
            domains.add(domain)
        cleaned.append(profile)
    return True, cleaned, "", removed


def _profile_map(items: Any) -> dict[str, dict[str, Any]]:
    result: dict[str, dict[str, Any]] = {}
    if not isinstance(items, list):
        return result
    for item in items:
        if not isinstance(item, dict):
            continue
        profile_id = str(item.get("id") or "").strip()
        if profile_id:
            result[profile_id] = item
    return result


def _routing_signature(profile: Any) -> tuple[tuple[str, ...], str]:
    """Домены и путь профиля в сравнимом виде (регистр и порядок не важны)."""
    if not isinstance(profile, dict):
        return (), ""
    domains = profile.get("domains")
    if not isinstance(domains, list):
        domains = []
    normalized = sorted(
        {str(item).strip().lower() for item in domains if isinstance(item, str)}
    )
    return tuple(normalized), str(profile.get("path") or "").strip().lower()


def _enabled_routing_conflicts(old: Any, new: Any) -> list[str]:
    """Включённые профили, у которых импорт меняет домены или путь.

    Менять маршруты работающего профиля — то же, что ``profile.update``:
    старые и новые оверрайды нельзя различить, поэтому сначала нужно
    выключить профиль. Возвращаем id, чтобы отчёт назвал виновников.
    """
    old_map = _profile_map(old)
    new_map = _profile_map(new)
    conflicts: list[str] = []
    for profile_id, old_profile in old_map.items():
        if not old_profile.get("enabled"):
            continue
        new_profile = new_map.get(profile_id)
        if new_profile is None or not bool(new_profile.get("enabled")):
            continue
        if _routing_signature(old_profile) != _routing_signature(new_profile):
            conflicts.append(profile_id)
    return conflicts


def import_settings(
    settings: dict[str, Any],
    payload: Any,
    *,
    root: str | os.PathLike[str] | None = None,
    routes_locked: bool = False,
) -> dict[str, Any]:
    """Применить файл переноса к текущим настройкам.

    ``settings`` — текущие настройки (как после ``config.load_settings``);
    функция не меняет этот словарь, а пишет результат через
    ``config.save_settings`` под ``root``. ``payload`` — словарь, JSON-строка
    или байты: строки проверяются по размеру до разбора.

    Отчёт: ``ok``, ``applied``, ``skipped`` (+ ``skipped_reasons``),
    ``dropped``, ``backup``, ``secrets_included``, ``links``. Неизвестные
    ключи и значения неверного типа не трогают конфиг. Подписка пишется в
    штатный файл только при пометке ``secrets_included``: без неё ключ
    остаётся в ``skipped``.

    Маршруты включённого профиля менять нельзя: импорт отвечает
    ``profile_active`` с просьбой сначала выключить его (как
    :func:`profiles.update`), иначе старые оверрайды разошлись бы с новым
    списком доменов. Пропавшие и выключенные профили, наоборот, теряют свои
    оверрайды. ``routes_locked=True`` — вызывающий уже держит
    ``state/ctrl.lock`` (API берёт его раньше ``settings.json.lock``, как
    ``omavpn on``).

    ``profiles`` проверяется по элементам: невалидный объект отменяет **всё**
    поле (а не только себя), потому что импорт заменяет список целиком и
    частичный результат стёр бы профили, которых в файле нет. В ``applied``
    попадает только имя ключа ``profiles`` — поэлементного перечня там нет;
    причина отказа — в ``skipped_reasons``.

    Импорт не транзакция на два файла: подписка пишется до ``settings.json``,
    а ``route_overrides.json`` приводится к профилям после сохранения
    настроек. При сбое посередине ``ok=false`` и ``error``/``routes_error``
    называют, что записано, но отката нет — настройки и маршруты остаются
    согласованными по отдельности.
    """
    data, size, error = _decode(payload)
    if data is None:
        return _fail(error or "invalid_payload", size=size)

    if data.get("app") not in (None, APP_NAME):
        return _fail("foreign_format")
    version = data.get("version")
    if (
        isinstance(version, bool)
        or not isinstance(version, int)
        or not 1 <= version <= FORMAT_VERSION
    ):
        return _fail("unsupported_version")

    section = data.get("settings")
    if not isinstance(section, dict):
        return _fail("missing_settings")

    links = _count_links(section)
    if links > MAX_LINKS:
        return _fail("too_many_links", links=links, max_links=MAX_LINKS)

    current = config.normalize_settings(settings)
    old_profiles = [
        copy.deepcopy(item)
        for item in (current.get("profiles") or [])
        if isinstance(item, dict)
    ]
    applied: list[str] = []
    settings_applied: list[str] = []
    changed_keys: list[str] = []
    skipped: list[str] = []
    reasons: dict[str, str] = {}
    dropped: list[str] = []
    subscriptions: list[tuple[str, str]] = []
    # Согласие на секреты — только литерал JSON ``true``. Строка "false",
    # число или любой другой truthy-объект не должны открывать запись подписки.
    now_secret = data.get("secrets_included") is True

    for key, value in section.items():
        name = str(key)
        if name in _META_KEYS:
            skipped.append(name)
            reasons[name] = "служебный ключ"
            continue
        if name in SECRET_KEYS:
            if not now_secret:
                skipped.append(name)
                reasons[name] = "секрет не включён в файл"
                continue
            ok, url, reason = _coerce_subscription(value)
            if not ok:
                skipped.append(name)
                reasons[name] = reason
                continue
            # Файл пишем только после проверки остальных ключей: отчёт не
            # должен обещать подписку, которую не удалось сохранить.
            subscriptions.append((name, url))
            continue
        if name not in config.DEFAULT_SETTINGS:
            skipped.append(name)
            reasons[name] = "неизвестный ключ"
            continue

        if name == "profiles":
            ok, coerced, reason, removed = _coerce_profiles(value)
            if ok:
                unsupported = [
                    str(profile.get("id"))
                    for profile in coerced
                    if profile.get("enabled") and profile.get("process_only")
                ]
                if unsupported:
                    return _fail(
                        "unsupported_process_rules",
                        profiles=sorted(unsupported),
                        hint=(
                            "профиль требует process_name и не может быть "
                            "включён импортом — выключите его и повторите"
                        ),
                        size=size,
                    )
                conflicts = _enabled_routing_conflicts(old_profiles, coerced)
                if conflicts:
                    return _fail(
                        "profile_active",
                        profiles=sorted(conflicts),
                        hint=(
                            "включённый профиль меняет домены или путь — "
                            "сначала выключите его (profile.remove) и "
                            "повторите импорт"
                        ),
                        size=size,
                    )
        else:
            ok, coerced, reason, removed = _coerce(
                name, value, config.DEFAULT_SETTINGS[name]
            )
        if not ok:
            skipped.append(name)
            reasons[name] = reason
            continue

        previous = copy.deepcopy(current.get(name))
        candidate = copy.deepcopy(current)
        candidate[name] = coerced
        try:
            checked = config.validate_settings(candidate)
        except config.SettingsError as exc:
            skipped.append(name)
            reasons[name] = str(exc)
            continue

        current = checked
        applied.append(name)
        settings_applied.append(name)
        if current.get(name) != previous:
            changed_keys.append(name)
        if removed:
            dropped.append(name)

    report: dict[str, Any] = {
        "ok": True,
        "applied": applied,
        "changed_keys": [],
        "skipped": skipped,
        "skipped_reasons": reasons,
        "dropped": sorted(dict.fromkeys(dropped)),
        "backup": "",
        "secrets_included": now_secret,
        "links": links,
        "size": size,
        "routes_removed": [],
        "routes_applied": [],
        "routes_kept": [],
    }
    if not applied and not subscriptions:
        # Пустой или целиком непригодный импорт ничего не пишет: иначе
        # случайный файл «обнулял» бы рабочие настройки.
        report["changed"] = False
        return report

    settings_changed = bool(changed_keys)
    target = paths.settings_path(root)
    backup = ""
    if settings_changed and target.exists():
        try:
            backup = str(backup_file(target))
        except OSError as exc:
            return _fail(f"backup_failed: {exc}", applied=applied, links=links)
    report["backup"] = backup

    for name, url in subscriptions:
        written = _write_subscription(url, root)
        if written.get("ok"):
            applied.append(name)
            if written.get("changed"):
                changed_keys.append(name)
        else:
            skipped.append(name)
            reasons[name] = str(written.get("error") or "подписка не записана")

    if settings_changed:
        try:
            config.save_settings(current, root)
        except (config.SettingsError, OSError) as exc:
            report["ok"] = False
            report["error"] = f"settings.json не записан: {exc}"
            report["applied"] = applied
            report["changed_keys"] = sorted(dict.fromkeys(changed_keys))
            report["changed"] = bool(changed_keys)
            return report

    routes_changed = False
    if "profiles" in settings_applied:
        from . import profiles as profiles_mod

        synced = profiles_mod.reconcile_routes(
            current.get("profiles"), root=root, locked=routes_locked
        )
        routes_changed = bool(synced.get("changed"))
        report["routes_removed"] = list(synced.get("removed") or [])
        report["routes_applied"] = list(synced.get("applied") or [])
        report["routes_kept"] = list(synced.get("kept") or [])
        if not synced.get("ok"):
            report["ok"] = False
            report["error"] = (
                "профили сохранены, но маршруты не приведены к ним: "
                f"{synced.get('error') or 'route_overrides.json'}"
            )
            report["routes_error"] = str(synced.get("error") or "")
    report["applied"] = applied
    report["changed_keys"] = sorted(dict.fromkeys(changed_keys))
    report["changed"] = bool(changed_keys or routes_changed)
    return report


# ``import`` — ключевое слово Python, поэтому функция называется
# import_settings; контракт плана (``transfer.import``) доступен через
# getattr(transfer, "import").
globals()["import"] = import_settings

"""Нормализация режимов маршрутизации (PLAN.md §3, фаза 4, подшаг 4B, D-031).

База — копии tray ``config.py`` (шов 3B №3 в ``xraygeneration``: копии
``ROUTING_MODES``/``DISCORD_VIA_MODES``/``normalise_routing_mode``/
``normalise_discord_via`` заменяются этим модулем). Атомы omavpn —
отдельными именами: словари режимов сторон РАЗНЫЕ по построению
(tray ``blocked/all`` — режим маршрутизации Xray; omarchy ``normal/all`` —
режим настроек VPN), унифицирование сломало бы поведение; различие
документировано и сверяется golden-тестами с обеих сторон (4B).

Модуль минимален сознательно: остальные tray-нормализации config (TUN,
tgws, health-пункты и т.п.) сюда не перенесены — они придут со своими
подшагами (4C health и др.), когда понадобится. Нормализаторы ключей
сценариев новичков (youtube WS / игровой фильтр / telegram) — подшаг 4K
(хвост D-036), в секции в конце файла.
"""

from __future__ import annotations

import re

#: Режимы маршрутизации Xray (tray). Всё остальное при чтении конфига
#: сводится к ``blocked``: неизвестное значение не должно ломать запуск.
ROUTING_MODES = ("blocked", "all")

#: Маршрут Discord (tray): через zapret (обход DPI) или через Xray/VPN.
DISCORD_VIA_MODES = ("zapret", "vpn")


def normalise_routing_mode(value) -> str:
    """Значение ``routing_mode`` из конфига; неизвестное — ``blocked``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in ROUTING_MODES else "blocked"


def normalise_discord_via(value) -> str:
    """Маршрут Discord; без ключа и при мусоре — ``zapret``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in DISCORD_VIA_MODES else "zapret"


# ---- атомы omavpn 4.1.2 (отдельные имена: расхождения сторон — D-031) ----

#: Режимы настроек omarchy: ``normal`` — обычные правила; ``all`` («Максимум»)
#: — весь трафик в туннель. Словарь НЕ совпадает с tray (``blocked/all``).
OMARCHY_ROUTING_MODES = ("normal", "all")


def omarchy_routing_mode(value) -> str:
    """Режим omarchy из значения настроек; мусор → ``normal``.

    Чистая часть omavpn ``routing_mode()`` (чтение настроек и предупреждение
    «один раз на процесс» — прикладные, здесь не перенесены). Отличие от
    tray ``normalise_routing_mode``: словарь ``normal/all`` вместо
    ``blocked/all`` (D-031).
    """
    text = str(value or "").strip().lower()
    return text if text in OMARCHY_ROUTING_MODES else "normal"


def omarchy_discord_via_is_vpn(value) -> bool:
    """Discord через туннель (omarchy): ``discord_via == "vpn"``.

    Чистая часть omavpn ``discord_via_vpn()`` (чтение settings —
    прикладное). Отличие от tray ``normalise_discord_via``: форма bool
    вместо строки режима; умолчанию ``zapret`` — совпадает (D-031).
    YouTube-атом omavpn (``youtube_via_vpn``) сюда не переносится: tray-
    пары у него нет, придёт с подшагом, где понадобится.
    """
    return str(value or "zapret").strip().lower() == "vpn"


# ---- tray-нормализаторы сценариев новичков (подшаг 4K, хвост D-036) --------
#
# Ключи сценариев новичков bypass-tray ``presets.py`` (``_scenario_value``):
# режим YouTube WS, режим и полоса портов игрового фильтра, маршрут
# Telegram. Копия tray ``config.py`` побайтово; ``routing_mode`` уже выше
# (4B). ``GAME_FILTER_RANGE_DEFAULT`` не переносится: нормализаторы его не
# используют (это UI-дефолт, не зависимость сценария).

#: Маршрут Telegram: через Xray (SOCKS5) или через tg-ws-proxy (MTProto).
TELEGRAM_MODES = ("xray", "tgws")

#: Режимы YouTube WS из service.bat 2.0 (utils\youtube_ws.enabled). Без файла
#: service.bat сам включает ``ws-disorder``.
YOUTUBE_WS_MODES = ("disabled", "ws-fake", "ws-disorder", "ws-disorder2")
YOUTUBE_WS_DEFAULT = "ws-disorder"

#: Режимы игрового фильтра (utils\game_filter.enabled): mode=disabled|all|tcp|udp.
GAME_FILTER_MODES = ("disabled", "all", "tcp", "udp")

#: Полоса портов — только цифры, запятые и дефисы (как в service.bat 2.0).
_GAME_FILTER_RANGE_RE = re.compile(r"^[0-9,-]+$")
#: Число порта без ведущих нулей — как шаблон ``[1-9][0-9]*`` в service.bat.
_GAME_FILTER_NUMBER_RE = re.compile(r"[1-9][0-9]*")


def normalise_telegram_mode(value) -> str:
    """Маршрут Telegram; без ключа и при мусоре — ``xray``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in TELEGRAM_MODES else "xray"


def normalise_youtube_ws_mode(value) -> str:
    """Режим YouTube WS; неизвестное значение — ``ws-disorder``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in YOUTUBE_WS_MODES else YOUTUBE_WS_DEFAULT


def normalise_game_filter_mode(value) -> str:
    """Режим игрового фильтра; мусор — ``disabled``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in GAME_FILTER_MODES else "disabled"


def normalise_game_filter(value) -> str:
    """Полоса портов игрового фильтра: цифры, запятые, дефисы.

    Пробелы вырезаются — service.bat делает то же перед проверкой. Всё
    остальное даёт пустую строку: значение уходит в аргументы winws2, где
    мусор опаснее отсутствия настройки.
    """
    if not isinstance(value, str):
        return ""
    text = value.replace(" ", "").strip()
    if not text or not _GAME_FILTER_RANGE_RE.match(text):
        return ""
    for item in text.split(","):
        bounds = item.split("-")
        # service.bat принимает только ``[1-9][0-9]*``: ``0100`` для него мусор.
        if len(bounds) > 2 or not all(
                _GAME_FILTER_NUMBER_RE.fullmatch(part) for part in bounds):
            return ""
        numbers = [int(part) for part in bounds]
        if any(number > 65535 for number in numbers):
            return ""
        if len(numbers) == 2 and numbers[0] > numbers[1]:
            return ""
    return text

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
подшагами (4C health и др.), когда понадобится.
"""

from __future__ import annotations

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

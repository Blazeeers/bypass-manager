"""Готовые сценарии настроек: один клик вместо нескольких переключателей (Ф5).

Сценарий — это только значения реальных ключей ``config.DEFAULT_SETTINGS``:

* ``routing_mode`` — какие маршруты строить (``normal`` — обычные правила,
  ``all`` — весь трафик через VPN);
* ``youtube_via_vpn`` — YouTube через туннель или через обход DPI;
* ``blocked_list_enabled`` — подключать список заблокированных (Re:filter);
* ``discord_via`` — Discord голосом и данными через zapret или VPN;
* ``strict_route`` — строгая маршрутизация (kill switch): без утечек мимо VPN.

Профили, серверы, подписку и пользовательские маршруты сценарий не знает и не
трогает: какие сайты вести через VPN и каким сервером — выбор пользователя.

Модуль чистый: apply возвращает НОВЫЙ словарь (D-050: единый контракт
«чистота + снимок» — переданный словарь не меняется) и ничего не пишет на
диск. Сохранение — дело вызывающего (``api`` зовёт ``save_settings``),
поэтому сценарий можно примерить до нажатия «Сохранить».

Активный сценарий определяется по ``settings.scenario_snapshot`` — снимку
значений, который положил apply. Если пользователь потом поменял один из
ключей руками, active сообщает ``changed=True`` и перечисляет изменённые
ключи; сам снимок при этом не переписывается.

Происхождение (PLAN.md §4, D-022): база — bypass-omarchy 4.1.2
``presets.py``; 5G.2/D-050: логика делегирована ядерным атомам единого
контракта (каталог и семантика — побайтовые копии; литералы ``PRESETS``/
``PRESET_KEYS`` — прикладные константы, дрейф с ядром пиннится тестом).
Ленивый импорт — паттерн 3E: приложение не ломается на импорте без ядра;
``PresetError`` — PEP 562 ``__getattr__`` (идентичность класса с ядром —
``except`` в api.py должен ловить тот же класс).
"""

from __future__ import annotations

from typing import Any

from .config import DEFAULT_SETTINGS

__all__ = [
    "PRESETS",
    "PRESET_KEYS",
    "PresetError",  # noqa: F822 — PEP 562 __getattr__ (идентичность с ядром)
    "presets",
    "get",
    "apply",
    "active",
]


def _core():
    """Атомы сценариев — в ядре (4G/5G.2, D-050: единый контракт
    «чистота + снимок»). Ленивый импорт — паттерн 3E: приложение не
    ломается на импорте без установленного ядра; сценарии без ядра всё
    равно не выполнимы, ImportError поднимется на первом вызове."""
    from bypass_manager.core.domain import presets as core_presets
    return core_presets


def __getattr__(name: str) -> Any:
    # PresetError — идентичность класса с ядром (``except`` в api.py
    # должен ловить тот же класс); модульный уровень — импорт ядра
    # сломал бы ленивость импорта.
    if name == "PresetError":
        return _core().PresetError
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


#: Ключи, которые сценарий имеет право менять. Всё остальное — не его дело.
PRESET_KEYS = (
    "routing_mode",
    "youtube_via_vpn",
    "blocked_list_enabled",
    "discord_via",
    "strict_route",
)

#: Упорядоченный список сценариев. Каждый задаёт полный набор ключей, иначе
#: один и тот же конфиг подходил бы сразу под два сценария и подсветка чипа
#: была бы случайной.
PRESETS: tuple[dict[str, Any], ...] = (
    {
        "id": "just",
        "title": "Просто работает",
        "hint": "Обычный трафик — напрямую; проблемное — через обход DPI и tg-ws. "
                "VPN — только когда обход не справляется. YouTube — через DPI, "
                "не через туннель.",
        "values": {
            "routing_mode": "normal",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "discord_via": "zapret",
            "strict_route": False,
        },
    },
    {
        "id": "max",
        "title": "Максимум",
        "hint": "Весь трафик через VPN, Discord тоже, со строгой маршрутизацией "
                "(kill switch). Максимум надёжности и приватности, дороже по "
                "трафику и скорости.",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": True,
            "discord_via": "vpn",
            "strict_route": True,
        },
    },
)


def presets() -> list[dict[str, Any]]:
    """Копии всех сценариев — вызывающий может править без побочек."""
    return _core().presets(catalog=PRESETS)


def get(preset_id: Any) -> dict[str, Any] | None:
    """Сценарий по id или ``None``."""
    return _core().get(preset_id, catalog=PRESETS)


def apply(settings: dict[str, Any], preset_id: Any) -> dict[str, Any]:
    """Применить сценарий к словарю настроек и запомнить снимок.

    Меняются только ключи сценария; остальные значения (профили, серверы,
    маршруты, подписка) остаются нетронутыми. D-050: apply ЧИСТАЯ —
    ``settings`` не меняется, новый словарь (значения + снимок)
    возвращается в ``"settings"``; сохранение — дело вызывающего.

    Возвращает ``{"ok", "id", "title", "values", "changed", "settings"}``.
    Неизвестный id — ``PresetError``, настройки при этом не тронуты.
    """
    return _core().apply(settings, preset_id, catalog=PRESETS,
                         defaults=DEFAULT_SETTINGS)


def active(settings: dict[str, Any]) -> dict[str, Any]:
    """Активный сценарий и признаки ручной правки.

    Сценарий считается применённым, только если в настройках есть
    ``scenario_snapshot``: сам по себе совпадающий набор значений ещё не
    значит, что его выбрали из списка. Идентификатор ищется по снимку, а
    ``changed`` сравнивает текущие значения со снимком — так правка одного
    ключа не теряет сценарий, но честно показывает «изменено вручную».

    Ничего не бросает: битый снимок — это «сценария нет».
    """
    return _core().active(settings, catalog=PRESETS,
                          defaults=DEFAULT_SETTINGS)

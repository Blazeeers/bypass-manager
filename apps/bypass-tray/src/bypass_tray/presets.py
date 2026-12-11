"""Готовые сценарии настроек: один клик вместо нескольких переключателей.

Сценарий — это только значения реальных ключей ``config.DEFAULTS``.
``xray_routes``, ``xray_links`` и список серверов он не знает и не трогает:
какие сайты вести через VPN и каким сервером — выбор пользователя.

Модуль чистый: :func:`apply` не пишет файлов и не меняет переданный конфиг
(D-050: единый контракт «чистота + снимок» — новый конфиг в ответе
``"settings"``, снимок — ``scenario_snapshot``), поэтому форму настроек
можно менять сценарием до нажатия «Сохранить».
"""

from __future__ import annotations

from .config import DEFAULTS


def _core():
    """Атомы сценариев — в ядре (первый слой: 5G.3/D-050 единый контракт
    «чистота + снимок»; сценарный слой: 4K/5F побайтовые копии, сверены
    живым сравнением с вендоренным оригиналом). Ленивый импорт — паттерн 3E:
    приложение не ломается на импорте без установленного ядра; сценарии без
    ядра всё равно не выполнимы, ImportError поднимется на первом вызове."""
    from bypass_manager.core.domain import presets as core_presets
    return core_presets


def __getattr__(name: str):
    # PresetError — идентичность класса с ядром (D-050: apply бросает
    # ядерный PresetError; вызывающий ловит presets.PresetError);
    # модульный импорт ядра сломал бы ленивость импорта.
    if name == "PresetError":
        return _core().PresetError
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")

#: Упорядоченный список сценариев.
#:
#: ``values`` содержит только ключи из ``config.DEFAULTS``. Каждый сценарий
#: задаёт полный набор «режим + два тумблера»: иначе один и тот же конфиг
#: подходил бы сразу под два сценария и подсветка чипа была бы случайной.
PRESETS: list[dict] = [
    {
        "id": "zapret",
        "title": "Под zapret",
        "hint": "Заблокированное из списка Re:filter идёт через VPN, а YouTube "
                "и Discord остаются под zapret. Так настроено по умолчанию.",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
        },
    },
    {
        "id": "vpn",
        "title": "Всё через VPN",
        "hint": "Весь трафик, кроме РФ и локальной сети, идёт через VPN; YouTube "
                "принудительно через VPN. Общий список заблокированных в этом "
                "режиме не нужен — он выключен.",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": False,
        },
    },
    {
        "id": "telegram",
        "title": "Только Telegram",
        "hint": "Через VPN идут только ваши правила маршрутов — минимум трафика. "
                "Telegram работает через tg-ws-proxy, список заблокированных и "
                "YouTube через VPN выключены.",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": False,
        },
    },
    {
        "id": "max",
        "title": "Максимум обхода",
        "hint": "Всё через VPN и список заблокированных включён. В режиме «всё, "
                "кроме РФ» список и «YouTube через VPN» уже ничего не добавляют — "
                "они остаются включёнными на случай возврата в режим списка.",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": True,
        },
    },
]


def get(preset_id) -> dict | None:
    """Сценарий по id или ``None``."""
    return _core().get(preset_id, catalog=PRESETS)


def title(preset_id) -> str:
    """Название сценария для журнала; неизвестный id — пустая строка."""
    return _core().title(preset_id, catalog=PRESETS)


def apply(cfg: dict, preset_id) -> dict:
    """Применить сценарий: план ``{ok, id, title, values, changed, settings}``.

    D-050: apply ЧИСТАЯ — ``cfg`` не меняется, новый конфиг (значения
    сценария + ``scenario_snapshot``) в ответе ``"settings"``; чужие ключи
    (``xray_routes``, ``xray_links``) переносятся как есть. Неизвестный id —
    ``PresetError`` (раньше: тот же объект ``cfg`` без изменений).
    """
    return _core().apply(cfg, preset_id, catalog=PRESETS, defaults=DEFAULTS)


def active(cfg: dict) -> dict:
    """Активный сценарий по снимку: ``{id, active, changed, changed_keys, values}``.

    D-050: раньше — matching по значениям (id или ``None``); теперь —
    снимок ``scenario_snapshot`` (единый контракт). Ничего не бросает:
    битый снимок — «сценария нет».
    """
    return _core().active(cfg, catalog=PRESETS, defaults=DEFAULTS)


# ---- сценарии для новичков ------------------------------------------------
#
# Второй, независимый слой: сценарий знает про файлы zapret 2.0 (YouTube WS,
# игровой фильтр) и про перезапуск сервисов. ``values`` — по-прежнему только
# ключи ``config.DEFAULTS``; ``files`` — содержимое ``utils\*.enabled``;
# ``restart`` — что перезапустить после применения. Сам сценарий ничего не
# пишет: сохранение, файлы и перезапуск — дело вызывающего.

SCENARIOS: list[dict] = [
    {
        "id": "just",
        "title": "Просто работает",
        "hint": "Заблокированное из списка идёт через VPN, YouTube и Discord "
                "остаются под zapret. Так настроено по умолчанию.",
        "summary": "Список Re:filter через VPN, YouTube и Discord под zapret.",
        "details": {
            "includes": "Список заблокированных, режим YouTube WS, zapret "
                        "без игрового фильтра.",
            "needs": "Установленный zapret и права администратора для службы.",
            "who": "Тем, кто хочет настроить один раз и забыть.",
        },
        "level": "beginner",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "disabled",
            "game_filter_tcp": "",
            "game_filter_udp": "",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": False,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "disabled"},
        "restart": ("zapret",),
        "warn": [],
    },
    {
        "id": "games",
        "title": "Игры",
        "hint": "Игровой фильтр zapret для TCP и UDP: меньше лагов в онлайн-"
                "играх. Часть трафика по-прежнему идёт через VPN.",
        "summary": "Игровой фильтр zapret по TCP и UDP плюс обычный обход.",
        "details": {
            "includes": "Игровой фильтр TCP/UDP 1024–65535, YouTube WS, "
                        "список Re:filter.",
            "needs": "zapret, права администратора; античиты могут мешать "
                     "фильтру.",
            "who": "Онлайн-играм без жёстких античитов вроде Vanguard.",
        },
        "level": "beginner",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "all",
            "game_filter_tcp": "1024-65535",
            "game_filter_udp": "1024-65535",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": False,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "all"},
        "restart": ("zapret",),
        "warn": [
            "Ядерные античиты (Vanguard, Faceit и подобные) конфликтуют с "
            "WinDivert: пока защита активна, игровой фильтр может не работать.",
        ],
    },
    {
        "id": "streams",
        "title": "Стримы",
        "hint": "YouTube под zapret с режимом WS: видео и трансляции идут "
                "стабильнее. Игровой фильтр выключен.",
        "summary": "Обход как «Просто работает»: YouTube WS, игровой фильтр выключен.",
        "details": {
            "includes": "Список Re:filter, режим YouTube WS, игровой фильтр "
                        "выключен — те же значения, что у «Просто работает».",
            "needs": "zapret и права администратора; OBS не видит системный "
                     "прокси — RTMP на порт 1935 пойдёт только через TUN.",
            "who": "Стримерам на YouTube и Discord, которым не нужен RTMP.",
        },
        "level": "beginner",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "disabled",
            "game_filter_tcp": "",
            "game_filter_udp": "",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": False,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "disabled"},
        "restart": ("zapret",),
        "warn": [
            "OBS не умеет системный прокси: RTMP на порт 1935 пойдёт только "
            "через TUN, RTMPS на 443 иногда проходит под zapret.",
        ],
    },
    {
        "id": "max",
        "title": "Максимум",
        "hint": "Весь трафик через полный туннель (TUN), как у обычного VPN-"
                "клиента. zapret при этом выключается — они конфликтуют.",
        "summary": "Весь трафик через TUN; zapret при этом выключается.",
        "details": {
            "includes": "Полный туннель TUN, режим «всё, кроме РФ и локальной "
                        "сети», YouTube через VPN, список Re:filter включён "
                        "про запас.",
            "needs": "Права администратора и рабочий VPN-сервер; TUN "
                     "конфликтует с zapret и гасит его — обход DPI, YouTube "
                     "WS и игровой фильтр не работают.",
            "who": "Тем, кому zapret не помогает и нужен обычный VPN-клиент; "
                   "RTMP OBS идёт только так.",
        },
        "level": "advanced",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "disabled",
            "game_filter_tcp": "",
            "game_filter_udp": "",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": True,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "disabled"},
        # TUN включает app.set_tun_enabled отдельно: перезапуск zapret нужен,
        # чтобы после выключения TUN обход вернулся в прежнее состояние.
        "restart": ("tun", "zapret"),
        "warn": [],
    },
]

#: Значение предупреждения, когда zapret ещё не установлен.
ZAPRET_MISSING_WARNING = "сначала установите zapret"


def get_scenario(scenario_id) -> dict | None:
    """Сценарий по id или ``None``."""
    return _core().tray_get_scenario(scenario_id)


def apply_scenario(cfg: dict, scenario_id) -> dict:
    """Применить сценарий: новый конфиг и что сделать после сохранения.

    Чистая функция: ``cfg`` не меняется, файлы не пишутся. Возвращает
    ``{"cfg", "files", "restart", "changed", "warnings"}``. ``changed`` —
    ключи, чьё значение действительно изменится. ``warnings`` — подсказки
    сценария плюс «сначала установите zapret», если путь пуст.

    ``max`` просит ``tun_enabled=True``; сам TUN включает вызывающий через
    ``app.set_tun_enabled`` (он же гасит zapret) — в ``restart`` для этого
    есть элемент ``"tun"``. Неизвестный id возвращает **тот же** ``cfg``.

    4K/5F: логика — ядро (``tray_apply_scenario`` с швом ``defaults``);
    отсутствующие ключи берутся из ``DEFAULTS`` приложения.
    """
    return _core().tray_apply_scenario(cfg, scenario_id, DEFAULTS)


def scenario_state(cfg: dict) -> dict:
    """Активный сценарий и ключи, которые пользователь поменял руками.

    ``manual`` — ключи из ``scenario_snapshot``, чьё текущее значение уже не
    совпадает с применённым сценарием: по ним панель показывает «изменено».
    Ничего не бросает: без снимка список пуст.

    4K/5F: логика — ядро (``tray_scenario_state`` с швом ``defaults`` —
    ``DEFAULTS`` приложения).
    """
    return _core().tray_scenario_state(cfg, DEFAULTS)

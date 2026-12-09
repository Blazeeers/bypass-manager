"""Сетевая карта дашборда: узлы и фактический путь адресатов (Ф1b).

Чистая функция: только ``state`` и ``settings``, никакой сети и действий.
Модель — ``wan → tun → {direct, dpi, vpn}`` плюс адресаты (YouTube, Discord,
Telegram, заблокированные, пользовательские маршруты) с вычисленным путём.

Путь берётся из фактов снапшота, а не из намерения:

* ``settings.youtube_via_vpn`` — первоклассный флаг; иначе работает обход
  DPI, и путь будет ``dpi`` (а если zapret не активен — ``direct``);
* ``settings.discord_via`` — ``zapret`` → ``dpi``, ``vpn`` → ``vpn``;
* Telegram — по ``routes.telegram_path`` (``proxy`` → ``vpn``, иначе direct);
* заблокированные — Re:filter включён → ``vpn``;
* пользовательские маршруты/оверрайды — по полю ``path`` записи.
"""

from __future__ import annotations

import ipaddress
from typing import Any, Mapping

__all__ = [
    "build_map",
    "classify_domain",
    "entry_path",
    "group_services",
    "normalize_host",
    "registrable_domain",
]

_PATHS = ("direct", "dpi", "vpn")
#: Клиентский путь Telegram (``telegram_path.client`` из CLI) → узел графа.
_TELEGRAM_CLIENT_VIA = {"tgws": "tgws", "socks5": "vpn", "direct": "direct"}
#: В режиме «весь трафик через VPN» эти адресаты идут в туннель, если он поднят.
_ALL_MODE_TARGETS = ("youtube", "discord", "blocked", "telegram")
#: Подписи категорий: домены одной категории в графе идут одной строкой.
_CATEGORY_LABELS = {
    "youtube": "YouTube",
    "yandex": "Яндекс",
    "deepseek": "DeepSeek",
    "tailscale": "Tailscale",
    "max": "MAX",
}
#: Классификатор отдаёт id в пространстве сервисов (``svc:<id>``), а неизвестные
#: домены — в пространстве доменов (``dom:<eTLD+1>``): domain ``steam`` не должен
#: склеиваться с сервисом Steam. У YouTube, Discord и Telegram в графе есть
#: именованные адресаты с простыми id — домены этих сервисов дописываем им.
_NAMED_TARGET_IDS = {
    "svc:youtube": "youtube",
    "svc:discord": "discord",
    "svc:telegram": "telegram",
}

#: Известные сервисы графа: доменный суффикс → ``(id, подпись)``.
#: Таблица локальная (никакой сети и внешних списков): один сервис часто
#: живёт на нескольких регистрируемых доменах — Steam на steampowered.com,
#: steamcommunity.com, steamstatic.com и т.д. Расширяется одной строкой.
#: Сортировка по длине суффикса — чтобы ``steamcdn-a.akamaihd.net`` проверялся
#: раньше более общего правила.
_SERVICE_TABLE: tuple[tuple[str, tuple[str, str]], ...] = tuple(
    sorted(
        (
            # Steam: магазин, сообщество, CDN загрузок и Remote Play.
            ("steampowered.com", ("steam", "Steam")),
            ("steamcommunity.com", ("steam", "Steam")),
            ("steamstatic.com", ("steam", "Steam")),
            ("steamcontent.com", ("steam", "Steam")),
            ("steamusercontent.com", ("steam", "Steam")),
            ("steamcdn-a.akamaihd.net", ("steam", "Steam")),
            # CDN-хосты Remote Play: точечно, не весь akamaihd.net — под ним
            # живут CDN множества чужих сервисов.
            ("steamcommunity-a.akamaihd.net", ("steam", "Steam")),
            ("steam-chat.com", ("steam", "Steam")),
            ("steamserver.net", ("steam", "Steam")),
            # Discord: клиент, голос и CDN.
            ("discord.com", ("discord", "Discord")),
            ("discord.gg", ("discord", "Discord")),
            ("discordapp.com", ("discord", "Discord")),
            ("discordapp.net", ("discord", "Discord")),
            ("discord.media", ("discord", "Discord")),
            ("discordcdn.com", ("discord", "Discord")),
            # Telegram: сайт, короткие ссылки, клиент.
            ("telegram.org", ("telegram", "Telegram")),
            ("telegram.me", ("telegram", "Telegram")),
            ("tdesktop.com", ("telegram", "Telegram")),
            ("t.me", ("telegram", "Telegram")),
            # Игры и лаунчеры из предустановленных профилей.
            ("epicgames.com", ("epic", "Epic Games")),
            ("epicgames.dev", ("epic", "Epic Games")),
            ("fortnite.com", ("epic", "Epic Games")),
            ("unrealengine.com", ("epic", "Epic Games")),
            ("easyanticheat.net", ("epic", "Epic Games")),
            ("ea.com", ("ea", "EA")),
            ("origin.com", ("ea", "EA")),
            ("ubisoft.com", ("ubisoft", "Ubisoft")),
            ("ubi.com", ("ubisoft", "Ubisoft")),
            ("ubisoftconnect.com", ("ubisoft", "Ubisoft")),
            ("blizzard.com", ("battlenet", "Battle.net")),
            ("battle.net", ("battlenet", "Battle.net")),
            ("battlenet.com", ("battlenet", "Battle.net")),
            ("riotgames.com", ("riot", "Riot Games")),
            ("leagueoflegends.com", ("riot", "Riot Games")),
            ("playvalorant.com", ("riot", "Riot Games")),
            ("xbox.com", ("xbox", "Xbox")),
            ("xboxlive.com", ("xbox", "Xbox")),
            ("xboxservices.com", ("xbox", "Xbox")),
            ("twitch.tv", ("twitch", "Twitch")),
            ("ttvnw.net", ("twitch", "Twitch")),
            ("jtvnw.net", ("twitch", "Twitch")),
            ("twitchcdn.net", ("twitch", "Twitch")),
            ("ext-twitch.tv", ("twitch", "Twitch")),
            ("roblox.com", ("roblox", "Roblox")),
            ("rbxcdn.com", ("roblox", "Roblox")),
            ("robloxlabs.com", ("roblox", "Roblox")),
            ("warthunder.com", ("warthunder", "War Thunder")),
            ("gaijinent.com", ("warthunder", "War Thunder")),
            ("warframe.com", ("warframe", "Warframe")),
            ("digitalextremes.com", ("warframe", "Warframe")),
            ("wfcdn.com", ("warframe", "Warframe")),
            ("minecraft.net", ("minecraft", "Minecraft")),
            ("mojang.com", ("minecraft", "Minecraft")),
            ("minecraftservices.com", ("minecraft", "Minecraft")),
            ("binance.com", ("binance", "Binance")),
            ("binance.cloud", ("binance", "Binance")),
            ("coinbase.com", ("coinbase", "Coinbase")),
            ("coinbaseusercontent.com", ("coinbase", "Coinbase")),
        ),
        key=lambda item: len(item[0]),
        reverse=True,
    )
)

#: Двухуровневые публичные зоны, которые встречаются в маршрутах. Это не полный
#: Public Suffix List (его тянуть незачем): только чтобы eTLD+1 не резался
#: посередине зоны вроде ``co.uk``.
_TWO_LEVEL_SUFFIXES = frozenset(
    {
        "co.uk", "org.uk", "ac.uk", "gov.uk", "me.uk",
        "com.au", "net.au", "org.au", "co.nz",
        "co.jp", "ne.jp", "or.jp",
        "com.br", "com.mx", "com.ar", "com.tr", "com.cn", "com.tw", "com.hk",
        "com.sg", "com.my", "co.kr", "co.in", "co.za", "co.il", "com.ua",
        "com.pl", "com.es", "com.it", "co.id", "com.vn", "com.ph", "co.th",
    }
)


def _dict(value: Any) -> dict:
    return value if isinstance(value, dict) else {}


def _bool(value: Any, default: bool = False) -> bool:
    return value if isinstance(value, bool) else default


def _text(value: Any) -> str:
    return "" if value is None else str(value)


def _ip_text(text: str) -> str | None:
    """Канонический вид IP-адреса или ``None``, если это не IP."""
    try:
        return str(ipaddress.ip_address(text))
    except ValueError:
        return None


def _valid_host(host: str) -> bool:
    """Домен без мусора: метки из букв/цифр/дефиса/подчёркивания.

    Буквы — любые: IDN на кириллице и других письменностях не выбрасываем.
    Регистр к этому моменту уже снят.
    """
    if len(host) > 253:
        return False
    labels = host.split(".")
    if any(not label for label in labels):
        return False
    # Четыре числовых метки — заявка на IPv4; невалидный адрес не считаем доменом.
    if len(labels) == 4 and all(label.isdigit() for label in labels):
        return False
    return all(
        len(label) <= 63
        and any(ch.isalnum() for ch in label)
        and all(ch.isalnum() or ch in "-_" for ch in label)
        for label in labels
    )


def _parse_address(value: Any) -> tuple[str, str] | None:
    """Разобрать вход на ``(host, port)``; ``None`` — пустое или битое.

    ``host`` — как ввели (trim, без порта, регистр сохранён), у IPv6 — со
    скобками: так ``_display_host`` вернёт исходное имя, а не punycode.
    Порт отделяем у ``host:port``, ``IPv4:port`` и ``[IPv6]:port``.
    """
    text = _text(value).strip()
    if not text:
        return None
    if text.startswith("["):
        close = text.find("]")
        if close < 0:
            return None
        rest = text[close + 1:]
        if rest and (not rest.startswith(":") or not rest[1:].isdigit()):
            return None
        return text[: close + 1], (rest[1:] if rest else "")
    if text.count(":") == 1:
        host, _, port = text.partition(":")
        if not port.isdigit():
            return None
        return host, port
    if text.count(":") > 1:
        # Голый IPv6: порт без скобок не отделить, проверяем адрес целиком.
        return text, ""
    return text, ""


def _normalize_key(host: str) -> str:
    """Ключ адресата: нижний регистр, канонический IP, битое → ``""``."""
    raw = host.strip()
    if raw.startswith("["):
        return _ip_text(raw[1:-1]) or ""
    raw = raw.strip().strip(".")
    if not raw:
        return ""
    ip = _ip_text(raw)
    if ip is not None:
        return ip
    key = raw.lower()
    if not _valid_host(key):
        return ""
    return key


def _display_host(host: str, key: str) -> str:
    """Имя для показа: исходный регистр/письменность, без порта."""
    if not key:
        return ""
    if host.startswith("["):
        return "[" + key + "]"
    if _ip_text(key) is not None:
        return key
    return host.strip().strip(".")


def _address(value: Any) -> tuple[str, str, str] | None:
    """``(ключ, имя для показа, порт)`` или ``None`` для битого/пустого."""
    parsed = _parse_address(value)
    if parsed is None:
        return None
    host, port = parsed
    key = _normalize_key(host)
    if not key:
        return None
    return key, _display_host(host, key), port


def _address_key(key: str, port: str = "") -> str:
    """Ключ адресата для ``paths``: порт не теряем, IPv6 — в скобках."""
    if not port:
        return key
    host = "[" + key + "]" if ":" in key else key
    return host + ":" + port


def _domain_id(base: str) -> str:
    """id неизвестного домена; IPv6 — в скобках, чтобы не было ``dom:::1``."""
    return "dom:[" + base + "]" if ":" in base else "dom:" + base


def normalize_host(value: Any) -> str:
    """Единая нормализация адресата: trim, lower, снять порт, отбросить битое.

    ``SteamPowered.COM:443`` → ``steampowered.com``;
    ``203.0.113.7:8080`` → ``203.0.113.7``;
    ``[2001:db8::1]:8080`` → ``2001:db8::1``. IDN (``Пример.РФ`` →
    ``пример.рф``) не выбрасываем — только нижний регистр. Порт отделяем у
    ``host:port`` и ``[IPv6]:port``; голый IPv6 не трогаем. Пустое и битое
    (``http://…``, ``host:abc``, ``999.1.1.1``) → ``""``: такие записи не рисуем.
    """
    address = _address(value)
    return address[0] if address else ""


def registrable_domain(domain: Any) -> str:
    """Регистрируемый домен (eTLD+1) без внешнего PSL.

    ``api.steampowered.com:443`` → ``steampowered.com``,
    ``shop.example.co.uk`` → ``example.co.uk``. IP-адрес и односложное имя
    возвращаются как есть: у них нет регистрируемой части.
    """
    text = normalize_host(domain)
    if not text:
        return ""
    if _ip_text(text) is not None:
        return text
    labels = text.split(".")
    if len(labels) < 2:
        return text
    if len(labels) >= 3 and ".".join(labels[-2:]) in _TWO_LEVEL_SUFFIXES:
        return ".".join(labels[-3:])
    return ".".join(labels[-2:])


def _known_service(text: str) -> tuple[str, str] | None:
    """Известный сервис по доменному суффиксу (точка — граница метки)."""
    for suffix, service in _SERVICE_TABLE:
        if text == suffix or text.endswith("." + suffix):
            return service
    return None


def _classify_service(domain: Any) -> tuple[str, str, bool]:
    """``(id, подпись, известен ли сервис)``; третье поле — для подписи.

    id всегда с префиксом пространства: ``svc:<сервис>`` для известных
    сервисов, ``dom:<eTLD+1>`` для остальных. Иначе домен ``steam`` совпал бы
    с id сервиса Steam и склеился с ним.
    """
    text = normalize_host(domain)
    if not text:
        return "", "", False
    labels = text.split(".")
    head = labels[0]
    # YouTube: сам домен, короткие youtu/ytimg/ytstatic и видео-хосты googlevideo.
    if head.startswith(("youtub", "youtu", "ytimg", "ytstatic")) or any(
        part.startswith("googlevideo") for part in labels
    ):
        return "svc:youtube", _CATEGORY_LABELS["youtube"], True
    if (
        any(part.startswith(("yandex", "yastatic")) for part in labels)
        or text == "ya.ru"
        or text.endswith(".ya.ru")
    ):
        return "svc:yandex", _CATEGORY_LABELS["yandex"], True
    if any(part.startswith("deepseek") for part in labels):
        return "svc:deepseek", _CATEGORY_LABELS["deepseek"], True
    if (
        any(part.startswith("tailscale") for part in labels)
        or text == "ts.net"
        or text.endswith(".ts.net")
    ):
        return "svc:tailscale", _CATEGORY_LABELS["tailscale"], True
    if text == "max.ru" or text.endswith(".max.ru"):
        return "svc:max", _CATEGORY_LABELS["max"], True
    known = _known_service(text)
    if known is not None:
        return "svc:" + known[0], known[1], True
    # Неизвестный сервис группируем по eTLD+1: поддомены одного сайта — одна строка.
    base = registrable_domain(text)
    return _domain_id(base), base, False


def _bare_service(category_id: str) -> str:
    """Имя известного сервиса без префикса: ``svc:telegram`` → ``telegram``.

    Префикс ``dom:`` не снимаем: домен ``telegram`` — не сервис Telegram.
    """
    prefix = "svc:"
    return category_id[len(prefix):] if category_id.startswith(prefix) else category_id


def classify_domain(domain: Any) -> tuple[str, str]:
    """Категория домена: ``(category_id, category_label)``, регистр не важен.

    Известный сервис → ``svc:<id>`` (в графе одна строка со счётчиком);
    неизвестный домен → ``dom:<eTLD+1>`` (``api.example.com`` →
    ``dom:example.com``), а одиночный такой домен показывается своим именем.
    """
    category_id, label, _known = _classify_service(domain)
    return category_id, label


def group_services(domains: Any) -> list[dict]:
    """Домены профиля → сервисы в порядке первого появления.

    Профиль в графе раскрывается по клику; его домены показываем строками
    сервисов (``Steam · 3``), а не сплошным списком. Порядок стабилен: как в
    профиле, без сортировки — иначе строки прыгали бы при каждом обновлении.
    Одиночный неизвестный домен остаётся собой (без обёртки-сервиса).
    Повторы (в т.ч. отличающиеся регистром или портом) схлопываются;
    в ``domains`` показываем исходное имя (IDN не превращаем в punycode).
    """
    out: list[dict] = []
    index: dict[str, dict] = {}
    seen: set[str] = set()
    for raw in domains or []:
        address = _address(raw)
        if address is None:
            continue
        key, display, _port = address
        if key in seen:
            continue
        seen.add(key)
        service_id, label, known = _classify_service(key)
        item = index.get(service_id)
        if item is None:
            item = {
                "id": service_id,
                "label": label if known else display,
                "count": 0,
                "domains": [],
            }
            index[service_id] = item
            out.append(item)
        item["domains"].append(display)
        item["count"] = len(item["domains"])
        # У одиночного домена подпись — сам домен; появился второй — eTLD+1.
        if not known and item["count"] > 1:
            item["label"] = registrable_domain(key)
    return out


def entry_path(path: Any) -> str:
    """Нормализовать путь маршрута CLI в один из ``direct/dpi/vpn``."""
    text = _text(path).lower()
    if text in ("proxy", "vpn", "tunnel", "tun"):
        return "vpn"
    if text in ("zapret", "dpi", "bypass"):
        return "dpi"
    return "direct"


def _youtube_path(state: dict, settings: dict, zapret_active: bool) -> tuple[str, str]:
    if _bool(settings.get("youtube_via_vpn"), True):
        return "vpn", "настройка youtube_via_vpn"
    routes = _dict(state.get("routes"))
    current = _dict(routes.get("youtube_path")) or _dict(
        _dict(state.get("direct")).get("youtube")
    )
    if current.get("path"):
        path = entry_path(current["path"])
        reason = _text(current.get("reason")) or "текущий маршрут YouTube"
        if path == "vpn":
            return "vpn", reason
        # YouTube не в туннеле: его ведёт обход DPI, если служба жива.
        return ("dpi" if zapret_active else "direct"), reason
    return ("dpi" if zapret_active else "direct"), "обход DPI"


def _telegram_entry(state: dict) -> dict:
    """Запись о пути Telegram из снапшота: ``routes.telegram_path`` или ``direct.telegram``.

    Обе копии кладёт status.py (одна для графа, другая для карточки); при ручном
    снапшоте бывает только одна.
    """
    routes = _dict(state.get("routes"))
    return _dict(routes.get("telegram_path")) or _dict(
        _dict(state.get("direct")).get("telegram")
    )


def _telegram_path(state: dict, tgws_working: bool | None = None) -> tuple[str, str]:
    current = _telegram_entry(state)
    if entry_path(current.get("now")) == "vpn":
        if _text(current.get("source")).lower() == "socks5":
            return "vpn", "Telegram идёт через SOCKS5 (Xray/VPN)"
        return "vpn", "Telegram идёт через VPN"
    if current.get("now"):
        if tgws_working is False:
            return "direct", "мост tg-ws не проходит проверку Telegram"
        return "direct", "Telegram идёт напрямую (tg-ws)"
    return "direct", "нет данных о пути Telegram"


def _telegram_client(state: dict, tgws_reason: str = "") -> tuple[str, str]:
    """``(telegram_via, telegram_reason)`` — фактический путь клиента Telegram.

    ``client`` пишет CLI по живым соединениям (``ss``): tgws | socks5 | direct.
    Пусто или незнакомое значение — ``unknown``, а не «direct»: по догадке не
    судим. Причина: сперва проба моста, затем источник записи (override/socks5).
    """
    current = _telegram_entry(state)
    client = _text(current.get("client")).lower()
    via = _TELEGRAM_CLIENT_VIA.get(client, "unknown")
    return via, tgws_reason or _text(current.get("source"))


def build_map(
    state: Mapping[str, Any] | None,
    settings: Mapping[str, Any] | None = None,
) -> dict[str, Any]:
    """Собрать узлы, рёбра и адресатов из снапшота. Без сети и без записи."""
    snapshot = state if isinstance(state, Mapping) else {}
    source = settings if isinstance(settings, Mapping) else {}
    vpn = _dict(snapshot.get("vpn"))
    zapret = _dict(snapshot.get("zapret"))
    refilter = _dict(snapshot.get("refilter"))
    routes = _dict(snapshot.get("routes"))

    vpn_on = _text(vpn.get("state")) in ("on", "partial")
    zapret_active = _bool(zapret.get("active"), False)
    # Идёт автоподбор стратегии zapret2: служба обхода на это время
    # остановлена, но это штатная работа, а не выключенный обход.
    zapret_tuning = _bool(zapret.get("testing"), False)
    # Идёт подбор сервера VPN (job vpn.best/vpn.probe): туннель может кратко
    # перезапускаться — в графе показываем это, а не «VPN выключен».
    vpn_selecting = _bool(vpn.get("selecting"), False)
    tgws = _dict(snapshot.get("tgwsproxy"))
    tgws_on = _bool(tgws.get("running"), False)
    # Проба прямого канала приходит из снапшота: сеть здесь не трогаем.
    # None — не проверяли, тогда ведём себя как раньше (мост считается живым).
    tgws_working = tgws.get("working") if isinstance(tgws.get("working"), bool) else None
    tgws_reason = _text(tgws.get("reason"))
    # Фактический клиентский путь Telegram (tgws | vpn | direct | unknown) —
    # аддитивно к path/tg_path: QML-ветку Telegram это не меняет (C5).
    telegram_via, telegram_reason = _telegram_client(snapshot, tgws_reason)
    tun_iface = _text(vpn.get("tun_iface")) or "omavpn0"
    routing_all = _text(source.get("routing_mode")).lower() == "all"

    nodes = [
        {
            "id": "wan",
            "kind": "wan",
            "label": "Интернет",
            "detail": "",
            "active": True,
        },
        {
            "id": "tun",
            "kind": "tun",
            "label": tun_iface,
            "detail": "TUN" if vpn_on else "TUN выключен",
            "active": vpn_on,
        },
        {
            "id": "direct",
            "kind": "direct",
            "label": "Напрямую",
            "detail": "РФ и приватные",
            "active": True,
        },
        {
            "id": "dpi",
            "kind": "zapret",
            "label": "Обход DPI",
            "detail": "подбор стратегии…" if zapret_tuning
            else (_text(zapret.get("strategy")) or "zapret"),
            "active": zapret_active or zapret_tuning,
        },
        {
            "id": "vpn",
            "kind": "vpn",
            "label": "VPN",
            "detail": "подбор сервера…" if vpn_selecting
            else (_text(vpn.get("node_name")) or "auto"),
            "active": vpn_on or vpn_selecting,
        },
    ]
    edges = [
        {"from": "wan", "to": "tun"},
        {"from": "tun", "to": "direct"},
        {"from": "tun", "to": "dpi"},
        {"from": "tun", "to": "vpn"},
    ]

    targets: list[dict] = []
    paths: dict[str, dict] = {}

    def _effective(path: str, target_id: str) -> str:
        """Фактический путь: сперва лёгкий инструмент, VPN — только если он недоступен.

        Правило: для проблемных ресурсов сначала обход DPI (или свой мост —
        tg-ws для Telegram), а VPN берём лишь когда лёгкий инструмент выключен.
        Если недоступно ничего — идём напрямую. Исключение — заблокированные:
        их ведёт Re:filter, а он маршрутизирует через VPN, не через DPI.
        """
        # Пока идёт подбор стратегии, обход DPI остановлен намеренно: показываем
        # задуманный путь, а не «резерв», иначе граф мигал бы на VPN/напрямую.
        if zapret_tuning and path == "dpi":
            return "dpi"
        if vpn_selecting and path == "vpn":
            return "vpn"
        if target_id == "telegram":
            if path == "vpn":
                # Telegram явно настроен через VPN — уважаем.
                if vpn_on:
                    return "vpn"
                # Туннель недоступен: свой мост (tg-ws) приоритетнее обхода DPI.
                # Сломанный мост (проба не проходит) рабочим не считаем.
                if tgws_on and tgws_working is not False:
                    return "direct"
                return "dpi" if zapret_active else "direct"
            if tgws_on and tgws_working is not False:
                return "direct"  # локальный мост: путь «напрямую» через tg-ws
            if zapret_active:
                return "dpi"
            return "vpn" if vpn_on else "direct"
        if target_id == "blocked":
            # Заблокированные ведёт Re:filter: его маршрутизация — туннель
            # (полиси-роутинг Re:filter), а не обход DPI. Поэтому при
            # включённом списке путь только VPN; без туннеля — напрямую.
            if path == "direct":
                return "direct"  # Re:filter выключен — ведём напрямую
            return "vpn" if vpn_on else "direct"
        if path == "direct":
            return "direct"
        if path == "dpi":
            if zapret_active:
                return "dpi"
            return "vpn" if vpn_on else "direct"
        if path == "vpn":
            if vpn_on:
                return "vpn"
            return "dpi" if zapret_active else "direct"
        return "direct"

    def add(target_id: str, label: str, path: str, reason: str, domain: str = "") -> None:
        # Режим «весь трафик через VPN» сильнее обычного резерва: при поднятом
        # туннеле эти адресаты идут только в VPN.
        forced = routing_all and vpn_on and target_id in _ALL_MODE_TARGETS
        intended = "vpn" if forced else (path if path in _PATHS else "direct")
        actual = "vpn" if forced else _effective(intended, target_id)
        if actual != intended:
            reason = f"{reason} (резерв: {actual})"
        item = {
            "id": target_id,
            "label": label,
            "path": actual,
            "intended": intended,
            "reason": reason,
            # Домены категории (по клику в графе); у листовых — пусто.
            # domain_intents — намерение каждого домена по тому же индексу:
            # у одного сервиса домены бывают настроены по-разному, а общий
            # intended берётся у первого и врал бы остальным строкам.
            "domains": [],
            "domain_intents": [],
            "count": 0,
        }
        if domain:
            item["domain"] = domain
            paths[domain] = {"path": item["path"], "reason": reason}
        targets.append(item)

    yt_path, yt_reason = _youtube_path(snapshot, source, zapret_active)
    add("youtube", "YouTube", yt_path, yt_reason)

    discord_via = _text(source.get("discord_via")) or "zapret"
    if discord_via == "vpn":
        add("discord", "Discord", "vpn", "настройка discord_via=vpn")
    else:
        add("discord", "Discord", "dpi", "настройка discord_via=zapret")

    tg_path, tg_reason = _telegram_path(snapshot, tgws_working)
    add("telegram", "Telegram", tg_path, tg_reason)

    if _bool(refilter.get("enabled"), True):
        loaded = _bool(refilter.get("loaded"), False)
        add(
            "blocked",
            "Заблокированные",
            "vpn",
            "Re:filter: список загружен" if loaded else "Re:filter включён, список грузится",
        )
    else:
        add("blocked", "Заблокированные", "direct", "Re:filter выключен")

    # Активные профили (наборы доменных маршрутов) — отдельной строкой в графе.
    # Признак активности: правило с reason="profile:<id>" в маршрутах.
    # pid → {ключ: имя для показа}; дедуп по ключу (регистр/порт), показ — как ввели.
    profile_domains: dict[str, dict[str, str]] = {}
    for entry in list(routes.get("entries") or []) + list(routes.get("overrides") or []):
        if not isinstance(entry, dict):
            continue
        reason = _text(entry.get("reason"))
        if not reason.startswith("profile:"):
            continue
        pid = reason[len("profile:"):]
        address = _address(entry.get("domain"))
        if pid and address is not None:
            key, display, _port = address
            profile_domains.setdefault(pid, {}).setdefault(key, display)

    profiles_out: list[dict] = []
    covered: set[str] = set()
    for item in source.get("profiles") or []:
        if not isinstance(item, dict):
            continue
        pid = _text(item.get("id"))
        if not pid or not _bool(item.get("enabled")):
            continue
        routes_for_pid = profile_domains.get(pid) or {}
        if not routes_for_pid:
            continue
        doms = list(routes_for_pid.values())
        intended = "vpn" if _text(item.get("path")).lower() == "proxy" else "direct"
        path = _effective(intended, f"profile:{pid}")
        covered.update(routes_for_pid)
        profiles_out.append(
            {
                "id": pid,
                "name": _text(item.get("name")) or pid,
                "kind": _text(item.get("kind")),
                "path": path,
                "intended": intended,
                "domains": doms,
                "count": len(doms),
                # Раскрытие профиля: строки сервисов, а не сплошной список
                # доменов. Считается здесь, QML только рисует.
                "services": group_services(doms),
            }
        )

    # Пользовательские маршруты и оверрайды: показываем фактический путь,
    # но группируем домены в СЕРВИСЫ — один target на (сервис, путь),
    # чтобы сервис не расползался по веткам разных путей, а десяток его
    # доменов не занимал десяток строк (Steam: steampowered.com, steamcommunity.com…).
    # Группируем по (сервис, фактический путь): домены одного сервиса могут быть
    # настроены по-разному, поэтому намерение каждого домена храним отдельно в
    # domain_intents — параллельно доменам, индекс в индекс.
    groups: dict[tuple[str, str], dict] = {}
    seen: set[str] = set()
    # Домены внутри группы дедуплицируем по нормализованному ключу, а показываем
    # исходное имя (регистр/IDN). id(item) — потому что target может быть
    # именованным адресатом и жить дольше одного прохода.
    group_domain_keys: dict[int, set[str]] = {}
    # Сервисы, собранные по eTLD+1: одиночный домен подписываем им же, а не
    # обрезанным доменом (``api.example.com`` остаётся собой, пока он один).
    fallback_items: list[dict] = []
    for entry in list(routes.get("entries") or []) + list(routes.get("overrides") or []):
        if not isinstance(entry, dict):
            continue
        address = _address(entry.get("domain"))
        if address is None:
            continue
        key, display, port = address
        # Ключ paths — с портом: два разных порта одного хоста не склеиваются.
        path_key = _address_key(key, port)
        if path_key in seen or key in covered:
            continue
        seen.add(path_key)
        path = entry_path(entry.get("path"))
        reason = _text(entry.get("reason")) or f"маршрут {path}"
        cat_id, cat_label, known = _classify_service(key)
        service = _bare_service(cat_id)
        forced = routing_all and vpn_on and service in _ALL_MODE_TARGETS
        intended = "vpn" if forced else (path if path in _PATHS else "direct")
        actual = "vpn" if forced else _effective(intended, service)
        cat_reason = f"{reason} (резерв: {actual})" if actual != intended else reason
        paths[path_key] = {"path": actual, "reason": cat_reason}
        item = groups.get((cat_id, actual))
        if item is None:
            # Именованный адресат (например, YouTube) уже в списке: домены
            # его сервиса дописываем туда, дубль «YouTube» не плодим.
            named_id = _NAMED_TARGET_IDS.get(cat_id)
            item = next(
                (t for t in targets if t["id"] == named_id and t["path"] == actual),
                None,
            )
            if item is None:
                item = {
                    "id": cat_id,
                    "label": cat_label,
                    "path": actual,
                    "intended": intended,
                    "reason": cat_reason,
                    "domains": [],
                    "domain_intents": [],
                    "count": 0,
                }
                targets.append(item)
                if not known:
                    fallback_items.append(item)
            groups[(cat_id, actual)] = item
        keys = group_domain_keys.setdefault(id(item), set())
        if key not in keys:
            keys.add(key)
            item["domains"].append(display)
            # Намерение домена — рядом с доменом, тем же индексом. Список
            # создаём при необходимости: именованный адресат из add() уже несёт
            # пустой, но не полагаемся на это молча.
            intents = item.get("domain_intents")
            if not isinstance(intents, list):
                intents = []
                item["domain_intents"] = intents
            # Выравниваем по доменам, если счётчики разошлись (защита от
            # рассинхрона: QML читает intent по индексу домена).
            while len(intents) < len(item["domains"]) - 1:
                intents.append(_text(item.get("intended")) or "direct")
            intents.append(intended)
            item["count"] = len(item["domains"])

    # Одиночный домен из eTLD+1-группы показываем им же, как до группировки:
    # имя сервиса появляется, только когда доменов действительно несколько.
    for item in fallback_items:
        if len(item["domains"]) == 1:
            item["label"] = item["domains"][0]

    return {
        "nodes": nodes,
        "edges": edges,
        "targets": targets,
        "paths": paths,
        "profiles": profiles_out,
        "vpn_on": vpn_on,
        "zapret_active": zapret_active,
        "zapret_tuning": zapret_tuning,
        "vpn_selecting": vpn_selecting,
        "tgws_on": tgws_on,
        # Результат пробы прямого канала (из снапшота, не сеть): граф красит
        # ветку tg-ws тревожным цветом, когда мост жив, а Telegram недоступен.
        "tgws_working": tgws_working,
        "tgws_reason": tgws_reason,
        # Куда ходит сам клиент Telegram (по живым соединениям, поле client из
        # `omavpn --json status`): tgws | vpn | direct | unknown. Причина —
        # проба моста, иначе источник записи (override/socks5/...).
        "telegram_via": telegram_via,
        "telegram_reason": telegram_reason,
        "vpn_mode": _text(vpn.get("mode")) or "tun",
        "vpn_server": _text(vpn.get("node_name")) or "",
        "tun_iface": tun_iface,
    }

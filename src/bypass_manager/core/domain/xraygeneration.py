"""Генерация конфига Xray из сервера и режимов (фаза 3, подшаг 3B).

Честное извлечение ``build_config`` и его замыкания зависимостей из
bypass-tray v2.0.3.1 (``xray.py``/``routes.py``/``config.py``): константы,
хелперы, ``BuiltConfig``, нормализация маршрутов и режимов. Метод —
«копирование + переименование импортов» (PLAN.md §9, фаза 2/3).

Швы (отличия ядра от tray, задокументированы в D-026):
1. ``_proxy_targets``: ``servers=None`` → пустой список (в tray — кэш
   ``cached_servers()`` приложения); приложение передаёт свой кэш явно (3E).
2. ``_server_outbound``: ``parse_link`` — из ``core/domain/links`` (ядро);
   эквивалентность tray-парсеру проверена в фазе 0 (скрипт сверки).
3. ``routes.clean_domain``/``normalize_user_domain``/``normalise_routes``/
   ``SERVICE_DOMAINS`` и ``config.normalise_routing_mode``/
   ``normalise_discord_via`` — копии tray ДО Объединения маршрутов фазы 4
   (обе стороны по golden-тестам); копия tray — база tray-стороны.
4. Ленивые ``from . import routes``/``config.*``-вызовы заменены на
   локальные копии этого же модуля.

Золотые сверки — ``tests/test_xraygeneration.py`` (живое сравнение с
tray ``build_config`` на корпусе + юниты).
"""

from __future__ import annotations

import hashlib
import re
import urllib.parse

from .links import parse_link

# ---- константы (bypass-tray xray.py) ----

#: DNS в генерируемом конфиге. DoH по IP не требует системного резолвера,
#: поэтому работает и в сети с фильтрацией DNS; 77.88.8.8 — российский
#: резолвер для direct-доменов (РФ и private остаются напрямую).
DNS_DOH_SERVERS = ("https://1.1.1.1/dns-query", "https://dns.google/dns-query")

DNS_RU_SERVER = "77.88.8.8"

#: IP DoH-серверов: их трафик в конфиге уводится в proxy, то есть DoH идёт
#: внутри туннеля. Домен сервера при этом берётся из ``dns.hosts`` (bootstrap),
#: иначе получился бы цикл «резолвим сервер через туннель к серверу».
DOH_IPS = ("1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4")

#: Живость проверяется большой передачей через поднятый туннель, а не TCP-коннектом
#: и не чтением пары байт: у мёртвого сервера порт 443 открыт, а РКН рвёт
#: соединение после первых ~16 КБ. Эндпоинт Cloudflare отдаёт ровно 256 КБ.
VERIFY_HOST = "speed.cloudflare.com"

#: Что ведём через прокси. YouTube и Discord здесь нет намеренно: их закрывает
#: zapret, и через прокси они только потеряют в скорости.
PROXY_DOMAINS = [
    "domain:instagram.com", "domain:cdninstagram.com",
    "domain:facebook.com", "domain:fb.com", "domain:fbcdn.net",
    "domain:x.com", "domain:twitter.com", "domain:t.co", "domain:twimg.com",
    "domain:tiktok.com", "domain:tiktokcdn.com",
    "domain:reddit.com", "domain:redd.it",
    "domain:linkedin.com", "domain:licdn.com",
    "domain:threads.net", "domain:medium.com", "domain:signal.org",
    # Telegram: клиент, веб-версии и Bot API (api/bot.telegram.org) — через прокси,
    # иначе Bot API блокируется DPI и боты/приём файлов не работают.
    "geosite:telegram",
    "domain:telegram.org", "domain:telegram.me", "domain:telegram.dog",
    "domain:telegram.space", "domain:t.me", "domain:tdesktop.com", "domain:telesco.pe",
    "domain:api.telegram.org", "domain:bot.telegram.org",
    "domain:web.telegram.org", "domain:webk.telegram.org", "domain:webz.telegram.org",
    "domain:bbc.com", "domain:cnn.com", "domain:dw.com",
    "domain:openai.com", "domain:chatgpt.com",
    "domain:anthropic.com", "domain:claude.ai",
]

#: YouTube и Discord: по умолчанию идут напрямую — их закрывает zapret.
#: Флаги у групп разные (``youtube_via_vpn`` и ``discord_via_proxy``),
#: поэтому и списки раздельные: одна группа может уйти в VPN, вторая остаться.
YOUTUBE_STREAM_DOMAINS = [
    "geosite:youtube",
    "domain:youtube.com", "domain:youtu.be", "domain:ytimg.com",
    "domain:googlevideo.com", "domain:youtube-nocookie.com",
    "domain:youtube.googleapis.com",
]

DISCORD_STREAM_DOMAINS = [
    "geosite:discord",
    "domain:discord.com", "domain:discord.gg", "domain:discordapp.com",
    "domain:discordapp.net", "domain:discord.media", "domain:discordcdn.com",
    "domain:gateway.discord.gg",
]

DISCORD_GROUP = (
    "discord.com", "discord.gg", "discordapp.com", "discordapp.net",
    "discord.media", "discordcdn.com", "gateway.discord.gg",
)


# ---- BuiltConfig (bypass-tray xray.py) ----

class BuiltConfig(dict):
    """Конфиг Xray вместе с итогами сборки.

    Обычный ``dict`` (``json.dumps`` и индексация работают как раньше), у
    которого есть ``warnings``. ``build_config`` остаётся чистой функцией: в
    журнал она не пишет, предупреждения возвращает вызывающему.
    """

    def __init__(self, *args, warnings: list[str] | None = None, **kwargs):
        super().__init__(*args, **kwargs)
        self.warnings: list[str] = list(warnings or [])


# ---- маршруты: копия bypass-tray routes.py (до слияния фазы 4) ----

#: Префиксы правил Xray, которые нельзя превращать в имя хоста.
_KEEP_PREFIXES = ("geosite:", "geoip:", "full:", "regexp:", "keyword:", "ext:")

_REGEX_PREFIXES = ("regexp:", "ext:")

#: Домены сервисов для эскалации надзирателя: когда серверы кончились,
#: YouTube/Discord/Telegram уводятся через VPN оверрайдом маршрута.
SERVICE_DOMAINS: dict[str, tuple[str, ...]] = {
    "youtube": ("youtube.com", "youtu.be", "ytimg.com", "googlevideo.com",
                "youtube-nocookie.com", "youtube.googleapis.com"),
    "discord": ("discord.com", "discord.gg", "discordapp.com", "discordapp.net",
                "discord.media", "discordcdn.com", "gateway.discord.gg"),
    "telegram": ("telegram.org", "telegram.me", "telegram.dog", "t.me",
                 "tdesktop.com", "telesco.pe", "api.telegram.org",
                 "web.telegram.org"),
}

def clean_domain(value: str) -> str:
    """Имя домена: без схемы, пути, порта, ведущего «*.» и пробелов.

    ``geosite:``/``full:``/``regexp:`` и подобные префиксы Xray отдаются как
    есть — это не имена хостов.
    """
    text = str(value or "").strip()
    if not text:
        return ""
    if text.lower().startswith(_KEEP_PREFIXES):
        return text
    if text.lower().startswith("domain:"):
        text = text[len("domain:"):].strip()
    if "://" in text:
        try:
            text = urllib.parse.urlsplit(text).hostname or ""
        except ValueError:
            text = text.split("://", 1)[1]
    for separator in ("/", "?", "#"):
        text = text.split(separator, 1)[0]
    text = text.strip().strip(".").lower()
    if text.startswith("*."):
        text = text[2:]
    host, _, port = text.rpartition(":")
    if host and port.isdigit():
        text = host
    return text.strip().strip(".").lower()

def normalize_user_domain(value: str) -> str:
    """Домен пользовательского правила в каноническом виде.

    Снимаются схема, путь, ``*.`` и ``www.``, приводится регистр. Служебные
    префиксы Xray сохраняются: ``geosite:/domain:/full:/keyword:/geoip:`` —
    целиком в нижнем регистре, у ``regexp:/ext:`` — только префикс, шаблон не
    трогаем. Кириллические домены переводятся в punycode.
    """
    text = str(value or "").strip()
    if not text:
        return ""
    lowered = text.lower()
    if lowered.startswith(_REGEX_PREFIXES):
        prefix, _, payload = text.partition(":")
        return f"{prefix.lower()}:{payload.strip()}"
    name = clean_domain(text)
    if not name:
        return ""
    if name.lower().startswith(_KEEP_PREFIXES):
        return name.lower()
    if name.startswith("www."):
        name = name[4:]
    name = name.strip().lower()
    try:
        name.encode("ascii")
    except UnicodeEncodeError:
        try:
            name = name.encode("idna").decode("ascii")
        except UnicodeError:
            return name
    return name

def normalise_routes(source) -> dict[str, dict]:
    """Правила ``xray_routes`` в едином виде: ``{домен: {"route", "server"}}``.

    Читаются обе схемы: строка ``"direct"|"proxy"`` (старый файл) и объект
    ``{"route": ..., "server": ...}``. Принимает и сам словарь правил, и
    конфиг целиком (``{"xray_routes": ...}``) — им пользуются все читатели:
    ``user_routes``, ``xray.build_config`` и ``xray._proxy_bypass_list``.

    Домены нормализованы и не повторяются; при конфликте побеждает direct.
    У direct сервер отбрасывается: напрямую он не нужен. Пустая строка и
    не-строка в ``server`` читаются как ``None``. Запись с неизвестным
    ``route`` (и объект без него) пропускается — так вёл себя прежний
    ``user_routes``, и на этом держатся и тесты, и окно настроек.
    """
    if isinstance(source, dict) and isinstance(source.get("xray_routes"), dict):
        mapping = source["xray_routes"]
    elif isinstance(source, dict):
        mapping = source
    else:
        return {}
    result: dict[str, dict] = {}
    for raw, value in mapping.items():
        name = normalize_user_domain(raw)
        if not name:
            continue
        server = None
        if isinstance(value, dict):
            route = str(value.get("route") or "").strip().lower()
            server = value.get("server")
        else:
            route = str(value).strip().lower()
        if route not in ("direct", "proxy"):
            # Мусор в значении не становится правилом: молчаливый пропуск —
            # прежнее поведение, его проверяет smoke-тест.
            continue
        if route == "direct" or not isinstance(server, str):
            server = None
        if isinstance(server, str):
            server = server.strip() or None
        previous = result.get(name)
        if previous is not None:
            # Тот же домен после нормализации: direct сильнее, иначе первое
            # правило остаётся — как было со списками direct/proxy.
            if previous["route"] == "direct" or route != "direct":
                continue
        result[name] = {"route": route, "server": server}
    return result


# ---- режимы: копия bypass-tray config.py (до слияния фазы 4) ----

#: Режимы маршрутизации Xray. Всё остальное при чтении конфига сводится к
#: ``blocked``: неизвестное значение не должно ломать запуск.
ROUTING_MODES = ("blocked", "all")

#: Маршрут Discord: через zapret (обход DPI) или через Xray/VPN.
DISCORD_VIA_MODES = ("zapret", "vpn")

def normalise_routing_mode(value) -> str:
    """Значение ``routing_mode`` из конфига; неизвестное — ``blocked``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in ROUTING_MODES else "blocked"

def normalise_discord_via(value) -> str:
    """Маршрут Discord; без ключа и при мусоре — ``zapret``."""
    mode = str(value).strip().lower() if isinstance(value, str) else ""
    return mode if mode in DISCORD_VIA_MODES else "zapret"


# ---- хелперы генерации (bypass-tray xray.py) ----

def _server_identity(server: dict) -> str:
    """Чем один сервер отличается от другого: ссылка, иначе адрес с портом."""
    server = server or {}
    link = str(server.get("link") or "").strip()
    if link:
        return link
    return f"{server.get('host') or ''}:{server.get('port') or 0}"

def _server_tag(server: dict) -> str:
    """Устойчивый тег outbound: имя слагами плюс хеш опознания сервера.

    Хеш берётся от ссылки (или адреса), а не от порядка правил: тег не
    меняется, когда правила добавляют, удаляют или переставляют.
    """
    server = server or {}

    def slugify(value: str) -> str:
        return (re.sub(r"[^0-9a-zA-Z._-]+", "-", str(value or ""))
                .strip("-.").lower()[:24])

    slug = slugify(server.get("name") or "")
    if not any(ch.isalpha() for ch in slug):
        # Кириллическое имя схлопывается в цифры/дефисы: берём хост, он ASCII.
        slug = slugify(server.get("host") or "") or slug
    digest = hashlib.sha1(_server_identity(server).encode("utf-8")).hexdigest()[:6]
    return f"proxy-{slug or 'server'}-{digest}"

def _find_server(name: str, servers: list[dict]) -> dict | None:
    """Сервер из списка по имени: точное совпадение, затем без регистра."""
    wanted = str(name or "").strip()
    if not wanted:
        return None
    rows = [row for row in (servers or []) if isinstance(row, dict)]
    for row in rows:
        if str(row.get("name") or "").strip() == wanted:
            return row
    lowered = wanted.casefold()
    for row in rows:
        if str(row.get("name") or "").strip().casefold() == lowered:
            return row
    return None

def _server_outbound(row: dict) -> dict | None:
    """Outbound сервера из строки списка: готовый или разобранный из ссылки."""
    outbound = (row or {}).get("outbound")
    if isinstance(outbound, dict) and outbound:
        return dict(outbound)
    link = str((row or {}).get("link") or "").strip()
    if not link:
        return None
    try:
        parsed = parse_link(link)
    except (ValueError, KeyError, TypeError):
        # Битая ссылка в кеше серверов — не повод не поднять прокси.
        return None
    outbound = parsed.get("outbound")
    return dict(outbound) if isinstance(outbound, dict) else None

def _is_ip_like(name: str) -> bool:
    """Адрес или его маска (``127.*``, ``::1``), а не домен."""
    if ":" in name or "/" in name:
        return True
    return bool(re.fullmatch(r"[\d.*]+", name))

def _normalise_domains(values: list[str] | None) -> list[str]:
    """Чистые домены без повторов; служебные префиксы Xray сохраняются."""

    seen: set[str] = set()
    result: list[str] = []
    for value in values or []:
        key = clean_domain(value)
        if not key or key in seen:
            continue
        seen.add(key)
        result.append(key)
    return result

def _domain_rule(domain: str) -> str:
    """Правило Xray для домена: голое имя получает префикс ``domain:``."""
    text = str(domain or "").strip()
    if not text:
        return ""
    if ":" in text and text.split(":", 1)[0] in (
        "domain", "geosite", "geoip", "full", "regexp", "keyword", "ext"
    ):
        return text
    return f"domain:{text}"

def _proxy_targets(rules: dict[str, dict], current: dict,
                   servers: list[dict] | None
                   ) -> tuple[dict[str, str], dict[str, dict], list[str]]:
    """Куда вести proxy-правила с указанным сервером.

    Возвращает ``(тег по домену, лишние outbounds по тегу, предупреждения)``.
    Правила без сервера и правила с текущим сервером сюда не попадают: их
    ведёт обычный тег ``proxy`` — ровно как до появления схемы v2. Один
    сервер на несколько правил даёт один outbound: ключ — опознание сервера.
    """
    wanted = [(domain, str(info.get("server") or "").strip())
              for domain, info in (rules or {}).items()
              if info.get("route") == "proxy" and info.get("server")]
    if not wanted:
        return {}, {}, []
    # Шов: в tray здесь кэш cached_servers() приложения; ядро получает
    # список явно (3E).
    rows = servers if servers is not None else []
    current_identity = _server_identity(current)
    tags: dict[str, str] = {}
    outbounds: dict[str, dict] = {}
    warnings: list[str] = []
    resolved: dict[str, dict | None] = {}
    for domain, name in wanted:
        if name not in resolved:
            resolved[name] = _find_server(name, rows)
        row = resolved[name]
        outbound = _server_outbound(row) if row is not None else None
        if row is None or outbound is None:
            warnings.append(
                f"правило {domain}: сервер «{name}» не найден — веду через текущий")
            continue
        if _server_identity(row) == current_identity:
            continue
        tag = _server_tag(row)
        tags[domain] = tag
        if tag not in outbounds:
            outbound["tag"] = tag
            outbounds[tag] = outbound
    return tags, outbounds, warnings

def _dns_section(server_host: str = "", hosts: dict | None = None,
                 direct_domains: list[str] | None = None) -> dict:
    """DNS-секция Xray: DoH для внешнего мира, direct — через 77.88.8.8.

    ``hosts`` — bootstrap-IP сервера (``{имя: [ip]}``), полученные до старта
    туннеля. Без них Xray резолвил бы адрес прокси через DoH, который сам
    уходит в прокси, — цикл. Если bootstrap не удался, домен сервера всё
    равно добавляется к российскому (прямому) резолверу.

    ``direct_domains`` — домены, которые маршрутизируются напрямую. Их DNS
    тоже идёт к прямому 77.88.8.8, а не в туннельный DoH: при мёртвом сервере
    иначе перестали бы резолвиться прямые сайты (и DNS утекал бы в туннель).
    """
    hosts_map: dict[str, list[str]] = {}
    for host, values in (hosts or {}).items():
        name = str(host or "").strip()
        ips = [str(ip).strip() for ip in (values or []) if str(ip).strip()]
        if name and ips:
            hosts_map[name] = ips
    ru_domains = ["geosite:category-ru", "geosite:private"]
    for domain in _normalise_domains(direct_domains):
        # DNS-секция понимает domain/full/geosite; ext/regexp — нет.
        if domain.startswith(("ext:", "regexp:", "keyword:")):
            continue
        rule = _domain_rule(domain)
        if rule and rule not in ru_domains:
            ru_domains.append(rule)
    server_host = str(server_host or "").strip()
    if (server_host and not _is_ip_like(server_host)
            and server_host not in hosts_map):
        ru_domains.append(f"domain:{server_host}")
    section: dict = {
        "servers": [{"address": DNS_RU_SERVER, "domains": ru_domains}]
        + [{"address": address} for address in DNS_DOH_SERVERS],
        "queryStrategy": "UseIPv4",
    }
    if hosts_map:
        section["hosts"] = hosts_map
    return section

def _ordered_outbounds(server: dict, mode: str,
                       extra: list[dict] | None = None) -> list[dict]:
    """Outbounds с маршрутом по умолчанию первым (catch-all правила нет).

    ``extra`` — серверы из правил «домен → свой сервер»: они идут после
    текущего и до ``block``, поэтому первый outbound остаётся маршрутом по
    умолчанию, а порядок direct/прочего не меняется.
    """
    direct = {"tag": "direct", "protocol": "freedom"}
    proxy = server["outbound"]
    order = [proxy, direct] if mode == "all" else [direct, proxy]
    return order + list(extra or []) + [
        {"tag": "block", "protocol": "blackhole"}]


# ---- генерация (bypass-tray xray.py) ----

def build_config(server: dict, port: int, extra_domains: list[str] | None = None,
                 stream_via_proxy: bool = False,
                 direct_domains: list[str] | None = None,
                 user_routes: dict | None = None,
                 blocked_rule: str | None = None,
                 routing_mode: str = "blocked",
                 servers: list[dict] | None = None,
                 current_server: dict | None = None,
                 dns_hosts: dict | None = None,
                 priority_proxy_domains: list[str] | None = None,
                 droute_port: int = 10819,
                 discord_via_proxy: bool = False,
                 discord_via: str = "zapret",
                 stream_fallback: bool = False,
                 game_via_proxy: bool = False,
                 tun_enabled: bool = False,
                 xray_stats_port: int = 10085) -> dict:
    """Конфиг Xray: локальный прокси + маршрутизация.

    Маршрут по умолчанию задаёт **первый outbound** — catch-all правила в
    ``routing.rules`` нет. Режим ``routing_mode``:

    * ``blocked`` — ``direct`` первым: через сервер идёт только перечисленное;
    * ``all`` — сервер первым: через прокси идёт всё, что не поймано явными
      правилами (РФ, ``private`` и пользовательские ``direct`` остаются
      напрямую выше по списку правил).

    Порядок правил:
    1) пользовательские direct, 2) пользовательские proxy, 3) audit direct
    (только вне ``all``), 4) proxy-оверрайды сервисов и аудита,
    5) YouTube/Discord напрямую (если не резервный режим и не ``all``),
    6) встроенный список заблокированных ``blocked_rule`` через прокси,
    7) IP-подсети Telegram (``geoip:telegram``) через прокси — выше РФ,
    8) РФ/private напрямую.

    ``stream_via_proxy`` уводит в прокси только YouTube, ``discord_via_proxy`` —
    только Discord. ``stream_fallback`` — резервный режим (zapret не работает):
    тогда в прокси идут обе группы. ``game_via_proxy`` — игровой режим: inbound
    ``droute`` идёт в прокси безусловно (игра WARNO подменяет ``version.dll``,
    чтобы её TCP+UDP шли через SOCKS). ``tun_enabled`` — полный туннель: DNS
    из TUN (порт 53) уходит в outbound ``dns``, то есть в DoH-секцию Xray, а
    не прямым UDP-запросом мимо VPN.

    Preset перебивает РФ-direct (среди заблокированных есть российские
    домены), но пользовательские правила и YouTube/Discord остаются выше.

    Правила ``user_routes`` читаются обеих схем: v1 (строка) и v2 (объект с
    ``server``). Правило proxy со своим сервером получает отдельный outbound
    с устойчивым тегом, и правило указывает на него. Правила без сервера, с
    текущим сервером и с неизвестным сервером идут через ``proxy`` — как
    раньше. ``servers`` — список серверов (по умолчанию ``cached_servers()``),
    ``current_server`` — поднятый сейчас (по умолчанию ``server``).
    ``dns_hosts`` — bootstrap-IP домена сервера для ``dns.hosts``: так адрес
    прокси известен без запроса через сам туннель.
    Неизвестный сервер попадает в ``BuiltConfig.warnings``, а не в журнал:
    писать их — дело вызывающего.
    """

    mode = normalise_routing_mode(routing_mode)
    if tun_enabled:
        # Полный туннель: маршрут по умолчанию обязан быть proxy. В режиме
        # blocked первый outbound — direct, и под TUN (0.0.0.0/0) собственный
        # direct-выход Xray снова попадает в перехват и зацикливается.
        mode = "all"

    rules_map = normalise_routes(user_routes or {})
    user_direct = [name for name, info in rules_map.items()
                   if info["route"] == "direct"]
    user_proxy = [name for name, info in rules_map.items()
                  if info["route"] == "proxy"]
    if tun_enabled:
        # Пользовательские direct-правила под TUN тоже зациклились бы —
        # в полном туннеле всё, кроме private, идёт через proxy.
        user_direct = []
    # «Через кого» для proxy-правил со своим сервером: тег по домену плюс
    # отдельные outbounds. Пусто — всё через текущий сервер, как раньше.
    proxy_tags, extra_outbounds, warnings = _proxy_targets(
        rules_map, current_server or server, servers)

    proxy_domains = list(PROXY_DOMAINS)
    # YouTube и Discord решаются своими флагами: включённый YouTube не должен
    # утягивать за собой Discord. Резервный режим отправляет в прокси обе группы.
    # ``discord_via="zapret"`` сильнее эскалации: застрявший в overrides
    # discord→proxy иначе снова утащил бы голос в туннель.
    discord_zapret = normalise_discord_via(discord_via) == "zapret"
    if discord_zapret:
        def _not_discord(entry: str) -> bool:
            name = _normalise_domains([entry])
            return not name or name[0] not in DISCORD_GROUP

        extra_domains = [d for d in (extra_domains or []) if _not_discord(d)]
        priority_proxy_domains = [d for d in (priority_proxy_domains or [])
                                  if _not_discord(d)]
    youtube_proxied = bool(stream_via_proxy or stream_fallback)
    discord_proxied = bool(discord_via_proxy or stream_fallback
                           or not discord_zapret)
    game_proxied = bool(game_via_proxy)
    if youtube_proxied:
        proxy_domains += YOUTUBE_STREAM_DOMAINS
    if discord_proxied:
        proxy_domains += DISCORD_STREAM_DOMAINS
    proxy_domains += [d for d in (extra_domains or []) if d]
    user_direct_set = set(user_direct)
    user_proxy_set = set(user_proxy)
    audit_direct = [
        d for d in _normalise_domains(direct_domains)
        if d not in user_direct_set and d not in user_proxy_set
    ]
    if mode == "all":
        # В режиме "all" прямой маршрут аудита уводит трафик мимо VPN. Файл
        # мог остаться от сессии в "blocked", поэтому защищаемся здесь, а не
        # только при записи. Пользовательские direct выше — это осознанный
        # выбор, их не трогаем.
        audit_direct = []
    audit_direct_set = set(audit_direct)
    stream_direct = []
    if mode != "all":
        # В режиме "all" YouTube/Discord не исключение: иначе «всё, кроме РФ»
        # оставляло бы их на прямом канале мимо VPN.
        direct_stream = []
        if not youtube_proxied:
            direct_stream += YOUTUBE_STREAM_DOMAINS
        if not discord_proxied:
            direct_stream += DISCORD_STREAM_DOMAINS
        stream_direct = [
            d for d in _normalise_domains(direct_stream)
            if d not in user_direct_set and d not in user_proxy_set
            and d not in audit_direct_set
        ]
    proxy_keys = [
        d for d in _normalise_domains(proxy_domains)
        if d not in user_direct_set and d not in user_proxy_set
        and d not in audit_direct_set
    ]
    # Оверрайды аудита/эскалации (routes.proxy_domains) должны срабатывать
    # раньше stream_direct, иначе youtube→proxy — no-op. Но их нельзя ставить
    # выше РФ-правил как весь proxy-список: российские сайты обязаны остаться
    # напрямую. Поэтому приоритетное подмножество вынимается из proxy_keys.
    priority_keys = [
        d for d in _normalise_domains(priority_proxy_domains or [])
        if d not in user_direct_set and d not in user_proxy_set
        and d not in audit_direct_set
    ]
    priority_set = set(priority_keys)
    if priority_set:
        proxy_keys = [d for d in proxy_keys if d not in priority_set]
    rules = [{
        # Droute (Discord/игра) — отдельный SOCKS-inbound. При выключенном
        # пользователем zapret его TCP+UDP идут в туннель, иначе напрямую.
        # В резервном режиме — тоже в туннель, как и доменный маршрут Discord.
        # Игровой режим WARNO не ждёт zapret: в прокси всегда.
        "type": "field", "inboundTag": ["droute"],
        "outboundTag": "proxy" if (discord_proxied or game_proxied) else "direct",
    }, {
        # Проверка живости качает с VERIFY_HOST через локальный прокси. В
        # обычном режиме маршрут по умолчанию — direct, и без этого правила
        # verify мерил бы прямой канал (и врал). В TUN правило лишь дублирует
        # default proxy, но гарантирует тот же путь при смене списков.
        "type": "field", "outboundTag": "proxy",
        "domain": [_domain_rule(VERIFY_HOST)],
    }]
    if not tun_enabled:
        # Bot API Telegram не должен уходить напрямую даже если попал в
        # direct-списки (аудит/пользователь): health и бот тогда получают
        # TimeoutError. В TUN это дублировало бы default proxy.
        rules.append({
            "type": "field", "outboundTag": "proxy",
            "domain": ["domain:api.telegram.org"],
        })
    if tun_enabled:
        # В TUN UDP-сессии через SOCKS душат сокеты (WSAENOBUFS), а DNS —
        # самый частый источник. Отвечаем на любые запросы :53 внутри Xray
        # его же DoH-апстримами, не гоняя UDP через tun2socks.
        rules.insert(0, {
            "type": "field", "port": "53", "outboundTag": "dns",
        })
    if user_direct:
        rules.append({
            "type": "field", "outboundTag": "direct",
            "domain": [_domain_rule(d) for d in user_direct],
        })
    if user_proxy:
        groups: dict[str, list[str]] = {}
        for name in user_proxy:
            groups.setdefault(proxy_tags.get(name, "proxy"), []).append(name)
        # "proxy" первым: он и стоял здесь до схемы v2, приоритет не меняется.
        for tag in sorted(groups, key=lambda item: (item != "proxy", item)):
            rules.append({
                "type": "field", "outboundTag": tag,
                "domain": [_domain_rule(d) for d in groups[tag]],
            })
    if audit_direct:
        rules.append({
            "type": "field", "outboundTag": "direct",
            "domain": [_domain_rule(d) for d in audit_direct],
        })
    # Оверрайды «через VPN» — выше stream_direct: иначе запись
    # youtube→proxy была бы no-op, потому что direct-правило с
    # geosite:youtube/domain:youtube.com сработало бы первым.
    if priority_keys:
        rules.append({
            "type": "field", "outboundTag": "proxy",
            "domain": [_domain_rule(d) for d in priority_keys],
        })
    if stream_direct:
        # YouTube и Discord закрывает zapret — мимо VPN.
        rules.append({
            "type": "field", "outboundTag": "direct",
            "domain": [_domain_rule(d) for d in stream_direct],
        })
    if blocked_rule:
        # Встроенный список Re:filter — через VPN; выше стоят свои правила,
        # YouTube/Discord и аудит direct.
        rules.append({
            "type": "field", "outboundTag": "proxy",
            "domain": [str(blocked_rule)],
        })
    rules.append({
        # Telegram Desktop в MTProto ходит на IP дата-центров без домена,
        # поэтому доменные правила (в том числе geosite:telegram) его не ловят
        # и трафик уходит в direct, где DPI рвёт соединение. Правило по IP
        # обязано стоять выше geoip:ru: часть подсетей Telegram — российские.
        "type": "field", "outboundTag": "proxy",
        "ip": ["geoip:telegram"],
    })
    if tun_enabled:
        # Полный туннель: напрямую оставляем ТОЛЬКО приватные адреса (LAN,
        # loopback). Российские ресурсы идут через VPN — иначе их direct-выход
        # снова попадёт в перехват TUN и зациклится.
        rules += [
            {"type": "field", "outboundTag": "direct",
             "domain": ["geosite:private"]},
            {"type": "field", "outboundTag": "direct",
             "ip": ["geoip:private"]},
        ]
    else:
        rules += [
            # Российские сервисы и локальная сеть — всегда напрямую.
            {"type": "field", "outboundTag": "direct",
             "domain": ["geosite:category-ru", "geosite:private"]},
            {"type": "field", "outboundTag": "direct",
             "ip": ["geoip:ru", "geoip:private"]},
        ]
    # Общий proxy-список: встроенные домены, доп. домены и аудит. Стоит после
    # РФ-правил (как и раньше), приоритетные оверрайды уже ушли выше.
    rules.append({
        "type": "field", "outboundTag": "proxy",
        "domain": [_domain_rule(d) for d in proxy_keys],
    })
    # DoH-серверы по IP — в туннель. Правило последнее: доменные правила выше
    # его не задевают, а bootstrap-IP сервера лежит в ``dns.hosts``.
    if DOH_IPS:
        rules.append({
            "type": "field", "outboundTag": "proxy",
            "ip": list(DOH_IPS),
        })
    # Если сервис уже уведён через VPN приоритетным оверрайдом, его DNS тоже
    # должен идти через DoH, а не к прямому 77.88.8.8. Иначе direct-DNS
    # остаётся в списке из stream_direct и противоречит маршруту.
    dns_excluded = set(priority_set)
    if priority_set:
        for service, domains in SERVICE_DOMAINS.items():
            if any(domain in priority_set for domain in domains):
                dns_excluded.add(f"geosite:{service}")
    dns_direct = [
        d for d in (user_direct + audit_direct + stream_direct)
        if d not in dns_excluded
    ]
    # API-инбаунд (StatsService) обязан уходить в собственный outbound ``api``:
    # это служебный обработчик Xray, а не прокси-маршрут. Правило ставим первым
    # — оно ловит только inboundTag "api" и остальные правила не задевает.
    try:
        stats_port = int(xray_stats_port or 10085)
    except (TypeError, ValueError):
        stats_port = 10085
    rules.insert(0, {
        "type": "field", "inboundTag": ["api"], "outboundTag": "api",
    })
    built = {
        "log": {"loglevel": "warning", "access": "none"},
        # Счётчики трафика для StatsService: без них xray api statsquery
        # возвращает пустой список, и скорость VPN считать не из чего.
        "stats": {},
        "policy": {
            "levels": {"0": {
                "statsUserUplink": True, "statsUserDownlink": True}},
            "system": {
                "statsInboundUplink": True, "statsInboundDownlink": True},
        },
        "api": {"tag": "api", "services": ["StatsService"]},
        "dns": _dns_section(str(server.get("host") or ""), dns_hosts,
                            dns_direct),
        "inbounds": [{
            # Служебный inbound API: только loopback, порт из конфига
            # (``xray_stats_port``). Через него xray api statsquery читает
            # накопительные счётчики трафика.
            "tag": "api",
            "listen": "127.0.0.1",
            "port": stats_port,
            "protocol": "dokodemo-door",
            "settings": {"address": "127.0.0.1"},
        }, {
            "tag": "in",
            "listen": "127.0.0.1",
            "port": int(port),
            "protocol": "mixed",          # SOCKS и HTTP на одном порту
            "settings": {"udp": True, "auth": "noauth"},
            "sniffing": {"enabled": True, "destOverride": ["http", "tls"]},
        }, {
            # Отдельный SOCKS для Droute: только локально, TCP+UDP.
            "tag": "droute",
            "listen": "127.0.0.1",
            "port": int(droute_port),
            "protocol": "socks",
            "settings": {"auth": "noauth", "udp": True},
        }],
        # ВАЖНО: первый outbound — маршрут по умолчанию. В "blocked" это
        # `direct`, в "all" — сервер: явные правила выше в списке всё равно
        # отправляют РФ/private и пользовательские direct напрямую.
        "outbounds": _ordered_outbounds(
            server, mode,
            [extra_outbounds[tag] for tag in sorted(extra_outbounds)])
        + ([{"tag": "dns", "protocol": "dns",
             "settings": {"nonIPQuery": "drop"}}] if tun_enabled else []),
        "routing": {
            # В TUN — AsIs: Xray не резолвит сам по IP, DNS приложений
            # перехватывает правило :53 → dns и отвечает DoH-апстримами.
            "domainStrategy": "AsIs" if tun_enabled else "IPIfNonMatch",
            "rules": rules,
        },
    }
    # В полном туннеле DNS приложений (UDP 53 на любой адрес) отвечает
    # outbound `dns` через DoH (1.1.1.1, dns.google из dns.servers), а не
    # UDP-сессии через SOCKS: те душили сокеты (WSAENOBUFS) и давали
    # «client handshake: EOF». Системный DNS адаптера при этом не важен.
    return BuiltConfig(built, warnings=warnings)


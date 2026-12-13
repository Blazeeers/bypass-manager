"""Маршрутная доменная логика (PLAN.md фаза 4, подшаг 4B, D-031).

База — чистые функции ``routes.py`` bypass-tray v2.0.3.1 (шов 3B №3 в
``xraygeneration``: «копия tray — база tray-стороны»): копия без
переписывания, заменяет копии в ``xraygeneration`` (4B). Атомы omavpn 4.1.2
(``norm_domain``/``valid_domain``/разбор ``route_overrides``) — отдельными
функциями с собственными именами: стороны расходятся ПОСТРОЕНИЕМ, не багом
(документировано ниже), жёсткое унифицирование сломало бы поведение обоих
приложений.

Расхождения сторон (D-031, не унифицируются):
* нормализация домена: tray ``clean_domain`` вытаскивает хост из URL/порта/
  ``*.`` и хранит префиксы Xray; omarchy ``norm_domain`` — простой strip
  (строка «https://x.com/path» у tray → ``x.com``, у omarchy — как есть);
* валидация: tray ``is_valid_domain`` чинит и объясняет причину (IDN/
  punycode, метки, длина); omarchy ``valid_domain`` строго отклоняет без
  молчаливой починки (урок omarchy: «почти домен» в ``domain_suffix``
  sing-box молча не совпал бы);
* хранилища: tray ``xray_routes`` {домен: route/server} (v1 строка, v2
  объект) vs omarchy ``route_overrides.json`` {домен: {path, reason, ts}} —
  разные модели данных, общие только атомы нормализации;
* миграционная форма оверрайдов ({домен, path, reason, since} списком) —
  в ``core/domain/migrate.py`` (4A); здесь — рантайм-форма omarchy
  (словарь {path, reason, ts}).

Зависимости: только stdlib (``urllib.parse``, ``re``) — чистый домен.
I/O-часть tray routes (проб/TLS/аудит/файлы оверрайдов/снимки) — в
приложении до фазы 5; сюда не переносится.
"""

from __future__ import annotations

import ipaddress
import re
import urllib.parse

#: Что проверяем по умолчанию. YouTube/Discord здесь нет намеренно: их закрывает
#: zapret, а резервный режим включает сам Xray.
DEFAULT_DOMAINS = [
    "api.deepseek.com",
    "api.telegram.org",
    "instagram.com",
    "huggingface.co",
    "github.com",
    "yandex.ru",
]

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

#: Префиксы правил Xray, которые нельзя превращать в имя хоста.
_KEEP_PREFIXES = ("geosite:", "geoip:", "full:", "regexp:", "keyword:", "ext:")


def _ip_form(text: str) -> str:
    """IP-адрес или сеть (CIDR) в канонической форме; пусто, если не IP.

    Аудит c2dbaa8, R05: путь нормализации раньше резал всё после слеша и
    числовой суффикс после двоеточия — ``192.0.2.0/24`` терял маску и
    становился одним адресом, ``2001:db8::1`` превращался в ``2001:db8:``
    (Xray отвергал такой конфиг с кодом 23). Адрес и сеть распознаются
    через ``ipaddress`` ДО разбора URL и возвращаются без изменений.
    """
    candidate = text
    if "://" in candidate:
        try:
            candidate = urllib.parse.urlsplit(candidate).hostname or ""
        except ValueError:
            candidate = candidate.split("://", 1)[1]
    if not candidate:
        return ""
    try:
        return str(ipaddress.ip_address(candidate))
    except ValueError:
        pass
    try:
        return str(ipaddress.ip_network(candidate, strict=False))
    except ValueError:
        return ""


def clean_domain(value: str) -> str:
    """Имя домена: без схемы, пути, порта, ведущего «*.» и пробелов.

    ``geosite:``/``full:``/``regexp:`` и подобные префиксы Xray отдаются как
    есть — это не имена хостов. IP-адрес и сеть (CIDR) распознаются до
    разбора URL и сохраняются целиком (аудит c2dbaa8, R05).
    """
    text = str(value or "").strip()
    if not text:
        return ""
    if text.lower().startswith(_KEEP_PREFIXES):
        return text
    ip_form = _ip_form(text)
    if ip_form:
        return ip_form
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


_REGEX_PREFIXES = ("regexp:", "ext:")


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


def is_valid_domain(value: str) -> tuple[bool, str]:
    """Проверяет пользовательское правило и объясняет причину отказа."""
    text = str(value or "").strip()
    if not text:
        return False, "Укажите домен"
    lowered = text.lower()
    if lowered.startswith(_REGEX_PREFIXES):
        _prefix, _, payload = text.partition(":")
        return (True, "") if payload.strip() else (False, "Похоже, это не домен")
    if lowered.startswith(_KEEP_PREFIXES):
        _prefix, _, payload = lowered.partition(":")
        return (True, "") if payload.strip() else (False, "Похоже, это не домен")
    # Аудит c2dbaa8, R05: IP-адрес и сеть (CIDR) — валидное правило Xray
    # (поле ``ip``); валидатор и нормализатор должны согласованно их
    # признавать, иначе импорт словаря правил расходился бы с окном настроек.
    if _ip_form(text):
        return True, ""
    host = normalize_user_domain(text)
    if not host or "://" in host:
        return False, "Похоже, это не домен"
    try:
        host.encode("ascii")
    except UnicodeEncodeError:
        try:
            host = host.encode("idna").decode("ascii")
        except UnicodeError:
            return False, "Не удалось преобразовать домен (IDN)"
    if "." not in host or ".." in host or " " in host or "/" in host:
        return False, "Похоже, это не домен"
    labels = host.split(".")
    allowed = set("abcdefghijklmnopqrstuvwxyz0123456789-")
    if any(len(label) > 63 or label.startswith("-") or label.endswith("-")
           or any(ch not in allowed for ch in label) for label in labels):
        return False, "Похоже, это не домен"
    if (len(host) > 253 or len(labels[-1]) < 2
            or not any(ch.isalpha() for ch in labels[-1])):
        return False, "Похоже, это не домен"
    return True, ""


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


def routes_payload(routes_map: dict, servers: dict | None = None) -> dict:
    """``xray_routes`` из формы настроек: строка без сервера, объект с ним.

    Обратная сторона ``normalise_routes``. Без сервера правило пишется
    строкой — файл остаётся понятным прежним версиям, — а правило proxy со
    своим сервером становится объектом ``{"route", "server"}``. Неизвестный
    маршрут и пустой домен отбрасываются, как и при чтении.
    """
    payload: dict = {}
    for raw, route in (routes_map or {}).items():
        name = normalize_user_domain(raw)
        route = str(route or "").strip()
        if not name or route not in ("direct", "proxy"):
            continue
        server = None
        if route == "proxy" and isinstance(servers, dict):
            value = servers.get(name, servers.get(raw))
            if isinstance(value, str) and value.strip():
                server = value.strip()
        if server:
            payload[name] = {"route": "proxy", "server": server}
        else:
            payload[name] = route
    return payload


def user_routes(cfg: dict) -> tuple[list[str], list[str]]:
    """Пользовательские правила из ``xray_routes``: (direct, proxy).

    Домены нормализованы и не повторяются; при конфликте побеждает direct.
    Схема v2 разбирается той же ``normalise_routes``, что и в конфиге Xray.
    """
    rules = normalise_routes(cfg or {})
    direct = [name for name, info in rules.items() if info["route"] == "direct"]
    proxy = [name for name, info in rules.items() if info["route"] == "proxy"]
    return direct, proxy


def decide(direct_ok: bool, proxy_ok: bool) -> str:
    """Маршрут домена, когда прокси точно проверялся."""
    if direct_ok:
        return "direct"
    if proxy_ok:
        return "proxy"
    return "broken"


def decide_route(direct_ok: bool, proxy_checked: bool, proxy_ok: bool) -> str:
    """Трёхзначная логика: без проверки прокси провал напрямую — «unknown».

    «broken» ставится только когда точно известно, что не работает ни один
    путь: иначе выключенный прокси записал бы все домены как сломанные.
    """
    if direct_ok:
        return "direct"
    if not proxy_checked:
        return "unknown"
    return "proxy" if proxy_ok else "broken"


def _is_stream_domain(name: str, blocked: set[str]) -> bool:
    """Домен относится к YouTube/Discord (включая поддомены)."""
    return any(name == item or name.endswith("." + item) for item in blocked)


# ---- атомы omavpn 4.1.2 (отдельные имена: расхождения сторон — D-031) ----

#: Регулярка домена sing-box ``domain_suffix`` (omavpn ``DOMAIN_RE``).
DOMAIN_RE = re.compile(r"^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,62}$")

#: Допустимые пути оверрайда (omavpn ``ROUTE_PATHS``).
ROUTE_PATHS = ("proxy", "direct")


def omarchy_norm_domain(value: str) -> str:
    """Нормализация домена omarchy: простой strip без извлечения хоста.

    Копия omavpn ``norm_domain`` (однострочная). Отличие от tray
    ``clean_domain`` документировано в докстринге модуля: URL/порт/``*.``
    здесь НЕ обрабатываются — omarchy-сторона передаёт сюда уже
    нормализованные пользователем значения и строго валидирует их ниже.
    """
    return value.strip().strip(".").lower()


def omarchy_valid_domain(domain: str) -> bool:
    """Годится ли строка в domain_suffix sing-box — БЕЗ молчаливой починки.

    Проверяется то, что ввёл пользователь: регистр и пробелы по краям прощаем,
    точку в конце FQDN — тоже, но ведущую точку и пустые метки (`..example.com`,
    `a..b`) отклоняем. Раньше `norm_domain` срезал точки и `..example.com`
    превращался в `example.com`: опечатка выглядела как успешная команда, а
    `domain_suffix` в sing-box — не regex, и «почти домен» молча не совпал бы.
    """
    dom = str(domain).strip().lower()
    if not dom or ".." in dom or dom.startswith("."):
        return False
    return bool(DOMAIN_RE.fullmatch(dom.rstrip(".")))


def parse_route_overrides(raw, notes: list[str]) -> dict:
    """Разбор ``route_overrides.json`` omarchy в рантайм-форму.

    Копия разбора из omavpn ``route_overrides()`` (читание файла —
    прикладное, здесь — чистый разбор): короткая форма ``{"домен": "proxy"}``
    разворачивается в ``{"path": ...}``; не-объекты и неизвестные пути —
    заметка и пропуск; ``ts`` приводится к int (мусор — 0). Отличие от
    оригинала: ``warn`` заменён на список ``notes`` (как в ``xrayconfig``,
    D-024), текст заметок — без префикса имени файла (он прикладной).
    """
    if not isinstance(raw, dict):
        # Текст как в omavpn route_overrides(), минус префикс имени файла
        # (он прикладной): golden-сверка отбрасывает префикс у оригинала.
        notes.append("ожидался объект «домен → оверрайд» — игнорирую")
        return {}
    result: dict = {}
    for key, value in raw.items():
        dom = omarchy_norm_domain(str(key))
        if not dom:
            continue
        if isinstance(value, str):  # короткая форма: {"домен": "proxy"}
            value = {"path": value}
        if not isinstance(value, dict):
            notes.append(f"оверрайд {dom} не объект — пропускаю")
            continue
        path = str(value.get("path") or "").strip().lower()
        if path not in ROUTE_PATHS:
            notes.append(f"у {dom} неизвестный путь {path!r} — пропускаю")
            continue
        try:
            ts = int(value.get("ts") or 0)
        except (TypeError, ValueError):
            ts = 0
        result[dom] = {"path": path,
                       "reason": str(value.get("reason") or "").strip(),
                       "ts": ts}
    return result

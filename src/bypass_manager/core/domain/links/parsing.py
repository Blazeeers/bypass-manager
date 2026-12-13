"""Чистый разбор ссылок: vless/vmess/trojan/ss, base64-подписки, JSON.

Порт парсинга из ``bypass_tray/xray.py`` (источник правды о поведении до
миграции). Функции не делают I/O и не логируют: ошибка — исключение
``ValueError`` с русским текстом; саму ссылку не печатаем — в ней пароль/id.
"""

from __future__ import annotations

import base64
import json
import re
import urllib.parse

#: Поддерживаемые схемы ссылок. socks/socks5/shadowsocks — надмножество из
#: монолита omavpn (``_SHARE_PARSERS``, фаза 3, подшаг 3A.2, D-025): там же
#: ``shadowsocks`` — алиас ``ss``.
SUPPORTED_SCHEMES = ("vless", "vmess", "trojan", "ss", "shadowsocks",
                     "socks", "socks5")

#: Схема, которые ядро сознательно не разбирает (из ``SHARE_LINK_UNSUPPORTED``
#: монолита): в ``parse_share_links`` попадают в список неподдерживаемых.
SHARE_LINK_UNSUPPORTED = {"hysteria2", "hy2", "hysteria", "tuic",
                          "wireguard", "wg"}

#: Разделитель нескольких ссылок в одной строке. Режем только там, где после
#: запятой/точки с запятой начинается новая ссылка: запятая во фрагменте
#: («#Сервер, Германия») остаётся частью имени.
_LINK_SEPARATOR = re.compile(
    r"[,;]\s*(?=(?:shadowsocks|socks5|socks|vless|vmess|trojan|ss)://)",
    re.IGNORECASE)


def _b64_text(value: str) -> str:
    """Мягко декодирует base64: мусор и битые данные дают пустую строку.

    Подписки приходят и обычным текстом, и base64 (иногда urlsafe, без
    выравнивания), поэтому ошибка разбора здесь — рядовой случай, а не сбой.
    """
    raw = "".join((value or "").split())
    if not raw:
        return ""
    raw = raw.replace("-", "+").replace("_", "/")
    raw += "=" * (-len(raw) % 4)
    try:
        return base64.b64decode(raw).decode("utf-8", "replace")
    except (TypeError, ValueError):
        return ""


def _json_name(item: dict) -> str:
    """Имя JSON-сервера: remarks/name/ps/tag, служебные теги не считаются."""
    for key in ("remarks", "name", "ps", "tag"):
        value = str(item.get(key) or "").strip()
        if value and value not in ("proxy", "direct", "block", "api"):
            return value
    return ""


def _json_host(host: str) -> str:
    """Адрес для ссылки: IPv6 — в квадратных скобках."""
    host = str(host or "").strip()
    if ":" in host and not host.startswith("["):
        return f"[{host}]"
    return host


def _json_first(value, fallback: dict) -> dict:
    """Первый словарь списка (``vnext``/``servers``/``users``), иначе fallback."""
    if isinstance(value, list) and value and isinstance(value[0], dict):
        return value[0]
    return fallback


def _json_stream_query(item: dict) -> dict[str, str]:
    """Параметры query ссылки из ``streamSettings`` outbound Xray."""
    stream = item.get("streamSettings")
    stream = stream if isinstance(stream, dict) else {}
    network = str(stream.get("network") or "tcp").strip() or "tcp"
    security = str(stream.get("security") or "none").strip() or "none"
    query: dict[str, str] = {"type": network, "security": security}
    tls = stream.get("tlsSettings")
    tls = tls if isinstance(tls, dict) else {}
    reality = stream.get("realitySettings")
    reality = reality if isinstance(reality, dict) else {}
    if tls:
        if tls.get("serverName"):
            query["sni"] = str(tls["serverName"])
        if tls.get("fingerprint"):
            query["fp"] = str(tls["fingerprint"])
        alpn = tls.get("alpn")
        if isinstance(alpn, list) and alpn:
            query["alpn"] = ",".join(str(value) for value in alpn)
    if reality:
        if reality.get("serverName"):
            query["sni"] = str(reality["serverName"])
        if reality.get("fingerprint"):
            query["fp"] = str(reality["fingerprint"])
        if reality.get("publicKey"):
            query["pbk"] = str(reality["publicKey"])
        if reality.get("shortId"):
            query["sid"] = str(reality["shortId"])
    if network == "ws":
        ws = stream.get("wsSettings")
        ws = ws if isinstance(ws, dict) else {}
        query["path"] = str(ws.get("path") or "/")
        headers = ws.get("headers")
        host = (headers or {}).get("Host") if isinstance(headers, dict) else None
        if host:
            query["host"] = str(host)
    elif network in ("xhttp", "httpupgrade"):
        # issue #3 ревью, I03: path/host/mode xhttp и httpupgrade раньше не
        # переносились в query — ссылка их теряла, и обратный разбор собирал
        # outbound с дефолтами (path=/, host=адрес узла, mode пропал).
        settings = stream.get(f"{network}Settings")
        settings = settings if isinstance(settings, dict) else {}
        query["path"] = str(settings.get("path") or "/")
        if settings.get("host"):
            query["host"] = str(settings["host"])
        if network == "xhttp" and settings.get("mode"):
            query["mode"] = str(settings["mode"])
    elif network == "grpc":
        grpc = stream.get("grpcSettings")
        grpc = grpc if isinstance(grpc, dict) else {}
        if grpc.get("serviceName"):
            query["serviceName"] = str(grpc["serviceName"])
    return query


def _json_link(protocol: str, userinfo: str, host: str, port,
               query: dict[str, str], name: str) -> str:
    """Ссылка ``vless``/``trojan`` из полей JSON: userinfo@host:port?query#name."""
    fragment = "#" + urllib.parse.quote(name) if name else ""
    params = urllib.parse.urlencode(query) if query else ""
    return (f"{protocol}://{userinfo}@{_json_host(host)}:{port}"
            + (f"?{params}" if params else "") + fragment)


def _json_server_link(item: dict) -> str | None:
    """Одна запись JSON (outbound Xray или плоский сервер) → ссылка."""
    protocol = str(item.get("protocol") or item.get("type") or "").strip().lower()
    if protocol == "shadowsocks":
        protocol = "ss"
    if protocol not in SUPPORTED_SCHEMES:
        return None
    settings = item.get("settings")
    settings = settings if isinstance(settings, dict) else {}
    name = _json_name(item)

    if protocol == "vless":
        node = _json_first(settings.get("vnext"), item)
        user = _json_first(node.get("users"), node)
        host = node.get("address") or item.get("address")
        port = node.get("port") or item.get("port")
        uid = (user.get("id") or user.get("uuid")
               or item.get("id") or item.get("uuid"))
        if not (host and port and uid):
            return None
        query = _json_stream_query(item)
        flow = user.get("flow") or node.get("flow") or item.get("flow") or ""
        if flow:
            query["flow"] = str(flow)
        return _json_link("vless", urllib.parse.quote(str(uid)), host, port,
                          query, name)

    if protocol == "vmess":
        node = _json_first(settings.get("vnext"), item)
        user = _json_first(node.get("users"), node)
        host = node.get("address") or item.get("address")
        port = node.get("port") or item.get("port")
        uid = user.get("id") or item.get("id")
        if not (host and port and uid):
            return None
        stream = item.get("streamSettings")
        stream = stream if isinstance(stream, dict) else {}
        tls = stream.get("tlsSettings")
        tls = tls if isinstance(tls, dict) else {}
        ws = stream.get("wsSettings")
        ws = ws if isinstance(ws, dict) else {}
        grpc = stream.get("grpcSettings")
        grpc = grpc if isinstance(grpc, dict) else {}
        headers = ws.get("headers")
        header_host = (headers or {}).get("Host") if isinstance(headers, dict) else ""
        security = str(stream.get("security") or "none")
        net = str(stream.get("network") or "tcp")
        # Аудит c2dbaa8, I03: поле пути берётся ПО ВИДУ ТРАНСПОРТА — для ws
        # это wsSettings.path, для grpc — grpcSettings.serviceName. Раньше
        # путь читался из настроек WebSocket независимо от транспорта, и
        # VMess c grpc терял имя сервиса gRPC.
        if net == "grpc":
            path_value = str(grpc.get("serviceName") or "")
        else:
            path_value = str(ws.get("path") or "")
        payload = {
            "v": "2", "ps": name, "add": str(host), "port": str(port),
            "id": str(uid),
            "aid": str(user.get("alterId") or 0),
            "scy": str(user.get("security") or "auto"),
            "net": net,
            "type": "none",
            "host": str(header_host or ""),
            "path": path_value,
            "tls": "" if security == "none" else security,
            "sni": str(tls.get("serverName") or ""),
            "fp": str(tls.get("fp") or "chrome"),
        }
        alpn = tls.get("alpn")
        if isinstance(alpn, list) and alpn:
            payload["alpn"] = ",".join(str(value) for value in alpn)
        encoded = base64.b64encode(
            json.dumps(payload, ensure_ascii=False).encode("utf-8")).decode("ascii")
        return "vmess://" + encoded

    if protocol == "trojan":
        node = _json_first(settings.get("servers"), item)
        host = node.get("address") or item.get("address")
        port = node.get("port") or item.get("port")
        password = node.get("password") or item.get("password")
        if not (host and port and password):
            return None
        query = _json_stream_query(item)
        flow = node.get("flow") or item.get("flow") or ""
        if flow:
            query["flow"] = str(flow)
        return _json_link("trojan", urllib.parse.quote(str(password), safe=""),
                          host, port, query, name)

    # socks (аудит c2dbaa8, I02): SOCKS-outbound раньше падал в ветку
    # shadowsocks, где требовались method/password — SOCKS их не имеет, и
    # повторный импорт давал пустой список. Своя ветка: socks://[user:pass@]
    # host:port#name — форма, которую разбирает parse_socks.
    if protocol in ("socks", "socks5"):
        node = _json_first(settings.get("servers"), item)
        host = node.get("address") or item.get("address")
        port = node.get("port") or item.get("port")
        if not (host and port):
            return None
        userinfo = ""
        users = node.get("users")
        if isinstance(users, list) and users and isinstance(users[0], dict):
            uname = str(users[0].get("user") or "")
            if uname:
                userinfo = (urllib.parse.quote(uname, safe="") + ":"
                            + urllib.parse.quote(str(users[0].get("pass") or ""),
                                                 safe="") + "@")
        fragment = "#" + urllib.parse.quote(name) if name else ""
        return f"socks://{userinfo}{_json_host(host)}:{port}{fragment}"

    # shadowsocks
    node = _json_first(settings.get("servers"), item)
    host = node.get("address") or item.get("address")
    port = node.get("port") or item.get("port")
    method = node.get("method") or item.get("method")
    password = node.get("password") or item.get("password")
    if not (host and port and method and password):
        return None
    userinfo = base64.b64encode(
        f"{method}:{password}".encode("utf-8")).decode("ascii")
    plugin = str(node.get("plugin") or item.get("plugin") or "").strip()
    query: dict[str, str] = {}
    if plugin:
        source = "obfs-local" if plugin == "obfs" else plugin
        opts = str(node.get("pluginOpts") or item.get("pluginOpts") or "").strip()
        pieces = [source]
        for piece in opts.split(";"):
            piece = piece.strip()
            if not piece:
                continue
            key, sep, value = piece.partition("=")
            if source == "obfs-local" and key == "host":
                key = "obfs-host"
            pieces.append(f"{key}={value}" if sep else key)
        query["plugin"] = ";".join(pieces)
    fragment = "#" + urllib.parse.quote(name) if name else ""
    params = urllib.parse.urlencode(query) if query else ""
    return (f"ss://{userinfo}@{_json_host(host)}:{port}"
            + (f"?{params}" if params else "") + fragment)


def _links_from_json_object(data: dict) -> list[str]:
    """Ссылки из JSON-объекта: Xray-конфиг (``outbounds``) или ``servers``."""
    links: list[str] = []
    for key in ("outbounds", "servers"):
        value = data.get(key)
        if not isinstance(value, list):
            continue
        for item in value:
            if not isinstance(item, dict):
                continue
            try:
                link = _json_server_link(item)
            except (TypeError, ValueError):
                link = None
            if link:
                links.append(link)
    return links


def links_from_text(text: str) -> list[str]:
    """Достаёт ссылки поддерживаемых протоколов из произвольного текста.

    Принимает построчный список ссылок, base64-подписку (в том числе
    закодированную дважды), JSON-массив или конфиг Xray, несколько ссылок
    в одной строке через запятую — содержимое файла или буфера обмена. Всё,
    что не является ссылкой ``vless``/``vmess``/``trojan``/``ss``, молча
    отбрасывается; повторы убираются с сохранением порядка. На мусор не
    бросает исключений.
    """
    found: list[str] = []
    seen: set[str] = set()

    def take(block: str, depth: int) -> None:
        block = (block or "").replace("\ufeff", "")
        stripped = block.strip()
        # JSON-массив или объект: и одной строкой, и разложенный по строкам.
        if (depth < 3 and stripped[:1] in ("[", "{")
                and stripped[-1:] in ("]", "}")):
            try:
                data = json.loads(stripped)
            except ValueError:
                data = None
            if isinstance(data, list):
                for item in data:
                    if isinstance(item, str):
                        take(item, depth + 1)
                    elif isinstance(item, dict):
                        # issue #3 ревью, I06: массив объектов молча
                        # отбрасывался, хотя та же запись в ``outbounds``
                        # распознавалась. Запись сервера и конфиг с
                        # outbounds/servers разбираем поштучно.
                        try:
                            link = _json_server_link(item)
                        except (TypeError, ValueError):
                            link = None
                        if link:
                            take(link, depth + 1)
                        else:
                            for sub in _links_from_json_object(item):
                                take(sub, depth + 1)
                return
            if isinstance(data, dict):
                # Конфиг Xray (outbounds) или список серверов: конвертируем
                # записи в ссылки, дальше их разбирает тот же take.
                for link in _links_from_json_object(data):
                    take(link, depth + 1)
                return
        if "://" not in block:
            # Рекурсия по факту удачного декодирования, а не по наличию
            # «://»: иначе base64 от base64 не разбирался бы.
            if depth < 3:
                decoded = _b64_text(block)
                if decoded and decoded != block:
                    take(decoded, depth + 1)
            return
        for raw in block.splitlines():
            # Скобки, кавычки и запятые — от JSON-массивов и CSV.
            line = raw.strip().strip('[]",').strip()
            if not line:
                continue
            if "://" not in line:
                if depth < 3:
                    decoded = _b64_text(line)
                    if decoded and decoded != line:
                        take(decoded, depth + 1)
                continue
            for piece in _LINK_SEPARATOR.split(line):
                link = piece.strip().strip('[]",').strip()
                if "://" not in link:
                    continue
                scheme = link.split("://", 1)[0].strip().lower()
                if scheme in SUPPORTED_SCHEMES and link not in seen:
                    seen.add(link)
                    found.append(link)

    take(text if isinstance(text, str) else "", 0)
    return found


def _alpn_values(value: str | None) -> list[str]:
    """ALPN из строки через запятую: ``h2,http/1.1`` → ``["h2", "http/1.1"]``."""
    return [item.strip() for item in str(value or "").split(",") if item.strip()]


def _add_monolith_transport(stream: dict, transport, params: dict,
                            address_host: str) -> None:
    """4I (D-025): аддитивные транспорты омальшн поверх ядерного стрима.

    Ядерные парсеры обрабатывают ws/grpc/kcp/tcp и tls/reality по своим
    правилам (существующие ветки НЕ тронуты — tray-эквивалентность
    сохранена). Хелпер добавляет только те транспорты, которые ядро раньше
    не обрабатывало: httpupgrade/xhttp/http/tcp-header и алиас h2→http
    (omarchy ``_stream_settings``). При конфликте правила ядра wins (D-025):
    хелпер не трогает существующие настройки стрима.

    Вызывается после существующей транспорт-цепочки парсера; мутирует
    ``stream`` (дополняет transport-настройками, для h2 правит ``network``).
    """
    net = str(transport or "tcp").strip().lower()
    if net == "h2":
        net = "http"
        stream["network"] = net
    path = params.get("path") or "/"
    sni = params.get("sni") or params.get("peer") or address_host
    hdr_host = params.get("host") or sni
    if net == "httpupgrade":
        hu: dict = {"path": path}
        if hdr_host:
            hu["host"] = hdr_host
        stream["httpupgradeSettings"] = hu
    elif net == "xhttp":
        xs: dict = {"path": path}
        if hdr_host:
            xs["host"] = hdr_host
        if params.get("mode"):
            xs["mode"] = params["mode"]
        stream["xhttpSettings"] = xs
    elif net == "http":
        hs: dict = {}
        if path:
            hs["path"] = path
        if hdr_host:
            hs["host"] = [hdr_host]
        stream["httpSettings"] = hs
    elif net == "tcp" and params.get("headertype") in ("http", "1"):
        stream["tcpSettings"] = {"header": {"type": "http", "request": {
            "path": [path], "headers": {"Host": [hdr_host]}}}}


def _link_port(parts, default: int, proto: str) -> int:
    """Порт ссылки: нет порта → ``default``, неверный → ValueError.

    issue #3 ревью, I05: конструкция ``parts.port or default`` принимала явный
    ``:0`` за отсутствие порта и молча подставляла default, а невалидный порт
    (буквы, выход за диапазон) мог дать необработанное исключение. Различаем
    «порта нет» (None → default) и «порт неверный» (отказ); допустимы конечные
    целые 1–65535.
    """
    try:
        port = parts.port
    except ValueError:
        raise ValueError(f"неверный порт в ссылке {proto}") from None
    if port is None:
        return default
    if not 1 <= port <= 65535:
        raise ValueError(f"неверный порт в ссылке {proto}: "
                         "допустимы целые 1–65535")
    return port


def parse_vless(link: str) -> dict:
    """Разбирает ``vless://`` в описание сервера и outbound для Xray."""
    parts = urllib.parse.urlsplit(link)
    # issue #3 ревью, I01: обязательные поля проверяем ДО создания
    # дескриптора. Пустые адрес/id Xray отвергает кодом 23, а ядро не должно
    # пускать такую ссылку в servers (иначе пустой список затирает рабочий).
    host = parts.hostname
    if not host:
        raise ValueError("vless: в ссылке нет адреса сервера")
    user_id = urllib.parse.unquote(parts.username or "")
    if not user_id:
        raise ValueError("vless: в ссылке нет идентификатора (id)")
    query = dict(urllib.parse.parse_qsl(parts.query))
    name = urllib.parse.unquote(parts.fragment or "") or host
    # issue #3 ревью, I05: :0 — не «порт по умолчанию», а неверный порт.
    port = _link_port(parts, 443, "vless")

    transport = query.get("type", "tcp")
    stream: dict = {
        "network": transport,
        "security": query.get("security", "none"),
    }
    if query.get("security") == "reality":
        stream["realitySettings"] = {
            "serverName": query.get("sni", ""),
            "fingerprint": query.get("fp", "chrome"),
            "publicKey": query.get("pbk", ""),
            "shortId": query.get("sid", ""),
        }
    elif query.get("security") == "tls":
        tls_settings = {
            "serverName": query.get("sni", parts.hostname or ""),
            "fingerprint": query.get("fp", "chrome"),
        }
        alpn = _alpn_values(query.get("alpn"))
        if alpn:
            tls_settings["alpn"] = alpn
        stream["tlsSettings"] = tls_settings
    if transport == "grpc":
        # Аудит c2dbaa8, I04: единое соответствие режимов — ``multi`` даёт
        # multiMode=True (раньше ядро ставило флаг для ``gun``, а Omarchy —
        # для ``multi``: одна ссылка давала разные режимы).
        stream["grpcSettings"] = {
            "serviceName": query.get("serviceName", ""),
            "multiMode": query.get("mode", "") == "multi",
        }
    elif transport == "ws":
        ws: dict = {"path": query.get("path", "/")}
        if query.get("host"):
            ws["headers"] = {"Host": query["host"]}
        stream["wsSettings"] = ws
    # 4I (D-025): аддитивные транспорты омальшн (существующие не тронуты)
    _add_monolith_transport(stream, transport, query, parts.hostname or "")

    flow = query.get("flow", "")
    if flow and transport != "tcp":
        # XTLS flow живёт только на tcp; на ws/grpc ядро конфиг отвергнет.
        # Домен молча отбрасывает (D-005): предупреждение — забота сервисов.
        flow = ""

    outbound = {
        "tag": "proxy",
        "protocol": "vless",
        "settings": {
            "vnext": [{
                "address": host,
                "port": port,
                "users": [{
                    "id": user_id,
                    "encryption": "none",
                    "flow": flow,
                }],
            }]
        },
        "streamSettings": stream,
    }
    return {
        "name": name,
        "host": host,
        "port": port,
        "outbound": outbound,
        "link": link,
    }


def _vmess_port(raw) -> int:
    """Целый десятичный порт 1..65535, иначе 0 (аудит d5d0ed4, I05).

    ``"1.5"`` и ``"2.1e3"`` не целые порты — раньше ``int(float(...))``
    превращал их в 1 и 2100. Число 443.0 из чужого JSON принимается (целое
    значение), строка ``"1e400"``/inf — отклоняются.
    """
    if isinstance(raw, bool):
        return 0
    if isinstance(raw, int):
        return raw
    if isinstance(raw, float):
        return int(raw) if raw.is_integer() else 0
    if isinstance(raw, str):
        text = raw.strip()
        return int(text) if text.isdigit() else 0
    return 0


def parse_vmess(link: str) -> dict:
    """Разбирает ``vmess://`` (base64 JSON) в описание сервера и outbound."""
    body = link.strip()
    if body.lower().startswith("vmess://"):
        body = body[len("vmess://"):]
    body = body.split("#", 1)[0]
    try:
        data = json.loads(_b64_text(body))
    except (TypeError, ValueError):
        raise ValueError("vmess: ссылка не декодируется") from None
    if not isinstance(data, dict):
        raise ValueError("vmess: ссылка не декодируется")

    host = str(data.get("add") or "").strip()
    # Аудит d5d0ed4, I05: порт — целый десятичный в диапазоне 1..65535,
    # проверяется ДО преобразований. issue #3 ревью, I05: «1e400» → inf
    # больше не рвёт импорт (нецелое значение отклоняется).
    port = _vmess_port(data.get("port"))
    user_id = str(data.get("id") or "").strip()
    if not host:
        raise ValueError("vmess: в ссылке нет адреса сервера")
    if not 0 < port < 65536:
        raise ValueError("vmess: неверный порт")
    if not user_id:
        raise ValueError("vmess: в ссылке нет id пользователя")

    net = str(data.get("net") or "tcp").strip() or "tcp"
    # Провайдеры пишут TLS по-разному: tls, reality, true, 1.
    tls = str(data.get("tls") or "").strip().lower()
    header_host = str(data.get("host") or "").strip()
    path = str(data.get("path") or "").strip()
    stream: dict = {
        "network": net,
        "security": "tls" if tls in ("tls", "reality", "true", "1") else "none",
    }
    if stream["security"] == "tls":
        tls_settings = {
            "serverName": (str(data.get("sni") or "").strip()
                           or header_host or host),
            "fingerprint": str(data.get("fp") or "chrome"),
        }
        alpn = _alpn_values(data.get("alpn"))
        if alpn:
            tls_settings["alpn"] = alpn
        stream["tlsSettings"] = tls_settings
    if net == "ws":
        ws: dict = {"path": path or "/"}
        if header_host:
            ws["headers"] = {"Host": header_host}
        stream["wsSettings"] = ws
    elif net == "grpc":
        stream["grpcSettings"] = {"serviceName": path}
    elif net == "kcp":
        stream["kcpSettings"] = {
            "header": {"type": str(data.get("type") or "none")}}
    # 4I (D-025): аддитивные транспорты омальшн (существующие не тронуты)
    _add_monolith_transport(stream, net, data, host)

    try:
        alter_id = int(str(data.get("aid") or 0))
    except ValueError:
        alter_id = 0
    outbound = {
        "tag": "proxy",
        "protocol": "vmess",
        "settings": {
            "vnext": [{
                "address": host,
                "port": port,
                "users": [{
                    "id": user_id,
                    "alterId": alter_id,
                    "security": str(data.get("scy") or "auto"),
                }],
            }]
        },
        "streamSettings": stream,
    }
    return {
        "name": str(data.get("ps") or "").strip() or host,
        "host": host,
        "port": port,
        "outbound": outbound,
        "link": link,
    }


def parse_trojan(link: str) -> dict:
    """Разбирает ``trojan://`` в описание сервера и outbound."""
    parts = urllib.parse.urlsplit(link.strip())
    query = dict(urllib.parse.parse_qsl(parts.query))
    # issue #3 ревью, I05: :0 — не «порт по умолчанию», а неверный порт.
    port = _link_port(parts, 443, "trojan")
    host = parts.hostname or ""
    password = urllib.parse.unquote(parts.username or "")
    if not host or not password:
        raise ValueError("trojan: в ссылке нет адреса или пароля")

    net = query.get("type") or "tcp"
    security = query.get("security") or "tls"
    stream: dict = {"network": net, "security": security}
    if security == "reality":
        stream["realitySettings"] = {
            "serverName": query.get("sni", ""),
            "fingerprint": query.get("fp", "chrome"),
            "publicKey": query.get("pbk", ""),
            "shortId": query.get("sid", ""),
        }
    elif security == "tls":
        tls_settings = {
            "serverName": query.get("sni") or host,
            "fingerprint": query.get("fp", "chrome"),
        }
        alpn = _alpn_values(query.get("alpn"))
        if alpn:
            tls_settings["alpn"] = alpn
        stream["tlsSettings"] = tls_settings
    if net == "ws":
        ws: dict = {"path": query.get("path") or "/"}
        if query.get("host"):
            ws["headers"] = {"Host": query["host"]}
        stream["wsSettings"] = ws
    elif net == "grpc":
        # Аудит c2dbaa8, I04: Trojan-ветка раньше не переносила режим —
        # единое соответствие (``multi`` → multiMode=True).
        stream["grpcSettings"] = {
            "serviceName": query.get("serviceName") or query.get("path", ""),
            "multiMode": query.get("mode", "") == "multi",
        }
    # 4I (D-025): аддитивные транспорты омальшн (существующие не тронуты)
    _add_monolith_transport(stream, net, query, host)

    server: dict = {"address": host, "port": port, "password": password}
    flow = query.get("flow", "")
    if flow:
        server["flow"] = flow
    outbound = {
        "tag": "proxy",
        "protocol": "trojan",
        "settings": {"servers": [server]},
        "streamSettings": stream,
    }
    name = urllib.parse.unquote(parts.fragment or "").strip() or host
    return {"name": name, "host": host, "port": port,
            "outbound": outbound, "link": link}


def _ss_credentials(userinfo: str) -> tuple[str, str] | None:
    """Метод и пароль Shadowsocks: открытым текстом или base64."""
    value = urllib.parse.unquote(userinfo)
    if ":" not in value:
        value = _b64_text(value)
    if ":" not in value:
        return None
    method, password = value.split(":", 1)
    method = method.strip()
    if not method or not password:
        return None
    return method, password


#: Имя плагина как в ссылке → как его называет ядро Xray.
_SS_PLUGINS = {"obfs-local": "obfs", "v2ray-plugin": "v2ray-plugin"}


def _ss_plugin(raw: str) -> tuple[str, str] | None:
    """Плагин Shadowsocks из ``plugin=``: имя для Xray и строка опций.

    ``obfs-local;obfs=http;obfs-host=x`` → ``("obfs", "obfs=http;host=x")``.
    Неизвестное имя — ошибка, а не тихий дроп: иначе сервер поднялся бы
    без транспорта и молча не работал.
    """
    pieces = [item.strip() for item in str(raw or "").split(";") if item.strip()]
    if not pieces:
        return None
    source = pieces[0]
    name = _SS_PLUGINS.get(source)
    if name is None:
        raise ValueError(f"неподдерживаемый плагин Shadowsocks: {source}")
    options: list[str] = []
    for piece in pieces[1:]:
        key, sep, value = piece.partition("=")
        key = key.strip()
        if not key:
            continue
        if key == "obfs-host":
            key = "host"
        options.append(f"{key}={value.strip()}" if sep else key)
    return name, ";".join(options)


def parse_ss(link: str) -> dict:
    """Разбирает ``ss://`` в обоих видах: base64(метод:пароль)@хост и base64(всё).

    SIP002 держит ``plugin=`` в query после адреса; в виде «целиком base64»
    query находится внутри закодированного тела.
    """
    text = link.strip()
    body = text.split("://", 1)[1] if "://" in text else text
    name = ""
    if "#" in body:
        body, fragment = body.split("#", 1)
        name = urllib.parse.unquote(fragment).strip()
    body = body.strip()
    if not body:
        raise ValueError("ss: пустая ссылка")
    query_text = ""
    if "@" in body:
        if "?" in body:
            body, query_text = body.split("?", 1)
        userinfo, location = body.rsplit("@", 1)
        # Хвостовой «/» бывает у SIP002-ссылок; base64 так обрезать нельзя:
        # «/» — допустимый символ алфавита, и rstrip испортил бы тело.
        location = location.rstrip("/")
    else:
        decoded = _b64_text(body)
        if "@" not in decoded:
            raise ValueError("ss: ссылка не декодируется")
        if "#" in decoded:
            decoded, inner_name = decoded.split("#", 1)
            name = name or urllib.parse.unquote(inner_name).strip()
        if "?" in decoded:
            decoded, query_text = decoded.split("?", 1)
        userinfo, location = decoded.rsplit("@", 1)
    credentials = _ss_credentials(userinfo)
    if credentials is None:
        raise ValueError("ss: в ссылке нет метода и пароля")
    method, password = credentials
    address = urllib.parse.urlsplit("//" + location)
    # issue #3 ревью, I05: :0 — не «порт по умолчанию», а неверный порт.
    port = _link_port(address, 8388, "ss")
    host = address.hostname or ""
    if not host:
        raise ValueError("ss: в ссылке нет адреса сервера")
    params = dict(urllib.parse.parse_qsl(query_text))
    plugin = _ss_plugin(params.get("plugin", ""))
    server: dict = {"address": host, "port": port,
                    "method": method, "password": password}
    if plugin is not None:
        server["plugin"], server["pluginOpts"] = plugin
    outbound = {
        "tag": "proxy",
        "protocol": "shadowsocks",
        "settings": {"servers": [server]},
    }
    return {"name": name or host, "host": host, "port": port,
            "outbound": outbound, "link": link}


def parse_link(link: str) -> dict:
    """Разбирает ссылку любого поддерживаемого протокола.

    Схему называем в ошибке, но саму ссылку не печатаем: в ней пароль/id.
    """
    text = (link or "").strip()
    scheme = text.split("://", 1)[0].strip().lower() if "://" in text else ""
    if scheme == "vless":
        return parse_vless(text)
    if scheme == "vmess":
        return parse_vmess(text)
    if scheme == "trojan":
        return parse_trojan(text)
    if scheme in ("ss", "shadowsocks"):
        return parse_ss(text)
    if scheme in ("socks", "socks5"):
        return parse_socks(text)
    raise ValueError("неподдерживаемая ссылка: нужен vless, vmess, trojan, "
                     "ss или socks")


def parse_socks(link: str) -> dict:
    """Разбирает ``socks://``/``socks5://`` в описание сервера и outbound.

    Форма outbound и дефолтный порт (1080) — из ``_parse_socks`` монолита
    omavpn (D-025); форма результата — дескриптор, как у остальных
    парсеров ядра. Отличия от монолита (ужесточение по §4): пустой хост и
    неверный порт — ValueError в стиле ядра, а не пустой адрес в конфиге.
    """
    parts = urllib.parse.urlsplit(link.strip())
    # issue #3 ревью, I05: :0 — не «порт по умолчанию» (1080), а неверный порт.
    port = _link_port(parts, 1080, "socks")
    host = parts.hostname or ""
    if not host:
        raise ValueError("socks: в ссылке нет адреса сервера")
    server: dict = {"address": host, "port": port}
    user = urllib.parse.unquote(parts.username or "")
    if user:
        server["users"] = [{"user": user,
                            "pass": urllib.parse.unquote(parts.password or "")}]
    outbound = {
        "tag": "proxy",
        "protocol": "socks",
        "settings": {"servers": [server]},
        "streamSettings": {"network": "tcp", "security": "none"},
    }
    name = urllib.parse.unquote(parts.fragment or "") or f"socks-{host}"
    return {"name": name, "host": host, "port": port,
            "outbound": outbound, "link": link}


def parse_share_links(text: str) -> list[dict]:
    """Разбирает подписку из share-ссылок в список серверов-дескрипторов.

    Семантика ``parse_share_links`` монолита omavpn (D-025): строки
    ``#``/пустые/без ``://`` пропускаются; известные неподдерживаемые и
    прочие нераспознанные схемы — в множество неподдерживаемых; если не
    разобрана ни одна ссылка, но неподдерживаемые есть — ``RuntimeError``
    со списком схем (отсортированным). Ошибки парсеров ПРОПАГАГИРУЮТСЯ —
    как в монолите, решение о показе за вызывающим.

    Отличие от монолита — форма: дескрипторы ядра (``parse_link``), а не
    полные конфиги с ``remarks``/``inbounds``/``outbounds``: обвязка
    (дефолтные inbounds/outbounds приложения) — дело приложения, фаза 3E.
    """
    configs: list[dict] = []
    unsupported: set[str] = set()
    for line in text.replace("\r", "\n").split("\n"):
        line = line.strip()
        if not line or line.startswith("#") or "://" not in line:
            continue
        scheme = line.split("://", 1)[0].lower()
        if scheme in SHARE_LINK_UNSUPPORTED:
            unsupported.add(scheme)
            continue
        if scheme not in SUPPORTED_SCHEMES:
            unsupported.add(scheme)
            continue
        configs.append(parse_link(line))
    if not configs and unsupported:
        raise RuntimeError(
            "не удалось разобрать ссылки; неподдерживаемые схемы: "
            + ", ".join(sorted(unsupported))
        )
    return configs

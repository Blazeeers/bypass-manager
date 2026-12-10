"""Корпус новых транспортов share-ссылок (фаза 4, подшаг 4I, D-025/D-038).

Не ``test_*.py`` — pytest не собирает; импортируется
``test_links_monolith_transport.py``.

4I (E5-слияние по решению владельца): ядро wins при конфликте (D-025) +
аддитивно транспорты омальшн (httpupgrade/xhttp/http/tcp-header + h2→http),
которых ядро раньше не покрывало. Транспорт-настройки сверяются с омальшн
``_stream_settings`` (живое сравнение — защита от дрейфа вендоренного
источника); существующие транспорты (ws/grpc/kcp/tcp/tls/reality) не
тронуты — их покрывают существующие goldens links.

security=none в большинстве кейсов — изоляция транспорт-настроек от правил
security (ядро wins при конфликте, D-025).
"""

from __future__ import annotations

import base64
import json

UUID = "11111111-2222-3333-4444-555555555555"


def vmess_link(payload: dict) -> str:
    body = base64.b64encode(
        json.dumps(payload, ensure_ascii=False).encode("utf-8")).decode("ascii")
    return "vmess://" + body


#: Новые транспорт-ссылки: (name, kind, link). kind ∈ {vless, vmess, trojan}.
TRANSPORT_LINKS: list[tuple[str, str, str]] = [
    # vless
    ("vless_httpupgrade", "vless",
     f"vless://{UUID}@h.example.com:443?type=httpupgrade&path=%2Fx"
     f"&host=h.example.com#n"),
    ("vless_xhttp", "vless",
     f"vless://{UUID}@h.example.com:443?type=xhttp&path=%2Fx"
     f"&host=h.example.com&mode=auto#n"),
    ("vless_xhttp_nomode", "vless",
     f"vless://{UUID}@h.example.com:443?type=xhttp&path=%2Fx#n"),
    ("vless_http", "vless",
     f"vless://{UUID}@h.example.com:443?type=http&path=%2Fx"
     f"&host=h.example.com#n"),
    ("vless_http_nopath", "vless",
     f"vless://{UUID}@h.example.com:443?type=http#n"),
    ("vless_h2_alias", "vless",
     f"vless://{UUID}@h.example.com:443?type=h2&path=%2Fx"
     f"&host=h.example.com#n"),
    ("vless_tcp_header", "vless",
     f"vless://{UUID}@h.example.com:443?type=tcp&headertype=http"
     f"&path=%2Fx&host=h.example.com#n"),
    ("vless_tcp_no_header", "vless",
     f"vless://{UUID}@h.example.com:443?type=tcp&path=%2Fx#n"),
    # trojan
    ("trojan_httpupgrade", "trojan",
     "trojan://pw@h.example.com:443?type=httpupgrade&path=%2Fx"
     "&host=h.example.com#n"),
    ("trojan_tcp_header", "trojan",
     "trojan://pw@h.example.com:443?type=tcp&headertype=1&path=%2Fx#n"),
    # vmess
    ("vmess_httpupgrade", "vmess", vmess_link(
        {"add": "h.example.com", "port": "443", "id": UUID,
         "net": "httpupgrade", "path": "/x", "host": "h.example.com",
         "tls": ""})),
    ("vmess_http", "vmess", vmess_link(
        {"add": "h.example.com", "port": "443", "id": UUID,
         "net": "http", "path": "/x", "host": "h.example.com", "tls": ""})),
    ("vmess_h2", "vmess", vmess_link(
        {"add": "h.example.com", "port": "443", "id": UUID,
         "net": "h2", "path": "/x", "tls": ""})),
]

#: Существующие транспорты (не должны измениться — аддитивность; страховка
#: против регрессии: хелпер вызывается и здесь, но ветки ws/grpc не тронуты).
EXISTING_TRANSPORT_LINKS: list[tuple[str, str, str]] = [
    ("vless_ws", "vless",
     f"vless://{UUID}@h.example.com:443?type=ws&path=%2Fx"
     f"&host=h.example.com#n"),
    ("vless_grpc", "vless",
     f"vless://{UUID}@h.example.com:443?type=grpc&serviceName=svc#n"),
    ("vless_tcp_plain", "vless",
     f"vless://{UUID}@h.example.com:443#n"),
]

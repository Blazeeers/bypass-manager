"""Корпуса входов golden-тестов guard/panic (фаза 4, подшаг 4D).

Не ``test_*.py`` — pytest не собирает; импортируется ``test_guard_core.py``
и ``tools/capture_goldens_guard.py`` (единый источник входов теста и
захвата — паттерн 3C/4B/4C).

Сторона (D-033): tray — политика эскалации guard + правило владения
системным прокси panic; omarchy panic — другой механизм (disable_all /
systemctl), расхождение документировано, forcing-атомов нет.
"""

from __future__ import annotations

# ---------------------------------------------------------------- guard

#: Входы ``vpn_backoff``: число перепробованных серверов.
VPN_BACKOFF_CASES: list[int] = [-1, 0, 1, 2, 3, 4, 5, 10, 100]

#: Входы ``overdue``: (last_ts, minutes, now).
OVERDUE_CASES: list[tuple[object, int, float]] = [
    (None, 15, 1000.0),
    (0, 15, 1000.0),
    ("", 15, 1000.0),
    (900.0, 15, 1000.0),      # 100с — не пора
    (700.0, 15, 1000.0),      # 300с = 5 мин — не пора (15 мин)
    (100.0, 15, 1000.0),      # 900с = 15 мин — пора
    (50.0, 15, 1000.0),       # старше — пора
    ("мусор", 15, 1000.0),    # не float — пора
    (900.0, 0, 1000.0),       # 0 минут — пора (max(0, int))
    (900.0, -5, 1000.0),      # отрицательные минуты → 0
    (1000.0, 15, 1000.0),     # now == last — не пора (0 >= 900 false)
]

#: Входы ``server_ids``: запись сервера.
SERVER_IDS_CASES: list[dict | None] = [
    {"host": "de.example.com", "name": "DE"},
    {"host": "de.example.com"},
    {"name": "DE"},
    {"host": " de.example.com ", "name": " DE "},
    {},
    None,
    {"host": "", "name": ""},
    {"host": 42, "name": None},
]

#: Входы ``broken_services``: отчёт health.
BROKEN_SERVICES_CASES: list[dict | None] = [
    ({"items": [{"id": "youtube", "state": "bad"},
                {"id": "discord", "state": "warn"},
                {"id": "telegram", "state": "bad"}]}),
    ({"items": []}),
    (None),
    ({"items": ["мусор", {"id": "youtube", "state": "bad"}]}),
    ({"items": [{"id": "youtube", "state": "ok"}]}),
    ({"items": [{"state": "bad"}]}),  # нет id
]

#: Входы ``escalation_snapshot``: (attempts, failed, network, overridden,
#: switch_at).
ESCALATION_CASES: list[tuple[int, list, str, set, float]] = [
    (0, [], "", set(), 0.0),
    (1, ["DE"], "net1", set(), 100.0),
    (3, ["DE", "NL", "SE"], "net1", {"youtube"}, 200.0),
    (5, ["a", "b", "c", "d", "e"], "net2", set(), 300.0),
    (10, [], "net3", {"x", "y"}, 400.0),
]

# ---------------------------------------------------------------- panic

#: Входы ``has_port``: (text, port).
HAS_PORT_CASES: list[tuple[str, int]] = [
    ("http=127.0.0.1:10818", 10818),
    ("http=127.0.0.1:10818;https=127.0.0.1:10819", 10819),
    ("108180", 10818),        # 10818 — часть 108180? нет: (?<!\d)10818(?!\d)
    ("port 10818 end", 10818),
    ("1081", 10818),
    ("", 10818),
    ("10818", 10818),
]

#: Входы ``split_proxy_endpoint``.
SPLIT_ENDPOINT_CASES: list[str] = [
    "http=127.0.0.1:10818",
    "127.0.0.1:10818",
    "[::1]:10818",
    "[::1]",
    "localhost",
    "example.com:443",
    "",
    "=127.0.0.1:10818",
    "[bad:10818",
    "127.0.0.1",
]

#: Входы ``proxy_server_is_ours``: (server, port).
PROXY_SERVER_OURS_CASES: list[tuple[object, int]] = [
    ("http=127.0.0.1:10818", 10818),
    ("127.0.0.1:10818", 10818),
    ("[::1]:10818", 10818),
    ("http=bypass-tray-marker=127.0.0.1:10818", 10818),  # метка
    ("http=127.0.0.1.evil:10818", 10818),   # чужой (подстрока)
    ("corp.local/127.0.0.1:10818", 10818),  # чужой (путь)
    ("http=127.0.0.1:10819", 10818),        # другой порт
    ("", 10818),
    (None, 10818),
    ("http=127.0.0.1:10818;http=[::1]:10819", 10819),
]

#: Входы ``proxy_pac_is_ours``: (url, port).
PROXY_PAC_OURS_CASES: list[tuple[object, int]] = [
    ("http://127.0.0.1:10818/proxy.pac", 10818),
    ("http://localhost:10818/proxy.pac", 10818),
    ("http://[::1]:10818/proxy.pac", 10818),
    ("http://pac.local/10818.pac", 10818),   # чужой (не локальный хост)
    ("http://127.0.0.1:10819/proxy.pac", 10818),  # другой порт
    # issue #3 ревью, W05: метка вне локального адреса/пути — не «наше».
    ("http://bypass-tray/10818.pac", 10818),  # метка в чужом хосте
    ("https://corp.test/bypass-tray.pac", 10818),  # метка в имени чужого файла
    ("http://127.0.0.1:9999/pac?ref=bypass-tray", 10818),  # метка в параметрах
    ("", 10818),
    (None, 10818),
    ("http://[bad", 10818),
    ("http://127.0.0.1:10818", 10818),
]

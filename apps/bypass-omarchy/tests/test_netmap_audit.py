"""Независимая проверка группировки доменов в графе (аудит graph-services).

Тесты поведения, не реализации: вход — снапшот/домены, выход — строки графа.
Данные профилей берутся настоящие, из ``omavpn_core.profiles`` (репозиторий),
никаких live-конфигов, сети и служб.
"""

from __future__ import annotations

from omavpn_core import profiles
from omavpn_core.netmap import (
    build_map,
    classify_domain,
    group_services,
    normalize_host,
    registrable_domain,
)

#: Поля адресата графа: контракт, который читает QML.
#: domain_intents — намерение каждого домена параллельно domains (контракт
#: расширен осознанно: у одного сервиса домены бывают настроены по-разному).
_TARGET_FIELDS = {
    "id", "label", "path", "intended", "reason", "domains", "domain_intents", "count",
}


def _state(entries=None) -> dict:
    return {
        "vpn": {"state": "on", "tun_iface": "omavpn0", "node_name": "nl-2"},
        "zapret": {"active": True, "strategy": "11"},
        "tgwsproxy": {"running": True},
        "refilter": {"enabled": True, "loaded": True},
        "routes": {
            "entries": list(entries or []),
            "overrides": [],
            "youtube_path": {},
            "telegram_path": {},
        },
        "direct": {},
    }


def _route(domain: str, path: str = "direct", reason: str = "маршрут") -> dict:
    return {"domain": domain, "path": path, "reason": reason}


def _targets_of(result: dict, target_id: str) -> list[dict]:
    return [item for item in result["targets"] if item["id"] == target_id]


def _settings(**extra) -> dict:
    settings = {"youtube_via_vpn": True}
    settings.update(extra)
    return settings


# --- целевые проверки на реальных данных профилей -------------------------


def test_steam_remoteplay_real_profile_is_one_steam_row():
    """Профиль Steam Remote Play из репозитория: одна строка «Steam», счётчик = домены."""
    template = profiles.template("steam-remoteplay")
    assert template is not None, "в репозитории нет шаблона steam-remoteplay"
    domains = list(template["domains"])
    assert len(domains) >= 2, f"у шаблона неожиданно мало доменов: {domains}"

    state = _state(entries=[_route(d, "direct", "profile:steam-remoteplay") for d in domains])
    settings = _settings(
        profiles=[
            {
                "id": template["id"],
                "name": template["name"],
                "kind": template["kind"],
                "path": template["path"],
                "enabled": True,
            }
        ]
    )

    result = build_map(state, settings)

    assert len(result["profiles"]) == 1, "активный профиль не попал в граф"
    profile = result["profiles"][0]
    assert profile["count"] == len(domains)
    assert [s["id"] for s in profile["services"]] == ["svc:steam"], (
        f"домены одного профиля разложились на несколько сервисов: "
        f"{[s['id'] for s in profile['services']]}"
    )
    steam = profile["services"][0]
    assert steam["label"] == "Steam"
    assert steam["count"] == len(domains), (
        f"счётчик сервиса {steam['count']} ≠ числу доменов профиля {len(domains)}"
    )
    assert steam["domains"] == domains, "порядок/состав доменов сервиса не совпал с профилем"

    # Домены профиля не задваиваются отдельным route-адресатом в той же ветке.
    assert _targets_of(result, "svc:steam") == [], (
        "домены профиля одновременно стали route-адресатом"
    )


def test_all_builtin_profiles_keep_every_domain_exactly_once():
    """Любой шаблон с доменами: ни один домен не теряется и не дублируется."""
    checked = 0
    for template in profiles.templates():
        domains = list(template.get("domains") or [])
        if not domains:
            continue
        checked += 1
        services = group_services(domains)

        flat = [d for s in services for d in s["domains"]]
        assert flat == domains, f"{template['id']}: домены потеряны/переставлены: {flat}"
        assert sum(s["count"] for s in services) == len(domains), template["id"]
        ids = [s["id"] for s in services]
        assert len(ids) == len(set(ids)), f"{template['id']}: id сервисов повторяются: {ids}"
    assert checked >= 10, f"проверено мало шаблонов: {checked}"


def test_service_order_and_counts_are_stable_on_repeated_calls():
    """Порядок строк и счётчики не зависят от повторов: те же входы — тот же выход."""
    domains = [
        "steampowered.com",
        "twitch.tv",
        "steamcommunity.com",
        "api.example.com",
        "ttvnw.net",
    ]
    first = group_services(domains)
    for _ in range(3):
        assert group_services(domains) == first, "group_services нестабильна между вызовами"
    assert [s["id"] for s in first] == ["svc:steam", "svc:twitch", "dom:example.com"]
    assert [s["count"] for s in first] == [2, 2, 1]

    state = _state(entries=[_route(d, "direct") for d in domains])
    runs = [build_map(state, _settings()) for _ in range(3)]
    assert runs[0]["targets"] == runs[1]["targets"] == runs[2]["targets"], (
        "build_map даёт разный граф на тех же данных"
    )
    assert runs[0]["paths"] == runs[2]["paths"]


def test_registrable_domain_on_real_subdomains():
    """Поддомены реальных сервисов схлопываются в eTLD+1, мусор не ломает функцию."""
    assert registrable_domain("api.steampowered.com") == "steampowered.com"
    assert registrable_domain("cdn.steamstatic.com") == "steamstatic.com"
    assert registrable_domain("a.b.steamcommunity.com") == "steamcommunity.com"
    assert registrable_domain("API.SteamPowered.COM") == "steampowered.com"
    assert registrable_domain("store.steampowered.com.") == "steampowered.com"
    assert registrable_domain("shop.example.co.uk") == "example.co.uk"
    # У IP и односложного имени регистрируемой части нет — возвращаются как есть.
    assert registrable_domain("203.0.113.7") == "203.0.113.7"
    assert registrable_domain("[2001:db8::1]:8080") == "2001:db8::1"
    assert registrable_domain("localhost") == "localhost"
    # IDN не punycode-ится и не выбрасывается: только нижний регистр.
    assert registrable_domain("Пример.РФ") == "пример.рф"
    for junk in ("", "   ", None, ".", "http://x.com", "999.1.1.1"):
        assert registrable_domain(junk) == "", f"{junk!r} должен давать пустую строку"


def test_ipv4_and_ipv6_do_not_break_grouping():
    """IP-адреса (в т.ч. с портом) — отдельными строками, без исключений."""
    entries = [
        _route("203.0.113.7"),
        _route("203.0.113.7:8080"),
        _route("203.0.113.8"),
        _route("[2001:db8::1]:8080"),
        _route("2001:db8::2"),
        _route("::1"),
        _route("[::1]:443"),
        _route("steamcommunity.com"),
    ]

    result = build_map(_state(entries=entries), _settings())

    ipv4 = _targets_of(result, "dom:203.0.113.7")
    assert len(ipv4) == 1, "IPv4 с портом и без не схлопнулись в одну строку"
    assert ipv4[0]["label"] == "203.0.113.7"
    assert ipv4[0]["count"] == 1, f"счётчик IPv4: {ipv4[0]}"

    ipv6 = _targets_of(result, "dom:[::1]")
    assert len(ipv6) == 1, "[::1]:443 не схлопнулся с ::1"
    assert ipv6[0]["count"] == 1

    assert _targets_of(result, "dom:[2001:db8::1]")[0]["label"] == "[2001:db8::1]"
    assert _targets_of(result, "dom:[2001:db8::2]")[0]["label"] == "2001:db8::2"
    # Порт остаётся в ключе paths: две записи одного хоста не склеиваются.
    assert result["paths"]["203.0.113.7:8080"] == {"path": "direct", "reason": "маршрут"}
    assert result["paths"]["203.0.113.7"] == {"path": "direct", "reason": "маршрут"}
    assert result["paths"]["[::1]:443"]["path"] == "direct"
    assert result["paths"]["::1"]["path"] == "direct"


def test_ipv6_ids_are_readable_and_unique():
    """``dom:[::1]`` вместо ``dom:::1``: id читаемый, разные адреса не слипаются."""
    ids = [
        classify_domain(a)[0]
        for a in ("::1", "[::1]:443", "[2001:db8::1]", "2001:db8::2", "::ffff:1.2.3.4")
    ]
    assert ids == [
        "dom:[::1]",
        "dom:[::1]",
        "dom:[2001:db8::1]",
        "dom:[2001:db8::2]",
        "dom:[::ffff:1.2.3.4]",
    ], f"id IPv6 нечитаемы или слиплись: {ids}"
    assert len(set(ids)) == 4, "разные IPv6 получили одинаковый id"
    for bad_id in ids:
        assert not bad_id.startswith("dom:::"), f"старый формат id: {bad_id}"


def test_ports_are_kept_in_paths_and_not_collapsed():
    """Один хост на разных портах — разные ключи paths, а не склейка."""
    result = build_map(
        _state(
            entries=[
                _route("steampowered.com:443", "direct", "https"),
                _route("steampowered.com:80", "proxy", "http"),
                _route("steampowered.com", "direct", "голый хост"),
            ]
        ),
        _settings(),
    )

    assert set(result["paths"]) == {
        "steampowered.com:443",
        "steampowered.com:80",
        "steampowered.com",
    }, f"порты склеились в paths: {sorted(result['paths'])}"
    assert result["paths"]["steampowered.com:80"]["path"] == "vpn"
    assert result["paths"]["steampowered.com:443"]["path"] == "direct"
    # Порт не влияет на сервис: все три записи — Steam.
    steam_rows = _targets_of(result, "svc:steam")
    assert steam_rows, "Steam не собрался из записей с портами"
    assert {row["path"] for row in steam_rows} == {"direct", "vpn"}
    for row in steam_rows:
        assert row["domains"] == ["steampowered.com"], f"порт попал в подпись: {row}"



def test_empty_profile_and_single_domain():
    """Пустой профиль — пустой список; один домен остаётся собой."""
    for empty in (None, [], [""], ["   "], "", ["999.1.1.1"], ["http://x.com"]):
        assert group_services(empty) == [], f"пустой/битый вход {empty!r} дал строки"

    single_unknown = group_services(["api.example.com"])
    assert single_unknown == [
        {"id": "dom:example.com", "label": "api.example.com", "count": 1,
         "domains": ["api.example.com"]}
    ], "одиночный неизвестный домен потерял полное имя"

    single_known = group_services(["steamcommunity.com"])
    assert single_known == [
        {"id": "svc:steam", "label": "Steam", "count": 1, "domains": ["steamcommunity.com"]}
    ], "одиночный домен известного сервиса не подписан брендом"


# --- бывшие дефекты: порт, регистр, bare-метка, IDN -----------------------


def test_port_is_removed_and_domain_stays_one_service_row():
    """``steampowered.com:443`` — тот же Steam, а не отдельная строка."""
    assert normalize_host("steampowered.com:443") == "steampowered.com"
    assert normalize_host("SteamPowered.COM:443") == "steampowered.com"
    assert classify_domain("steampowered.com:443") == ("svc:steam", "Steam")

    result = build_map(
        _state(
            entries=[
                _route("steampowered.com"),
                _route("steampowered.com:443"),
                _route("SteamPowered.COM:443"),
            ]
        ),
        _settings(),
    )

    steam = _targets_of(result, "svc:steam")
    assert len(steam) == 1, f"Steam распался на строки: {[t['id'] for t in result['targets']]}"
    assert steam[0]["label"] == "Steam"
    assert steam[0]["count"] == 1, f"порт/регистр дали дубль домена: {steam[0]}"
    assert steam[0]["domains"] == ["steampowered.com"]
    assert [t for t in result["targets"] if ":443" in str(t["id"])] == []


def test_ipv4_with_port_keeps_address_not_port_tail():
    """``203.0.113.7:8080`` → адрес, а не обрубок ``113.7:8080``."""
    assert normalize_host("203.0.113.7:8080") == "203.0.113.7"
    assert registrable_domain("203.0.113.7:8080") == "203.0.113.7"

    result = build_map(_state(entries=[_route("203.0.113.7:8080")]), _settings())
    ids = [t["id"] for t in result["targets"][4:]]
    assert ids == ["dom:203.0.113.7"], f"адрес искажён: {ids}"


def test_mixed_case_domains_are_one_row():
    """``Example.com`` и ``example.com`` — один домен, счётчик 1, показ как ввели."""
    result = build_map(
        _state(
            entries=[
                _route("Example.com", "direct", "а"),
                _route("example.com", "direct", "б"),
            ]
        ),
        _settings(),
    )

    rows = _targets_of(result, "dom:example.com")
    assert len(rows) == 1, f"регистр развёл строки: {[t['id'] for t in result['targets']]}"
    assert rows[0]["count"] == 1, f"один домен посчитан дважды: {rows[0]}"
    assert rows[0]["domains"] == ["Example.com"], "потерян исходный регистр для показа"


def test_bare_label_does_not_merge_into_known_service():
    """Домен ``steam`` и сервис Steam — разные строки (разные id-пространства)."""
    services = group_services(["steam", "steamcommunity.com"])
    assert [(s["id"], s["label"]) for s in services] == [
        ("dom:steam", "steam"),
        ("svc:steam", "Steam"),
    ], f"bare-метка склеилась с сервисом: {services}"

    result = build_map(
        _state(entries=[_route("steam"), _route("steamcommunity.com")]),
        _settings(),
    )
    assert _targets_of(result, "dom:steam")[0]["label"] == "steam"
    assert _targets_of(result, "svc:steam")[0]["label"] == "Steam"


def test_idn_is_kept_and_deduped_case_insensitively():
    """Кириллица остаётся в графе; дубли в разном регистре — одна строка."""
    assert normalize_host("Пример.РФ") == "пример.рф"
    assert normalize_host("пример.рф:443") == "пример.рф"
    assert classify_domain("Пример.РФ") == ("dom:пример.рф", "пример.рф")

    services = group_services(["Пример.РФ", "пример.рф", "ПРИМЕР.РФ", "тест.рф"])
    assert [(s["id"], s["label"], s["count"]) for s in services] == [
        ("dom:пример.рф", "Пример.РФ", 1),
        ("dom:тест.рф", "тест.рф", 1),
    ], f"IDN потерян или задвоен: {services}"
    assert services[0]["domains"] == ["Пример.РФ"], "IDN показывается в нижнем регистре"

    result = build_map(
        _state(entries=[_route("Пример.РФ"), _route("пример.рф"), _route("тест.рф")]),
        _settings(),
    )
    rows = _targets_of(result, "dom:пример.рф")
    assert len(rows) == 1 and rows[0]["count"] == 1, f"дубли IDN: {rows}"
    assert rows[0]["label"] == "Пример.РФ"
    assert result["paths"]["пример.рф"]["path"] == "direct"
    # Punycode — отдельный ключ: это другой хост, а не тот же IDN.
    assert classify_domain("xn--e1afmkfd.xn--p1ai")[0] == "dom:xn--e1afmkfd.xn--p1ai"


def test_idn_in_profile_is_kept():
    """Кириллица в профиле не пропадает: домены профиля и его сервисы на месте."""
    result = build_map(
        _state(
            entries=[
                _route("Пример.РФ", "direct", "profile:idn"),
                _route("пример.рф", "direct", "profile:idn"),
                _route("тест.рф", "direct", "profile:idn"),
            ]
        ),
        _settings(
            profiles=[
                {"id": "idn", "name": "IDN-профиль", "kind": "custom",
                 "path": "direct", "enabled": True}
            ]
        ),
    )

    assert [p["id"] for p in result["profiles"]] == ["idn"], "профиль с IDN потерян"
    profile = result["profiles"][0]
    assert profile["domains"] == ["Пример.РФ", "тест.рф"], (
        f"домены профиля потеряны/задвоены: {profile['domains']}"
    )
    assert profile["count"] == 2
    assert [(s["id"], s["label"], s["count"]) for s in profile["services"]] == [
        ("dom:пример.рф", "Пример.РФ", 1),
        ("dom:тест.рф", "тест.рф", 1),
    ], f"сервисы профиля с IDN: {profile['services']}"


def test_broken_hosts_are_dropped_without_crash():
    """Битые хосты не роняют граф: такие записи просто не рисуются."""
    for broken in ("http://x.com", "host:abc", "999.1.1.1", "[::1", "a..b", ""):
        assert normalize_host(broken) == "", f"{broken!r} не отброшен"
        assert classify_domain(broken) == ("", "")
        assert group_services([broken]) == []

    services = group_services(["http://x.com", "example.com"])
    assert [d for s in services for d in s["domains"]] == ["example.com"]
    build_map(
        _state(entries=[_route("http://x.com"), _route("example.com")]),
        _settings(),
    )



# --- «не ломать существующее» ---------------------------------------------


def test_route_targets_keep_fields_and_order():
    """Route-записи: прежний набор полей, прежний порядок адресатов и paths."""
    entries = [
        _route("steamcommunity.com", "direct", "мой маршрут"),
        _route("api.example.com", "proxy", "второй"),
        _route("twitch.tv", "direct", "третий"),
    ]

    result = build_map(_state(entries=entries), _settings())

    for target in result["targets"]:
        assert set(target) == _TARGET_FIELDS, (
            f"у адресата {target.get('id')!r} изменился набор полей: {sorted(target)}"
        )

    # Именованные адресаты идут первыми и в прежнем порядке.
    assert [t["id"] for t in result["targets"][:4]] == [
        "youtube", "discord", "telegram", "blocked",
    ], "порядок именованных адресатов изменился"

    route_targets = [t for t in result["targets"][4:] if t["domains"]]
    assert [t["domains"][0] for t in route_targets] == [
        "steamcommunity.com", "api.example.com", "twitch.tv",
    ], "порядок route-адресатов не совпал с порядком записей"

    assert result["paths"] == {
        "steamcommunity.com": {"path": "direct", "reason": "мой маршрут"},
        "api.example.com": {"path": "vpn", "reason": "второй"},
        "twitch.tv": {"path": "direct", "reason": "третий"},
    }, "карта путей доменов изменилась"


def test_mixed_intent_domains_of_one_service_keep_their_own_intent():
    """Steam: proxy и direct при выключенных VPN/zapret дают один путь direct.

    Домены одного сервиса с разным намерением сливаются в одну строку (путь-то
    один), но общий intended цели берётся у первого домена и соврал бы второму.
    Намерение обязано храниться параллельно доменам, индекс в индекс.
    """
    state = _state(entries=[
        _route("steamcommunity.com", "proxy"),
        _route("steampowered.com", "direct"),
    ])
    state["vpn"]["state"] = "off"
    state["zapret"]["active"] = False

    result = build_map(state, _settings())

    targets = [t for t in result["targets"] if "steamcommunity.com" in t["domains"]]
    assert len(targets) == 1, f"сервис распался на строки: {targets}"
    target = targets[0]
    assert target["path"] == "direct", target
    assert target["domains"] == ["steamcommunity.com", "steampowered.com"], target
    assert len(target["domain_intents"]) == len(target["domains"]), target
    assert target["domain_intents"] == ["vpn", "direct"], target


def test_single_unknown_route_domain_shows_full_name():
    """Один неизвестный домен — полное имя; два поддомена — уже группа eTLD+1."""
    one = build_map(_state(entries=[_route("api.example.com")]), _settings())
    label = _targets_of(one, "dom:example.com")[0]
    assert label["label"] == "api.example.com"
    assert label["count"] == 1

    two = build_map(
        _state(entries=[_route("api.example.com"), _route("cdn.example.com")]),
        _settings(),
    )
    group = _targets_of(two, "dom:example.com")
    assert len(group) == 1
    assert group[0]["label"] == "example.com"
    assert group[0]["domains"] == ["api.example.com", "cdn.example.com"]


def test_profile_row_does_not_leak_into_route_targets_or_paths():
    """Профиль показывает домены у себя; отдельной route-строки и путей нет."""
    template = profiles.template("steam-remoteplay")
    domains = list(template["domains"])

    result = build_map(
        _state(entries=[_route(d, "direct", "profile:steam-remoteplay") for d in domains]),
        _settings(
            profiles=[
                {"id": "steam-remoteplay", "name": "Steam Remote Play",
                 "kind": "stream", "path": "direct", "enabled": True}
            ]
        ),
    )

    assert _targets_of(result, "svc:steam") == [], (
        "домены профиля одновременно стали route-адресатом"
    )
    assert [p["id"] for p in result["profiles"]] == ["steam-remoteplay"]
    assert result["profiles"][0]["path"] == "direct"
    assert result["profiles"][0]["domains"] == domains
    # Домены профиля покрыты профилем: в карту путей они не попадают (её ключ —
    # оверрайд конкретного домена, а путь профиля QML берёт из profile.path).
    assert result["paths"] == {}, f"пути профильных доменов появились в paths: {result['paths']}"

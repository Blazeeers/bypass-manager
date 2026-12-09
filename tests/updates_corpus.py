"""Корпуса входов golden-тестов updates (фаза 4, подшаг 4E).

Не ``test_*.py`` — pytest не собирает; импортируется ``test_updates_core.py``
и ``tools/capture_goldens_updates.py`` (единый источник входов теста и
захвата — паттерн 3C/4B/4C/4D).

Стороны (D-034): tray — версии приложения/разбор релиза/безопасный URL;
omarchy — пакетное сравнение (epoch/version/pkgrel) + is_outdated
(непакетный путь переиспользует core versions.version_key).
"""

from __future__ import annotations

# ---------------------------------------------------------------- tray

#: Входы ``version_tuple``.
VERSION_TUPLE_CASES: list[object] = [
    "2.0.10",
    "v2.0.10",
    "V9.9.9",
    "1.0",
    "1.0.0.0",
    "2.0.10-beta",     # пререлиз — отбрасывается по "-"
    "2.0.10+build",    # "+" — отбрасывается
    "2.0.x",           # нецифровая часть — None
    "",
    None,
    "мусор",
    "v",
    "10",
]

#: Входы ``is_newer``: (installed, latest).
IS_NEWER_CASES: list[tuple[str, str]] = [
    ("2.0.9", "2.0.10"),
    ("2.0.10", "2.0.9"),
    ("2.0.10", "2.0.10"),
    ("1.9", "2.0"),
    ("2.0", "2.0.0"),      # выравнивание нулями — равны
    ("v1.0", "1.0.1"),
    ("2.0.10-beta", "2.0.10"),  # пререлиз → (2,0,10) == (2,0,10) — не старше
    ("мусор", "2.0.10"),         # неразборчиво — не старше
    ("2.0.10", "мусор"),
    ("", "2.0.10"),
]

#: Входы ``release_from``: записи релиза.
RELEASE_FROM_CASES: list[dict] = [
    ({"tag": "v1.0", "version": "1.0", "url": "https://x", "size": 5,
      "digest": "abc", "published_at": "2026"}),
    ({}),
    ({"tag": None, "size": "7", "digest": None}),
    ({"size": 0}),
]

#: Входы ``safe_url``: URL (ожидается ValueError или возврат).
SAFE_URL_CASES: list[str] = [
    "https://github.com/x/y/releases/download/v1/f.zip",
    "https://objects.githubusercontent.com/x",
    "https://api.github.com/x",
    "https://codeload.github.com/x",
    "https://evil.example.com/x",
    "http://github.com/x",       # не https
    "https://github.com.evil.com/x",  # подстрока домена
    "",
    "ftp://github.com/x",
    "github.com/x",              # нет схемы
]

#: Входы ``parse_release``: GitHub-релиз (dict) или мусор.
def _release(**over):
    base = {
        "tag_name": "v1.2.3",
        "prerelease": False,
        "draft": False,
        "published_at": "2026-01-01",
        "assets": [
            {"name": "other.zip",
             "browser_download_url": "https://github.com/x/y/releases/download/v1.2.3/other.zip",
             "size": 1},
            {"name": "obhody-1.2.3.zip",
             "browser_download_url": "https://github.com/x/y/releases/download/v1.2.3/obhody-1.2.3.zip",
             "size": 100, "digest": "sha256:abc"},
        ],
    }
    base.update(over)
    return base


PARSE_RELEASE_CASES: list[tuple[str, object]] = [
    ("valid", _release()),
    ("prerelease", _release(prerelease=True)),
    ("draft", _release(draft=True)),
    ("no_tag", _release(tag_name="")),
    ("no_matching_asset", _release(assets=[{"name": "other.zip",
                                            "browser_download_url": "https://github.com/x/y/other.zip"}])),
    ("asset_non_https", _release(assets=[{"name": "obhody-1.2.3.zip",
                                          "browser_download_url": "http://github.com/x/obhody-1.2.3.zip"}])),
    ("asset_bad_host", _release(assets=[{"name": "obhody-1.2.3.zip",
                                         "browser_download_url": "https://evil.example.com/obhody-1.2.3.zip"}])),
    ("assets_not_list", _release(assets="мусор")),
    ("non_dict", "мусор"),
    ("none", None),
    ("uppercase_asset_name", _release(assets=[{"name": "OBHODY-1.2.3.ZIP",
                                               "browser_download_url": "https://github.com/x/y/obhody-1.2.3.zip"}])),
]

# -------------------------------------------------------------- omarchy

#: Входы ``strip_v``.
STRIP_V_CASES: list[object] = [
    "v4.0.11", "V4.0.11", "4.0.11", "", None, " v1.0 ", "vv1.0", "мусор",
]

#: Входы ``package_key``.
PACKAGE_KEY_CASES: list[object] = [
    "1.0.8-1",
    "1:1.0.8-1",
    "v1.0.8",
    "4.0",
    "4.0.0",
    "1.0.8-2",
    "2:3.1-1",
    "не-пакетная",
    "",
    None,
    "1.0.8-",      # пустой pkgrel
    ":1.0.8",      # пустая эпоха
]

#: Входы ``package_compare``: (installed, latest).
PACKAGE_COMPARE_CASES: list[tuple[str, str]] = [
    ("1.0.8-1", "1.0.8-2"),
    ("1.0.8-2", "1.0.8-1"),
    ("1.0.8-1", "1.0.8-1"),
    ("4.0", "4.0.0"),
    ("4.0.0", "4.0"),
    ("1.0.8", "1.0.9"),
    ("1:1.0.7-1", "v1.0.8"),   # эпоха только у installed — игнорируется
    ("1:1.0.7-1", "1:1.0.8-1"),  # эпоха у обеих — сравнивается
    ("1.0.8-1", "не-пакетная"),  # не пакетные — None
    ("", "1.0.8-1"),
]

#: Входы ``is_outdated``: (installed, latest).
IS_OUTDATED_CASES: list[tuple[str, str]] = [
    ("1.0.8-1", "1.0.8-2"),    # пакетное — устарел
    ("1.0.8-2", "1.0.8-1"),    # не устарел
    ("1.0.8-1", "1.0.8-1"),    # равен — не устарел
    ("1.0.7", "1.0.8"),        # непакетное — version_key
    ("26.3.27", "v26.3.28"),
    ("", "1.0.8"),             # пустая — не устарела (G5)
    ("1.0.8", ""),
    ("мусор", "1.0.8"),        # неразборчивая — «неизвестно», не устарела
    ("1.0.8", "мусор"),
    ("Xray 26.3.27 (test)", "26.3.28"),  # версия в середине строки
]

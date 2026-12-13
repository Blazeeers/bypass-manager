"""Кэш узлов подписки (фаза 5, подшаг 5D.4, tray ``vpn_subscription.py``).

Правило безопасности проверяется прямо в файле кэша: ни ссылки, ни URL,
ни ключа — только имя/протокол/адрес/порт (докстринг tray).
"""

from __future__ import annotations

import json
from pathlib import Path

from bypass_manager.core.services.subcache import SubscriptionCache

LINK_A = ("vless://11111111-1111-1111-1111-111111111111@example.com:443"
          "?security=tls&type=ws&path=%2F#Сервер-1")
LINK_B = ("vless://22222222-2222-2222-2222-222222222222@10.0.0.2:8443"
          "?security=reality#Второй")
BROKEN = "это-не-ссылка"


class FakeClock:
    def __init__(self, start: float = 5000.0) -> None:
        self.t = start

    def now(self) -> float:
        return self.t

    def sleep(self, seconds: float) -> None:
        self.t += seconds


class RecordingFs:
    """Fs-шов: записи пишутся в память; сбой записи — по флагу."""

    def __init__(self) -> None:
        self.files: dict[Path, str] = {}
        self.fail_write = False

    def read_text(self, path: Path) -> str:
        # контракт Fs: отсутствующий файл — OSError (как у настоящего LocalFs)
        if path not in self.files:
            raise FileNotFoundError(path)
        return self.files[path]

    def write_text(self, path: Path, text: str, *,
                   atomic: bool = True) -> None:
        if self.fail_write:
            raise OSError("диск кончился")
        self.files[path] = text

    def exists(self, path: Path) -> bool:
        return path in self.files

    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        self.files.pop(path, None)

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        pass

    def rename(self, src: Path, dst: Path) -> None:
        self.files[dst] = self.files.pop(src)

    def listdir(self, path: Path):
        return []

    def backup(self, path: Path, *, limit: int = 3) -> None:
        pass

    def read_bytes(self, path: Path) -> bytes:
        return self.files[path].encode("utf-8")

    def write_bytes(self, path: Path, data: bytes, *,
                    atomic: bool = True) -> None:
        self.write_text(path, data.decode("utf-8"))


def _cache(fs=None, **kwargs) -> SubscriptionCache:
    return SubscriptionCache(fs=fs or RecordingFs(), data_dir="/data",
                             clock=FakeClock(), **kwargs)


# ------------------------------------------------------------ save_links

def test_save_links_normalises_entries() -> None:
    cache = _cache()
    data = cache.save_links([LINK_A, LINK_B])
    assert data["state"] == "saved"
    assert data["at"] == 5000.0  # шов Clock
    servers = data["servers"]
    assert servers[0] == {"name": "Сервер-1", "protocol": "vless",
                          "host": "example.com", "port": 443}
    assert servers[1] == {"name": "Второй", "protocol": "vless",
                          "host": "10.0.0.2", "port": 8443}
    assert cache.nodes() == servers


def test_save_links_broken_skipped() -> None:
    cache = _cache()
    # невалидные для доменного parse_link: без схемы и с не-числовым портом
    data = cache.save_links([BROKEN, LINK_A, "vless://uuid@host:notport#n"])
    assert data["state"] == "saved"
    assert len(data["servers"]) == 1  # битые пропущены, LINK_A сохранён
    assert data["servers"][0]["name"] == "Сервер-1"


def test_save_links_all_broken_is_empty() -> None:
    cache = _cache()
    cache.save_links([LINK_A])  # прежние узлы есть
    data = cache.save_links([BROKEN, ""])
    # подписка действительно пуста: узлы ЗАМЕНЕНЫ пустым списком (tray)
    assert data["state"] == "empty"
    assert data["servers"] == []


# ------------------------------------------------------- правило безопасности

def test_cache_file_has_no_links_or_urls() -> None:
    fs = RecordingFs()
    cache = _cache(fs)
    cache.save_links([LINK_A])
    raw = fs.files[cache.path()]
    # ни ссылки, ни UUID, ни URL — только имя/протокол/адрес/порт
    assert "vless://" not in raw
    assert "11111111-1111-1111-1111-111111111111" not in raw
    assert "example.com:443?" not in raw
    entry = json.loads(raw)["servers"][0]
    assert set(entry) == {"name", "protocol", "host", "port"}


def test_summary_has_no_links_or_nodes() -> None:
    cache = _cache()
    cache.save_links([LINK_A, LINK_B])
    summary = cache.summary()
    assert summary == {"state": "saved", "at": 5000.0, "error": "",
                       "count": 2}
    assert "servers" not in summary


# ------------------------------------------------------------- save_failed

def test_save_failed_keeps_previous_nodes() -> None:
    cache = _cache()
    cache.save_links([LINK_A])
    data = cache.save_failed("сервер не ответил")
    assert data["state"] == "failed"
    assert data["error"] == "сервер не ответил"
    assert len(data["servers"]) == 1  # прежние узлы — последние известные
    # пустая ошибка — текст по умолчанию (tray)
    data = cache.save_failed("")
    assert data["error"] == "ошибка загрузки"


# -------------------------------------------------------------------- load

def test_load_missing_and_broken_are_empty() -> None:
    cache = _cache()
    assert cache.load()["state"] == "empty"
    fs = RecordingFs()
    cache = _cache(fs)
    fs.files[cache.path()] = "{битый json"
    assert cache.load()["state"] == "empty"
    fs.files[cache.path()] = "[1, 2]"
    assert cache.load()["state"] == "empty"


def test_load_normalises_state_and_port() -> None:
    fs = RecordingFs()
    cache = _cache(fs)
    fs.files[cache.path()] = json.dumps({
        "state": "чужое", "at": "abc", "error": "",
        "servers": [{"name": "n", "protocol": "vless", "host": "h",
                     "port": "443"}, {"name": 1}, "мусор"],
    })
    data = cache.load()
    # чужое состояние → saved (узлы есть); at — 0.0; порт — int; мусор мимо
    assert data["state"] == "saved"
    assert data["at"] == 0.0
    assert data["servers"] == [{"name": "n", "protocol": "vless",
                                "host": "h", "port": 443},
                               {"name": "1", "protocol": "", "host": "",
                                "port": None}]


def test_load_bad_port_is_none() -> None:
    fs = RecordingFs()
    cache = _cache(fs)
    fs.files[cache.path()] = json.dumps(
        {"state": "saved", "servers": [{"name": "n", "protocol": "vless",
                                        "host": "h", "port": "не-число"}]})
    assert cache.load()["servers"][0]["port"] is None


def test_i06_infinite_port_does_not_break_load() -> None:
    # Аудит c2dbaa8, I06: 1e400 декодируется в бесконечность; int(inf)
    # бросал OverflowError и ломал load/summary/save_failed. Битый порт —
    # None, остальные узлы сохраняются.
    fs = RecordingFs()
    cache = _cache(fs)
    fs.files[cache.path()] = json.dumps({
        "state": "saved",
        "servers": [{"name": "bad", "protocol": "vless", "host": "h",
                     "port": 1e400},
                    {"name": "good", "protocol": "vless", "host": "h2",
                     "port": 443}],
    })
    data = cache.load()
    assert data["servers"][0]["port"] is None
    assert data["servers"][1]["port"] == 443


# ----------------------------------------------------------------- summary

def test_summary_loading_flag() -> None:
    cache = _cache()
    cache.save_links([LINK_A])
    cache.save_failed("сбой")
    summary = cache.summary(loading=True)
    assert summary["state"] == "loading"
    assert summary["error"] == ""  # при загрузке ошибка экрана не показывается
    assert summary["count"] == 1  # прежние узлы сохранены как последние


# ------------------------------------------------------------------- clear

def test_clear_removes_cache() -> None:
    fs = RecordingFs()
    cache = _cache(fs)
    cache.save_links([LINK_A])
    assert cache.path() in fs.files
    cache.clear()
    assert cache.path() not in fs.files
    cache.clear()  # повтор — без падения (missing_ok)


# ------------------------------------------------------- best-effort запись

def test_write_failure_warns_but_returns_data() -> None:
    fs = RecordingFs()
    fs.fail_write = True
    warnings: list[str] = []
    cache = _cache(fs, on_warn=lambda text: warnings.append(text))
    data = cache.save_links([LINK_A])
    # сбой кэша не роняет обновление списка: данные возвращены, шторм warn
    assert data["state"] == "saved" and len(data["servers"]) == 1
    assert warnings == ["кэш подписки не записан: OSError"]


def test_save_links_none_is_empty() -> None:
    cache = _cache()
    cache.save_links([LINK_A])
    data = cache.save_links(None)  # None — как пустой список (подписка пуста)
    assert data["state"] == "empty" and data["servers"] == []


def test_on_warn_missing_write_failure_silent() -> None:
    fs = RecordingFs()
    fs.fail_write = True
    cache = _cache(fs)  # on_warn не задан — сбой записи молчит, данные есть
    data = cache.save_links([LINK_A])
    assert data["state"] == "saved" and len(data["servers"]) == 1


def test_on_warn_exception_swallowed() -> None:
    fs = RecordingFs()
    fs.fail_write = True

    def bad_warn(text):
        raise RuntimeError("журнал лёг")

    cache = _cache(fs, on_warn=bad_warn)
    data = cache.save_links([LINK_A])  # не падает
    assert data["state"] == "saved"

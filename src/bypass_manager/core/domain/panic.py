"""Чистое ядро panic — владение системным прокси (PLAN.md 4D, D-033).

База — чистые функции bypass-tray v2.0.3.1 (``panic.py``): правило
владения системным прокси (наш ли ``ProxyServer``/PAC) и константы пробы.
Это ядро решения «трогать ли системный прокси при panic/деинсталляции»:
чужой прокси не трогаем вовсе.

Что НЕ перенесено и почему (фаза 5): ``restore_system_proxy``/``_stop_vpn``/
``_stop_tun``/``_refresh_wininet`` (реестр/netsh/процессы — I/O),
``own_proxy_port``/``proxy_is_ours`` (фолбэк ``config.load_config()`` —
I/O; приложение передаёт порт/умолчание), ``_query_value`` (winreg),
``_read_proxy_backup``/``_drop_proxy_backup`` (файлы). Оркестрация panic
с дедлайном (PLAN: «panic с дедлайном 200 с») — прикладная, с I/O-шагами.

Расхождение сторон (D-033): tray panic — возврат системного прокси и
остановка VPN/TUN (Windows: реестр/netsh); omarchy panic — ``disable_all``
(systemctl user stop VPN/tgws/autoconnect + проба) — Linux, другой
механизм. Ядро несёт чистое правило владения прокси (общее для решения
«трогать/не трогать»); механизмы остановки — адаптеры фазы 5.

``kill_exact_path`` (PLAN: «kill по точному пути») — контракт порта
Process (фаза 0): суперсет tray-подхода «по имени» (``taskkill /im``);
omarchy убивает по точному пути бинарника. Реализация — адаптеры фазы 5.
"""

from __future__ import annotations

import re
from urllib.parse import urlsplit

PROBE_URL = "https://www.gstatic.com/generate_204"
PROBE_OK = (200, 204)
#: Отказ изолированного профиля: единый текст для панели, API и журнала.
ISOLATED_ERROR = "изолированный профиль: системные действия запрещены"
#: Чужой системный прокси: не наш — не трогаем вовсе.
FOREIGN_PROXY_REASON = ("системный прокси настроен другой программой — "
                        "не трогаю")
#: Метка нашего PAC и прокси в реестре.
PROXY_MARKER = "bypass-tray"
#: Локальные адреса, на которых слушает наш прокси.
PROXY_LOCAL_HOSTS = ("127.0.0.1", "localhost", "[::1]")

#: Локальные хосты без скобок: так их отдаёт ``urlsplit`` для ``[::1]``.
LOCAL_HOSTS_BARE = frozenset(host.strip("[]").casefold()
                             for host in PROXY_LOCAL_HOSTS)


def has_port(text: str, port: int) -> bool:
    """Есть ли в строке именно этот номер порта, а не часть другого числа.

    Копия tray ``_has_port``.
    """
    return bool(re.search(rf"(?<!\d){int(port)}(?!\d)", text))


def split_proxy_endpoint(entry: str) -> tuple[str, str]:
    """«http=127.0.0.1:10818» → (host, port); без порта второй пустой.

    Копия tray ``_split_proxy_endpoint``. Хост возвращается целиком и в
    нижнем регистре: ``[::1]`` сохраняет скобки, чтобы совпадать с
    ``PROXY_LOCAL_HOSTS``.
    """
    value = str(entry or "").strip()
    if "=" in value:
        value = value.split("=", 1)[1].strip()
    if value.startswith("["):
        end = value.find("]")
        if end < 0:
            return value.casefold(), ""
        host = value[:end + 1]
        rest = value[end + 1:]
        port = rest[1:] if rest.startswith(":") else ""
        return host.casefold(), port.strip()
    if ":" not in value:
        return value.casefold(), ""
    host, _sep, port = value.rpartition(":")
    return host.casefold(), port.strip()


def proxy_server_is_ours(server, port: int) -> bool:
    """Наш ли ``ProxyServer``: локальный порт Xray или метка программы.

    Копия tray ``proxy_server_is_ours``. Хост сверяется целиком, а не
    подстрокой: ``127.0.0.1.evil:10818`` и ``corp.local/127.0.0.1:10818``
    чужие, хотя содержат наш адрес.
    """
    text = str(server or "").strip().lower()
    if not text:
        return False
    if PROXY_MARKER in text:
        return True
    for entry in text.split(";"):
        host, entry_port = split_proxy_endpoint(entry)
        if host in PROXY_LOCAL_HOSTS and entry_port == str(int(port)):
            return True
    return False


def proxy_pac_is_ours(url, port: int) -> bool:
    """Наш ли PAC: точный локальный адрес **и** метка в пути или порт Xray.

    Копия tray ``proxy_pac_is_ours``. issue #3 ревью, W05: точный локальный
    адрес проверяется ПЕРВЫМ — прежняя подстрока с меткой во всём URL
    срабатывала и на чужом хосте (``https://corp.test/bypass-tray.pac`` →
    True), и tray удалял чужой AutoConfigURL. Метка ищется в пути (наш PAC
    отдаётся по пути с меткой), а не в параметрах запроса.
    """
    text = str(url or "").strip().lower()
    if not text:
        return False
    try:
        parts = urlsplit(text)
    except ValueError:
        return False
    if (parts.hostname or "").casefold() not in LOCAL_HOSTS_BARE:
        return False
    if PROXY_MARKER in (parts.path or ""):
        return True
    return has_port(text, int(port))

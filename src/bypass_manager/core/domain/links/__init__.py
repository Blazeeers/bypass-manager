"""Разбор ссылок и подписок VPN: vless/vmess/trojan/ss/socks, JSON-конфиги.

Эталон — ``vpn_import.py`` + парсинг ``xray.py`` из bypass-tray (чище и
покрытее). Надмножество схем из монолита omavpn (socks/socks5/shadowsocks,
``SHARE_LINK_UNSUPPORTED``, ``parse_share_links`` с явной ошибкой
неподдерживаемых схем) — фаза 3, подшаг 3A.2; расхождения и решения —
docs/decisions.md D-025.

Отличие от эталона (docs/decisions.md, D-005): домен не логирует —
``_warn_once`` эталона здесь нет, flow без tcp отбрасывается молча;
предупреждение поднимает слой сервисов.
"""

from .import_input import (
    MAX_INPUT_BYTES,
    MAX_LINKS,
    NO_SERVERS_ERROR,
    decode_subscription,
    parse_input,
)
from .parsing import (
    SHARE_LINK_UNSUPPORTED,
    SUPPORTED_SCHEMES,
    links_from_text,
    parse_link,
    parse_share_links,
    parse_socks,
    parse_ss,
    parse_trojan,
    parse_vless,
    parse_vmess,
)

__all__ = [
    "MAX_INPUT_BYTES",
    "MAX_LINKS",
    "NO_SERVERS_ERROR",
    "SHARE_LINK_UNSUPPORTED",
    "SUPPORTED_SCHEMES",
    "decode_subscription",
    "links_from_text",
    "parse_input",
    "parse_link",
    "parse_share_links",
    "parse_socks",
    "parse_ss",
    "parse_trojan",
    "parse_vless",
    "parse_vmess",
]

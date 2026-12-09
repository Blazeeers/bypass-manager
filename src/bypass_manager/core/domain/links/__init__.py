"""Разбор ссылок и подписок VPN: vless/vmess/trojan/ss, JSON-конфиги.

Эталон — ``vpn_import.py`` + парсинг ``xray.py`` из bypass-tray (чище и
покрытее); linux-специфика ``bin/omavpn`` (parse_share_links) сверяется в
фазе 2 по golden-тестам (PLAN.md §4, §9).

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
    SUPPORTED_SCHEMES,
    links_from_text,
    parse_link,
    parse_ss,
    parse_trojan,
    parse_vless,
    parse_vmess,
)

__all__ = [
    "MAX_INPUT_BYTES",
    "MAX_LINKS",
    "NO_SERVERS_ERROR",
    "SUPPORTED_SCHEMES",
    "decode_subscription",
    "links_from_text",
    "parse_input",
    "parse_link",
    "parse_ss",
    "parse_trojan",
    "parse_vless",
    "parse_vmess",
]

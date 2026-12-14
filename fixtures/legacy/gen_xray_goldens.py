"""Генерация золотых конфигов Xray из Python-эталона (карточка E05).

Запуск из корня репозитория: ``python fixtures/legacy/gen_xray_goldens.py``.
Результат — fixtures/legacy/expected/xray/*.json; Go-тест config_test_golden
сравнивает структуры (порядок ключей не значим, значим порядок списков).
"""

from __future__ import annotations

import json
from pathlib import Path

from bypass_manager.core.domain.xraygeneration import build_config

OUT = Path(__file__).parent / "expected" / "xray"

SERVER = {
    "name": "test",
    "host": "example.invalid",
    "port": 443,
    "outbound": {"protocol": "vless", "settings": {"vnext": []}},
}


def main() -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    scenarios = {
        "xray-basic": dict(server=SERVER, port=10810),
        "xray-all": dict(server=SERVER, port=10810, routing_mode="all",
                         direct_domains=["audit.example"]),
        "xray-tun": dict(server=SERVER, port=10810, tun_enabled=True,
                         user_routes={"direct.example": "direct"}),
        "xray-fallback": dict(server=SERVER, port=10810, stream_fallback=True,
                              game_via_proxy=True),
    }
    for name, kwargs in scenarios.items():
        built = build_config(**kwargs)
        (OUT / f"{name}.json").write_text(
            json.dumps(built, ensure_ascii=False, indent=1, sort_keys=False),
            encoding="utf-8",
        )
        print(f"{name}: warnings={built.warnings}")


if __name__ == "__main__":
    main()
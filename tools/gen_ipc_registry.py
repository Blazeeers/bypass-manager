#!/usr/bin/env python3
"""Генерация ``contracts/ipc/v1/registry.json`` из Python-реестра (план §4.1).

Python-реестр ``bypass_manager.daemon.registry`` — источник правды для
демона; файл ``registry.json`` — зеркало для клиентов и инструментов.
Расхождение зеркала с реестром ловит ``tests/ipc/test_registry.py``
(сверка отпечатка), поэтому файл не правилить вручную — только перегенерацией.

Запуск: ``python tools/gen_ipc_registry.py [--check]``. ``--check`` сверяет
существующий файл с реестром и возвращает ненулевой код при расхождении
(для CI без записи).
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_manager.daemon import protocol, registry  # noqa: E402

OUT = ROOT / "contracts" / "ipc" / "v1" / "registry.json"


def build_registry_doc() -> dict:
    """Собрать зеркало реестра: константы протокола + методы."""
    methods: dict[str, dict] = {}
    for name in sorted(registry.REGISTRY):
        spec = registry.REGISTRY[name]
        methods[name] = {
            "service": spec["service"],
            "family": spec["family"],
            "min_api": spec["min_api"],
            "capability": spec["capability"],
            "op_type": spec["op_type"],
            "channels": list(spec["channels"]),
            "resources": list(spec["resources"]),
            # enum в реестре — кортеж; в JSON это массив. Приводим к списку,
            # чтобы собранный документ равнялся разобранному из файла
            # (аудит d5d0ed4, N04: полная сверка зеркала).
            "params": {field: {key: (list(val) if key == "enum" else val)
                               for key, val in pspec.items()}
                       for field, pspec in spec["params"].items()},
            "errors": list(spec["errors"]),
            "masking": list(spec["masking"]),
        }
    return {
        "api_version": protocol.API_VERSION,
        "data_schema": protocol.DATA_SCHEMA,
        "snapshot_schema": protocol.SNAPSHOT_SCHEMA,
        "message_limits": {
            "max_message_bytes": protocol.MAX_MESSAGE_BYTES,
            "max_depth": protocol.MAX_DEPTH,
            "max_pending_requests": protocol.MAX_PENDING_REQUESTS,
            "max_event_queue": protocol.MAX_EVENT_QUEUE,
            "max_connections": protocol.MAX_CONNECTIONS,
            "max_event_buffer": protocol.MAX_EVENT_BUFFER,
        },
        "channels": list(protocol.CHANNELS),
        "capabilities": list(protocol.CAPABILITIES),
        "error_codes": protocol.ERROR_CODES,
        "job_states": list(protocol.JOB_STATES),
        "job_terminal": list(protocol.JOB_TERMINAL),
        "methods": methods,
    }


def render(doc: dict) -> str:
    return json.dumps(doc, ensure_ascii=False, indent=2) + "\n"


def main(argv: list[str] | None = None) -> int:
    # Windows выбирает cp1252 для перенаправленного stdout даже при
    # русскоязычных сообщениях. Не меняем потоки вызывающего приложения.
    for stream in (sys.stdout, sys.stderr):
        if stream is not None and stream in (sys.__stdout__, sys.__stderr__):
            stream.reconfigure(encoding="utf-8", errors="replace")
    parser = argparse.ArgumentParser(
        description="Сгенерировать contracts/ipc/v1/registry.json из реестра.")
    parser.add_argument("--check", action="store_true",
                        help="не писать, а сверить существующий файл")
    args = parser.parse_args(argv)

    text = render(build_registry_doc())
    if args.check:
        if not OUT.exists():
            print(f"registry.json отсутствует: {OUT}", file=sys.stderr)
            return 1
        current = OUT.read_text(encoding="utf-8")
        if current != text:
            print("registry.json устарел — перегенерируйте "
                  "(python tools/gen_ipc_registry.py)", file=sys.stderr)
            return 1
        print("registry.json актуален")
        return 0

    OUT.parent.mkdir(parents=True, exist_ok=True)
    OUT.write_text(text, encoding="utf-8")
    print(f"записан {OUT} ({len(build_registry_doc()['methods'])} методов)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

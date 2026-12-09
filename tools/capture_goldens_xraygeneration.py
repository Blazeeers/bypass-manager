#!/usr/bin/env python3
"""Захват замороженных golden для ``core/domain/xraygeneration.py`` (3C).

Источник кейсов — ``tests/xraygen_corpus.py`` (единый для теста и захвата).
Монолит-сверка: tray ``build_config`` и ядро вызываются на одинаковых
входах; при расхождении захват прерывается — golden недостоверен.

Запуск:
    python3 tools/capture_goldens_xraygeneration.py

Пишет ``tests/goldens/xraygeneration_corpus.json``.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))
sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))

GOLDENS = ROOT / "tests" / "goldens" / "xraygeneration_corpus.json"


def main() -> int:
    from bypass_tray import xray as tray_xray
    from xraygen_corpus import CASES, case_inputs

    from bypass_manager.core.domain import xraygeneration as core_gen

    captured = []
    failures = 0
    for name, overrides in CASES:
        server, kwargs = case_inputs(name, overrides)
        tray_out = tray_xray.build_config(server, **kwargs)
        core_out = core_gen.build_config(server, **kwargs)
        if (dict(tray_out) != dict(core_out)
                or list(tray_out.warnings) != list(core_out.warnings)):
            failures += 1
            print(f"РАСХОЖДЕНИЕ {name}:")
            if dict(tray_out) != dict(core_out):
                for key in sorted(set(tray_out) | set(core_out)):
                    if tray_out.get(key) != core_out.get(key):
                        print(f"  ключ {key}: tray/ядро различаются")
            if list(tray_out.warnings) != list(core_out.warnings):
                print(f"  warnings: tray={list(tray_out.warnings)!r} "
                      f"ядро={list(core_out.warnings)!r}")
            continue
        captured.append({
            "name": name,
            "server": server,
            "kwargs": kwargs,
            "expected_cfg": dict(tray_out),
            "expected_warnings": list(tray_out.warnings),
        })
        print(f"OK {name}: предупреждений {len(tray_out.warnings)}")

    if failures:
        print(f"захват прерван: {failures} расхождений — golden не записан")
        return 1
    GOLDENS.parent.mkdir(parents=True, exist_ok=True)
    GOLDENS.write_text(
        json.dumps(captured, ensure_ascii=False, indent=2, sort_keys=True)
        + "\n", encoding="utf-8")
    print(f"записано кейсов: {len(captured)} → {GOLDENS.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())

#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Генератор эталонных данных (карточка A05).

Прогоняет синтетический вход через Python-эталон (bypass_manager.core.domain
.links) и сохраняет ожидаемый результат, код ошибки и наблюдаемые эффекты.
Секреты — синтетические (подменены до запуска старого кода).

Запуск (из корня репозитория, окружение .venv-a02):
    python fixtures/legacy/generator.py            # генерация expected/ + metadata.json
    python fixtures/legacy/generator.py --check    # две генерации идентичны (детерминизм)
    python fixtures/legacy/generator.py --selftest # подмена поля: сравнение называет путь и ID
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import shutil
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "src"))

from bypass_manager.core.domain.links import (  # noqa: E402
    NO_SERVERS_ERROR,
    decode_subscription,
    links_from_text,
    parse_input,
    parse_link,
    parse_share_links,
)

HERE = Path(__file__).resolve().parent
INPUTS = HERE / "inputs" / "links.json"
EXPECTED = HERE / "expected"
METADATA = HERE / "metadata.json"

UUID = "11111111-2222-3333-4444-555555555555"


def _b64(obj) -> str:
    return base64.b64encode(json.dumps(obj, ensure_ascii=False).encode()).decode()


def _vmess(payload: dict) -> str:
    return "vmess://" + _b64(payload)


def build_scenarios() -> list[dict]:
    vless_base = f"vless://{UUID}@example.invalid:443"
    ws_payload = {"add": "example.invalid", "port": 443, "id": UUID,
                  "ps": "ws", "net": "ws", "path": "/ws",
                  "host": "cdn.example.invalid", "tls": "tls",
                  "sni": "example.invalid"}
    return [
        {"id": "vless-min", "format": "vless", "expect": "ok",
         "input": vless_base + "?encryption=none&security=tls#min"},
        {"id": "vless-ws", "format": "vless", "expect": "ok",
         "input": vless_base + "?type=ws&security=tls&path=%2Fws&host=cdn.example.invalid&sni=example.invalid&fp=chrome#ws"},
        {"id": "vless-reality", "format": "vless", "expect": "ok",
         "input": vless_base + "?type=tcp&security=reality&sni=www.example.invalid&fp=chrome&pbk=TESTPUBLICKEY&sid=ab12&flow=xtls-rprx-vision#reality"},
        {"id": "vless-ipv6", "format": "vless", "expect": "ok",
         "input": f"vless://{UUID}@[::1]:443?security=none#v6"},
        {"id": "vless-encoded-fragment", "format": "vless", "expect": "ok",
         "input": vless_base + "?security=none#%D0%B8%D0%BC%D1%8F%20%D1%82%D0%B5%D1%81%D1%82"},
        {"id": "vless-err-noid", "format": "vless", "expect": "error",
         "input": "vless://@example.invalid:443"},
        {"id": "vless-err-nohost", "format": "vless", "expect": "error",
         "input": f"vless://{UUID}:443"},
        {"id": "vless-err-port0", "format": "vless", "expect": "error",
         "input": f"vless://{UUID}@example.invalid:0"},
        {"id": "vmess-min", "format": "vmess", "expect": "ok",
         "input": _vmess({"add": "example.invalid", "port": 443, "id": UUID,
                          "ps": "min", "net": "tcp"})},
        {"id": "vmess-ws", "format": "vmess", "expect": "ok",
         "input": _vmess(ws_payload)},
        {"id": "vmess-err-notjson", "format": "vmess", "expect": "error",
         "input": "vmess://bm90LWpzb24="},
        {"id": "trojan-min", "format": "trojan", "expect": "ok",
         "input": "trojan://testpass@example.invalid:443?security=tls&sni=example.invalid#min"},
        {"id": "trojan-err-empty-pass", "format": "trojan", "expect": "error",
         "input": "trojan://@example.invalid:443"},
        {"id": "ss-b64", "format": "ss", "expect": "ok",
         "input": "ss://" + _b64("chacha20-ietf-poly1305:testpass") + "@example.invalid:8388#ss"},
        {"id": "ss-plain", "format": "ss", "expect": "ok",
         "input": "ss://chacha20-ietf-poly1305:testpass@example.invalid:8388#ss"},
        {"id": "ss-err-invalid", "format": "ss", "expect": "error",
         "input": "ss://invalid"},
        {"id": "socks-min", "format": "socks", "expect": "ok",
         "input": "socks://example.invalid:1080#socks"},
        {"id": "socks-err-empty", "format": "socks", "expect": "error",
         "input": "socks://"},
        {"id": "text-mixed", "format": "links_from_text", "expect": "ok",
         "input": f"noise\n{vless_base}?security=none#a\ngarbage\n{vless_base}?security=none#b\n"},
        {"id": "text-empty", "format": "links_from_text", "expect": "ok",
         "input": ""},
        {"id": "share-unsupported", "format": "share_links", "expect": "ok",
         "input": "hysteria2://testpass@example.invalid:443"},
        {"id": "share-mixed", "format": "share_links", "expect": "ok",
         "input": f"{vless_base}?security=none#a\nhysteria2://testpass@example.invalid:443\n"},
        {"id": "sub-base64", "format": "parse_input", "expect": "ok",
         "input": base64.b64encode(
             f"{vless_base}?security=none#a\n{vless_base}?security=none#b\n".encode()
         ).decode()},
        {"id": "sub-plain", "format": "parse_input", "expect": "ok",
         "input": f"{vless_base}?security=none#a\n{vless_base}?security=none#b\n"},
        {"id": "input-empty", "format": "parse_input", "expect": "ok",
         "input": ""},
    ]


def run_scenario(sc: dict) -> dict:
    fmt, text = sc["format"], sc["input"]
    try:
        if fmt in ("vless", "vmess", "trojan", "ss", "socks"):
            result = parse_link(text)
        elif fmt == "links_from_text":
            result = links_from_text(text)
        elif fmt == "share_links":
            result = parse_share_links(text)
        elif fmt == "parse_input":
            result = parse_input(text)
        else:
            raise AssertionError(f"неизвестный формат: {fmt}")
        return {"ok": True, "result": result}
    except Exception as exc:  # noqa: BLE001 — эталон фиксирует факт ошибки
        return {"ok": False, "error_type": type(exc).__name__, "error": str(exc)}


def canonical(obj) -> str:
    return json.dumps(obj, ensure_ascii=False, sort_keys=True, indent=2) + "\n"


def sha256_text(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


REQUIREMENTS = {
    "vless": "FMT-VLESS", "vmess": "FMT-VMess", "trojan": "FMT-TROJAN",
    "ss": "FMT-SS", "socks": "FMT-SOCKS", "links_from_text": "FMT-VLESS",
    "share_links": "FMT-VLESS", "parse_input": "FMT-SUBSCRIPTION",
}


def generate(out_dir: Path) -> dict:
    scenarios = build_scenarios()
    meta_scenarios = []
    for sc in scenarios:
        outcome = run_scenario(sc)
        text = canonical(outcome)
        (out_dir / (sc["id"] + ".json")).write_text(text, encoding="utf-8")
        meta_scenarios.append({
            "id": sc["id"],
            "format": sc["format"],
            "requirement": REQUIREMENTS[sc["format"]],
            "expect": sc["expect"],
            "input_sha256": sha256_text(sc["input"]),
            "output_sha256": sha256_text(text),
            "normalizer": "json sort_keys, ensure_ascii=False, indent=2; "
                          "вход синтетический — изменчивых полей нет",
            "divergence": "",
        })
    meta = {
        "generator": "fixtures/legacy/generator.py",
        "generator_sha256": sha256_text(Path(__file__).read_text(encoding="utf-8")),
        "reference": "bypass_manager.core.domain.links (Python-эталон)",
        "determinism": "две генерации идентичны побайтово (--check)",
        "scenarios": meta_scenarios,
    }
    return meta


def compare(expected: dict, actual: dict, path: str = "") -> list[str]:
    """Сравнение с указанием пути к полю (для --selftest)."""
    diffs: list[str] = []
    if isinstance(expected, dict) and isinstance(actual, dict):
        for key in sorted(set(expected) | set(actual)):
            p = f"{path}.{key}" if path else key
            if key not in expected:
                diffs.append(f"{p}: только в актуальном")
            elif key not in actual:
                diffs.append(f"{p}: только в эталоне")
            else:
                diffs.extend(compare(expected[key], actual[key], p))
    elif isinstance(expected, list) and isinstance(actual, list):
        if len(expected) != len(actual):
            diffs.append(f"{path}: длина {len(expected)} != {len(actual)}")
        for i, (e, a) in enumerate(zip(expected, actual)):
            diffs.extend(compare(e, a, f"{path}[{i}]"))
    elif expected != actual:
        diffs.append(f"{path}: {expected!r} != {actual!r}")
    return diffs


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--check", action="store_true",
                    help="детерминизм: повторная генерация идентична")
    ap.add_argument("--selftest", action="store_true",
                    help="подмена поля: сравнение называет путь и ID")
    args = ap.parse_args()

    if not INPUTS.exists():
        INPUTS.parent.mkdir(parents=True, exist_ok=True)
        INPUTS.write_text(canonical(build_scenarios()), encoding="utf-8")

    if args.check:
        tmp = Path(tempfile.mkdtemp(prefix="legacy-check-"))
        try:
            meta_tmp = generate(tmp)
            for sc in build_scenarios():
                a = (tmp / (sc["id"] + ".json")).read_bytes()
                b = (EXPECTED / (sc["id"] + ".json")).read_bytes()
                if a != b:
                    print(f"ДЕТЕРМИНИЗМ НАРУШЕН: {sc['id']}")
                    return 1
            print(f"детерминизм ок: {len(build_scenarios())} сценариев идентичны")
        finally:
            shutil.rmtree(tmp, ignore_errors=True)
        return 0

    if args.selftest:
        sc = build_scenarios()[0]
        expected = json.loads((EXPECTED / (sc["id"] + ".json")).read_text(encoding="utf-8"))
        actual = json.loads(json.dumps(expected))
        actual["result"]["host"] = "podmeneno.invalid"
        diffs = compare(expected, actual)
        if not diffs or not any("result.host" in d for d in diffs):
            print("САМОТЕСТ ПРОВАЛЕН: подмена не обнаружена:", diffs)
            return 1
        print(f"самтест ок: {sc['id']} -> {diffs[0]}")
        return 0

    EXPECTED.mkdir(exist_ok=True)
    meta = generate(EXPECTED)
    METADATA.write_text(canonical(meta), encoding="utf-8")
    print(f"сгенерировано: {len(meta['scenarios'])} сценариев -> {EXPECTED}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
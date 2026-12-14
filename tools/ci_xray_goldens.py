#!/usr/bin/env python3
"""CI: ``xray -test`` по golden-конфигам на обеих ОС (фаза 3, подшаг 3D).

Две фазы:
    python3 tools/ci_xray_goldens.py install  # скачать xray из манифеста
                                              # (закреплённый тег + sha256
                                              # до распаковки)
    python3 tools/ci_xray_goldens.py test     # прогнать ``xray -test`` по
                                              # всем golden-конфигам

Установка переиспользует механизмы ядра (PLAN.md §9, фаза 3 — «CI
ставит ядро из манифеста»): валидация схемы (``domain.manifest.validate``),
определение платформы (``detect_platform``), сборка URL (``asset_url`` —
закреплённый тег, «latest» не используется никогда). Загрузка — stdlib
urllib; sha256 сверяется ДО распаковки; несовпадение — отказ.

Тест материализует конфиги из ``tests/goldens/*.json`` (трансформация 3A —
6 кейсов + генерация 3C — 16 кейсов) во временный каталог, правит путь
лога (``log.error`` в golden — детерминированный путь захвата, для CI
непригоден) и запускает ``xray -test -c <config>`` с
``XRAY_LOCATION_ASSET`` на каталог geo-файлов (паттерн tray
``blocked._xray_test``).
"""

from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
import platform
import struct
import subprocess
import sys
import tempfile
import urllib.request
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))


def _utf8_stdout() -> None:
    """Консоль Windows может быть не-UTF-8 (cp1252): русский вывод в логах
    CI не должен ронять инструмент (UnicodeEncodeError на кириллице —
    прогон 48356563762 поймал это на xray-test windows; тот же урок,
    что и в validate_manifest.py/stats.py)."""
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass

# Аудит d5d0ed4, Q03: манифест переехал внутрь пакета ядра.
MANIFEST = ROOT / "src" / "bypass_manager" / "manifest" / "components.json"
GOLDEN_TRANSFORM = ROOT / "tests" / "goldens" / "xrayconfig_transform.json"
GOLDEN_GENERATION = ROOT / "tests" / "goldens" / "xraygeneration_corpus.json"
COMPONENT = "xray"


def _xray_home() -> Path:
    """Каталог установки: RUNNER_TEMP (CI) или временный каталог (локально)."""
    base = os.environ.get("RUNNER_TEMP") or tempfile.gettempdir()
    return Path(base) / "xray-manifest"


def _binary(home: Path) -> Path:
    return home / ("xray.exe" if os.name == "nt" else "xray")


def install() -> int:
    from bypass_manager.core.domain.manifest import (
        asset_url,
        detect_platform,
        validate,
    )

    manifest = json.loads(MANIFEST.read_text(encoding="utf-8"))
    errors, _todos = validate(manifest)
    if errors:
        print("Манифест невалиден:", *errors, sep="\n  ")
        return 1
    component = manifest["components"][COMPONENT]
    key = detect_platform(sys.platform, platform.machine(),
                         exe64=struct.calcsize("P") == 8)
    if key is None:
        print(f"Платформа {sys.platform}/{platform.machine()} — "
              f"нет в манифесте (честный отказ, §5.5.1)")
        return 1
    asset = (component.get("assets") or {}).get(key)
    if not isinstance(asset, dict) or not asset:
        print(f"У компонента {COMPONENT!r} нет ассета для {key}")
        return 1
    url = asset_url(component, asset)
    expected = str(asset.get("sha256") or "").strip().lower()
    print(f"Манифест: {COMPONENT} {component.get('pinned')} [{key}]")
    print(f"Скачиваю: {url}")
    try:
        with urllib.request.urlopen(url, timeout=120) as response:
            data = response.read()
    except OSError as exc:
        print(f"Скачивание не удалось: {exc}")
        return 1
    got = hashlib.sha256(data).hexdigest()
    if got != expected:
        print(f"sha256 НЕ СОВПАЛ: ожидался {expected}, получен {got}")
        return 1
    print(f"sha256 ОК: {got}")
    home = _xray_home()
    home.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(io.BytesIO(data)) as bundle:
        bundle.extractall(home)
    binary = _binary(home)
    if not binary.is_file():
        print(f"В архиве нет исполняемого файла {binary.name}")
        return 1
    if os.name != "nt":
        os.chmod(binary, 0o755)
    print(f"Установлен: {binary}")
    return 0


def _configs() -> list[tuple[str, dict]]:
    cases: list[tuple[str, dict]] = []
    for case in json.loads(GOLDEN_TRANSFORM.read_text(encoding="utf-8")):
        cases.append((f"transform/{case['name']}", case["expected_cfg"]))
    for case in json.loads(GOLDEN_GENERATION.read_text(encoding="utf-8")):
        cases.append((f"generation/{case['name']}", case["expected_cfg"]))
    return cases


def _prepare(cfg: dict, folder: Path, index: int) -> Path:
    """Копия конфига с пригодным для CI путём лога; JSON-файл на диск."""
    cfg = json.loads(json.dumps(cfg))
    log = cfg.get("log")
    if isinstance(log, dict) and "error" in log:
        log["error"] = str(folder / f"xray-error-{index}.log")
    path = folder / f"config-{index}.json"
    path.write_text(json.dumps(cfg, ensure_ascii=False), encoding="utf-8")
    return path


def test() -> int:
    home = _xray_home()
    binary = _binary(home)
    if not binary.is_file():
        print(f"Нет {binary} — сначала фаза install")
        return 1
    folder = Path(tempfile.mkdtemp(prefix="xray-goldens-"))
    env = dict(os.environ, XRAY_LOCATION_ASSET=str(home))
    cases = _configs()
    failed = 0
    for index, (name, cfg) in enumerate(cases):
        config_path = _prepare(cfg, folder, index)
        try:
            completed = subprocess.run(
                [str(binary), "-test", "-c", str(config_path)],
                capture_output=True, text=True, timeout=120, env=env,
                # xray печатает UTF-8 на всех платформах; консоль Windows
                # (cp1252) не должна ронять разбор его вывода.
                encoding="utf-8", errors="replace")
        except (OSError, subprocess.SubprocessError) as exc:
            failed += 1
            print(f"FAIL {name}: запуск не удался: {exc}")
            continue
        if completed.returncode != 0:
            failed += 1
            print(f"FAIL {name}:")
            print((completed.stderr or completed.stdout).strip()[:600])
        else:
            print(f"OK {name}")
    print(f"Итог: {len(cases) - failed}/{len(cases)} golden-конфигов прошло "
          f"xray -test")
    return 1 if failed else 0


def main() -> int:
    parser = argparse.ArgumentParser(
        description="CI xray -test по golden-конфигам (фаза 3, 3D)")
    parser.add_argument("phase", choices=("install", "test"))
    args = parser.parse_args()
    return install() if args.phase == "install" else test()


if __name__ == "__main__":
    _utf8_stdout()
    sys.exit(main())

#!/usr/bin/env python3
"""CI: сквозной запуск демона из установленного колеса (аудит d5d0ed4, Q07).

Запускает демон из УСТАНОВЛЕННОГО пакета (рабочий профиль, БЕЗ ``--simulate``),
ждёт ``endpoint.json``, подключается IPC-клиентом и выполняет ``core.hello`` +
``core.health`` + ``state.get``, сверяет ответы и корректно останавливает демон.

Запуск — из чистого окружения с установленными ``bypass-manager`` и
``bypass-manager-ipc-client`` (дерево исходников на пути не используется для
рантайма). Коды возврата: 0 — пройдено, 1 — провалено.
"""

from __future__ import annotations

import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path


def _utf8_stdout() -> None:
    """Консоль Windows может быть не-UTF-8 (cp1252): кириллица в логах CI
    не должна ронять инструмент (тот же урок, что в validate_manifest.py)."""
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass


def main() -> int:
    _utf8_stdout()
    from bypass_manager_ipc import IpcClient, read_endpoint

    data_dir = Path(tempfile.mkdtemp(prefix="bm-e2e-"))
    proc = subprocess.Popen(
        [sys.executable, "-m", "bypass_manager.daemon",
         "--data-dir", str(data_dir)],
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        encoding="utf-8", errors="replace")
    try:
        # Демон занимает эндпоинт и пишет endpoint.json — ждём появления.
        info = None
        deadline = time.time() + 30
        while time.time() < deadline:
            if proc.poll() is not None:
                out = proc.stdout.read() if proc.stdout else ""
                print(f"ОШИБКА: демон завершился ранее времени: "
                      f"rc={proc.returncode}\n{out}")
                return 1
            info = read_endpoint(data_dir)
            if info:
                break
            time.sleep(0.1)
        if not info:
            print("ОШИБКА: endpoint.json не появился за 30 с")
            return 1

        client = IpcClient(data_dir)
        try:
            negotiated = client.connect()          # core.hello
            health = client.call("core.health", timeout=10)
            state = client.call("state.get", timeout=10)
        finally:
            client.close()

        # Сверка: согласование, статус готовности, снимок профиля.
        if not negotiated.get("api_version"):
            print(f"ОШИБКА: hello без api_version: {negotiated}")
            return 1
        if health.get("status") not in ("ok", "degraded"):
            print(f"ОШИБКА: неожиданный статус health: {health}")
            return 1
        if "instance_id" not in state:
            print(f"ОШИБКА: state.get без instance_id: {state}")
            return 1

        # Аудит d5d0ed4, C07: в лог CI — только безопасные поля эндпоинта
        # (токен локального сеанса — контрольное значение, не печатаем).
        safe_info = {k: v for k, v in info.items() if k != "token"}
        print(f"endpoint: {safe_info}")
        print(f"hello: api_version={negotiated.get('api_version')}, "
              f"instance_id={negotiated.get('instance_id')}")
        print(f"health: status={health.get('status')}, "
              f"readiness={health.get('readiness')}")
        print(f"state: level={state.get('level')}, "
              f"config_rev={state.get('config_rev')}")
        print("OK: демон запущен из колеса, IPC работает (без simulate)")
        return 0
    finally:
        if proc.poll() is None:
            proc.terminate()                       # SIGTERM — штатная остановка
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()
        shutil.rmtree(data_dir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())

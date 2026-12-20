"""Адаптер-лаунчер tg-ws-proxy для ядра bypass-manager (P4).

Снимок upstream: Flowseal/tg-ws-proxy 22e3bb111c68856f873bd1514be59afadc07e605.

Отличия от upstream main() (proxy/tg_ws_proxy.py):
  * секрет читается из приватного канала stdin (ядро передаёт его через
    pipe; в argv/окружении/файлах/журнале значение не появляется);
  * чувствительный вывод подавляется у источника: записи журнала,
    содержащие секрет или ссылку tg://proxy, отбрасываются фильтром;
  * после успешной привязки пишется сигнал готовности (файл ready в
    рабочем каталоге) — локальная готовность экземпляра;
  * SIGTERM (Linux) переводит прокси в штатную остановку.

Независимые зависимости: только состав пакета (runtime + proxy/).
Системный Python, pip при старте, Docker, GUI, буфер обмена и updater
поставщика не требуются.
"""

from __future__ import annotations

import argparse
import asyncio
import logging
import os
import signal
import socket
import sys
import threading
import time

_repo_root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
if _repo_root not in sys.path:
    sys.path.insert(0, _repo_root)

from proxy.config import proxy_config, parse_dc_ip_list  # noqa: E402
from proxy.tg_ws_proxy import _run  # noqa: E402
from proxy.utils import DomainCensorFilter  # noqa: E402

log = logging.getLogger("tg-ws-proxy-adapter")

READY_TIMEOUT = 30.0
READY_POLL = 0.2


class SecretFilter(logging.Filter):
    """Подавление чувствительного вывода у источника: записи, содержащие
    секрет или ссылку подключения, не попадают в журнал."""

    def __init__(self, secret: str):
        super().__init__()
        self._secret = secret

    def filter(self, record: logging.LogRecord) -> bool:
        try:
            message = record.getMessage()
        except Exception:
            return True
        if self._secret in message or "tg://proxy" in message:
            return False
        return True


def read_secret() -> str:
    """Секрет из приватного канала stdin (один раз, до запуска сервиса)."""
    line = sys.stdin.readline()
    secret = line.strip()
    if len(secret) != 32 or any(c not in "0123456789abcdef" for c in secret):
        log.error("адаптер: некорректный секрет из приватного канала")
        sys.exit(1)
    return secret


def write_ready(host: str, port: int) -> None:
    """Сигнал готовности: локальная привязка подтверждена подключением."""
    deadline = time.monotonic() + READY_TIMEOUT
    while time.monotonic() < deadline:
        try:
            with socket.create_connection((host, port), timeout=1.0):
                with open(os.path.join(os.getcwd(), "ready"), "w", encoding="utf-8") as fh:
                    fh.write("ok\n")
                return
        except OSError:
            time.sleep(READY_POLL)
    log.error("адаптер: привязка не подтверждена за %.0f с", READY_TIMEOUT)
    sys.exit(1)


def main() -> None:
    ap = argparse.ArgumentParser(description="tg-ws-proxy headless adapter (bypass-manager)")
    ap.add_argument("--host", type=str, default="127.0.0.1",
                    help="Listen host (default 127.0.0.1; ядро передаёт только loopback)")
    ap.add_argument("--port", type=int, default=1443, help="Listen port (default 1443)")
    ap.add_argument("--buf-kb", type=int, default=256, help="Socket buffer size in KB")
    ap.add_argument("--pool-size", type=int, default=4, help="WS pool size per DC")
    ap.add_argument("--no-cfproxy", action="store_true", help="Disable Cloudflare proxy fallback")
    ap.add_argument("--no-h2", action="store_true", help="Disable HTTP/2 multiplexing")
    ap.add_argument("--fake-tls-domain", type=str, default="", help="Fake TLS masking domain")
    args = ap.parse_args()

    secret = read_secret()

    proxy_config.port = args.port
    proxy_config.host = args.host
    proxy_config.secret = secret
    proxy_config.dc_redirects = parse_dc_ip_list(["2:149.154.167.220", "4:149.154.167.220"])
    proxy_config.buffer_size = max(4, args.buf_kb) * 1024
    proxy_config.pool_size = max(0, args.pool_size)
    proxy_config.fallback_cfproxy = not args.no_cfproxy
    proxy_config.cfproxy_h2_media = not args.no_h2
    proxy_config.fake_tls_domain = args.fake_tls_domain.strip()

    root = logging.getLogger()
    root.setLevel(logging.INFO)
    console = logging.StreamHandler()
    console.setFormatter(logging.Formatter("%(asctime)s  %(levelname)-5s  %(message)s", datefmt="%H:%M:%S"))
    console.addFilter(DomainCensorFilter())
    console.addFilter(SecretFilter(secret))
    root.addHandler(console)
    logging.getLogger("asyncio").setLevel(logging.WARNING)
    logging.getLogger("httpx").setLevel(logging.WARNING)
    logging.getLogger("httpcore").setLevel(logging.WARNING)

    threading.Thread(target=write_ready, args=(args.host, args.port), daemon=True).start()
    log.info("адаптер: запуск на %s:%d (секрет передан приватным каналом)", args.host, args.port)
    try:
        asyncio.run(_amain())
    except KeyboardInterrupt:
        pass


async def _amain() -> None:
    """Штатная остановка по сигналу: asyncio.Event + обработчики цикла."""
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (getattr(signal, "SIGTERM", None), getattr(signal, "SIGINT", None)):
        if sig is None:
            continue
        try:
            loop.add_signal_handler(sig, stop.set)
        except (NotImplementedError, RuntimeError):
            pass  # Windows: демон завершает процесс заданием kill-on-close
    await _run(stop)


if __name__ == "__main__":
    main()
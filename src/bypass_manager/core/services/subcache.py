"""Кэш узлов подписки (фаза 5, подшаг 5D.4, tray ``vpn_subscription.py``).

Правило безопасности (докстринг tray дословно): в кэше только имя,
протокол, адрес и порт: ни ссылки, ни URL подписки. Ссылка содержит
персональный ключ, а URL — токен, поэтому в файл и снимок экрана они
не попадают. Запись best-effort: сбой кэша не должен ронять подключение
или обновление списка.

Источник — tray ``vpn_subscription.py`` (137 строк): достоверная копия со
швами: каталог/часы/запись — порты ``fs``/``clock``, разбор ссылок —
домен ``links.parsing.parse_link`` (3A; ссылки ядро не печатает и не
сохраняет), сбой записи — шов ``on_warn`` (tray ``activity.log``).
"""

from __future__ import annotations

import json
import re
from collections.abc import Callable, Iterable
from pathlib import Path
from typing import Any

from bypass_manager.core.domain.links.parsing import parse_link as _parse_link
from bypass_manager.core.services.ports import Clock, Fs

#: URL-подобная подстрока (схема+тело). В кэше не должно быть ни ссылки, ни
#: URL подписки с токеном — вырезаем их из имени узла и текста ошибки
#: (issue #3 ревью, S05). Шире, чем маскировка в ``secrets``: там схемы
#: привязаны к ключу/протоколу, а здесь любое ``схема://…``.
_URL_RE = re.compile(r"[a-z][a-z0-9+.-]*://[^\s\"'<>`,;]+", re.IGNORECASE)


def _redact_urls(text: str) -> str:
    return _URL_RE.sub("[url]", str(text or ""))


class SubscriptionCache:
    """Кэш узлов для экрана VPN: load/nodes/save_links/save_failed/summary/clear."""

    #: Имя файла в каталоге данных приложения (tray ``FILENAME``).
    FILENAME = "xray-subscription.json"
    #: Состояния, которые понимает экран VPN (tray ``STATES``).
    STATES = ("saved", "loading", "failed", "empty")

    def __init__(self, *, fs: Fs, data_dir: Path | str, clock: Clock,
                 parse_link: Callable[[str], dict] | None = None,
                 on_warn: Callable[[str], None] | None = None) -> None:
        self._fs = fs
        self._path = Path(data_dir) / self.FILENAME
        self._clock = clock
        self._parse_link = parse_link or _parse_link
        self._on_warn = on_warn

    def path(self) -> Path:
        """Путь кэша в каталоге данных (тесты подменяют каталог)."""
        return self._path

    # ------------------------------------------------------------- внутреннее

    def _now(self) -> float:
        return float(self._clock.now())

    @staticmethod
    def _entry(name: str, protocol: str, host: str, port: Any) -> dict:
        number = None
        if port is not None:
            try:
                num = int(port)
            except (TypeError, ValueError, OverflowError):
                num = None
            # Аудит c2dbaa8, I06: ``1e400`` декодируется в бесконечность,
            # ``int(inf)`` бросал OverflowError (старый обработчик ловил
            # только TypeError/ValueError) и ронял load/summary/save_failed.
            # Проверяем конечность и диапазон: порт вне 1..65535 — не порт.
            if num is not None and 1 <= num <= 65535:
                number = num
        # issue #3 ревью, S05: имя узла приходит из fragment ссылки и может
        # оказаться целым URL с токеном — вырезаем URL-подстроки.
        return {"name": _redact_urls(name), "protocol": protocol,
                "host": _redact_urls(host), "port": number}

    def _empty(self, state: str = "empty", at: float = 0.0, error: str = "",
               servers: list[dict] | None = None) -> dict:
        return {
            "state": state if state in self.STATES else "empty",
            "at": float(at or 0.0),
            "error": str(error or ""),
            "servers": list(servers or []),
        }

    def _warn(self, text: str) -> None:
        if self._on_warn is None:
            return
        try:
            self._on_warn(text)
        except Exception:  # noqa: BLE001 — баг приёмника не ломает кэш
            pass

    def _write(self, state: str, servers: list[dict], error: str = "",
               at: float | None = None) -> dict:
        # issue #3 ревью, S05: текст ошибки может нести URL подписки с
        # токеном — в файл пишем только безопасную подпись.
        data = self._empty(state, self._now() if at is None else at,
                           _redact_urls(error), servers)
        try:
            self._fs.write_text(
                self._path, json.dumps(data, ensure_ascii=False, indent=2))
        except Exception as exc:  # noqa: BLE001 — кэш не должен ломать VPN
            self._warn(f"кэш подписки не записан: {type(exc).__name__}")
        return data

    # ---------------------------------------------------------------- API

    def load(self) -> dict:
        """Прочитать кэш; битый или отсутствующий файл — пустое состояние."""
        try:
            raw = self._fs.read_text(self._path)
        except (OSError, ValueError):
            return self._empty()
        try:
            data = json.loads(raw)
        except ValueError:
            return self._empty()
        if not isinstance(data, dict):
            return self._empty()
        # issue #3 ревью, S06: «servers» обязан быть списком — для
        # {"servers": 42} прежнее `for item in data.get("servers") or []`
        # бросало TypeError и ломало load/summary/save_failed целиком.
        raw_servers = data.get("servers")
        servers: list[dict] = []
        if isinstance(raw_servers, list):
            for item in raw_servers:
                if not isinstance(item, dict):
                    continue
                servers.append(self._entry(
                    str(item.get("name") or ""),
                    str(item.get("protocol") or ""),
                    str(item.get("host") or ""),
                    item.get("port"),
                ))
        state = str(data.get("state") or "")
        if state not in self.STATES:
            state = "saved" if servers else "empty"
        try:
            at = float(data.get("at") or 0.0)
        except (TypeError, ValueError):
            at = 0.0
        # issue #3 ревью, S05: старый кэш мог записать ошибку с URL нето.
        return self._empty(state, at,
                           _redact_urls(str(data.get("error") or "")),
                           servers)

    def nodes(self) -> list[dict]:
        """Только узлы подписки — без состояния и служебных полей."""
        return self.load()["servers"]

    def save_links(self, links: Iterable[str] | None) -> dict:
        """Разобрать скачанные ссылки и сохранить кэш узлов.

        Ссылки разбираются доменным ``parse_link`` (3A); битые пропускаются.
        Если не разобрался ни один — состояние ``empty``, прежние узлы
        заменяются пустым списком: подписка действительно пуста, а не
        сломалась сеть (семантика tray). В кэш попадают ТОЛЬКО имя/
        протокол/адрес/порт — ни ссылки, ни URL (правило безопасности).
        """
        servers: list[dict] = []
        for link in links or []:
            try:
                parsed = self._parse_link(link)
            except (ValueError, KeyError, TypeError):
                continue
            servers.append(self._entry(
                str(parsed.get("name") or ""),
                str(link).split("://", 1)[0].strip().lower(),
                str(parsed.get("host") or ""),
                parsed.get("port"),
            ))
        return self._write("saved" if servers else "empty", servers)

    def save_failed(self, error: str) -> dict:
        """Отметить неудачную загрузку, сохранив прежние узлы как последние
        известные (семантика tray)."""
        previous = self.load()
        return self._write("failed", previous["servers"],
                           str(error or "ошибка загрузки"))

    def summary(self, loading: bool = False) -> dict:
        """Состояние для экрана: без узлов и без URL подписки."""
        data = self.load()
        state = "loading" if loading else data["state"]
        return {
            "state": state,
            "at": data["at"],
            "error": "" if loading else data["error"],
            "count": len(data["servers"]),
        }

    def clear(self) -> None:
        """Убрать кэш: после очистки старые узлы не должны показываться."""
        try:
            self._fs.remove(self._path, missing_ok=True)
        except OSError:
            pass

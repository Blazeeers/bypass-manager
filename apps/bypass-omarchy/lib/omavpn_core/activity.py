"""Журнал действий: «что виджет/агент сделал сам» (план 2.2, п.6).

Единая лента собирается из того, что уже пишется на диск:

* ``~/.local/state/omavpn-guard/guard.log`` — строки ``ГГГГ-ММ-ДД ЧЧ:ММ:СС текст``;
* кэш ``updates.json`` — когда и с каким итогом проверялись обновления;
* кэш ``route-audit.json`` — последний аудит маршрутов;
* ``state.json`` — лента прошлого запуска агента (чтобы пережить рестарт).

Записи нормализуются в ``{ts, kind, text}``, окно — 2 часа, не больше 60
штук, дубликаты схлопываются. Никаких действий модуль не выполняет: только
читает файлы.
"""

from __future__ import annotations

import json
import re
import time
from pathlib import Path
from typing import Any, Iterable

from . import paths, secrets

__all__ = [
    "WINDOW_SECONDS",
    "LIMIT",
    "HISTORY_LIMIT",
    "NO_ACTION_MARKERS",
    "HEAL_MARKERS",
    "normalize_entry",
    "merge_entries",
    "ActivityJournal",
]

#: Окно журнала — 2 часа.
WINDOW_SECONDS = 2 * 60 * 60
#: Сколько записей отдаём панели.
LIMIT = 60
#: Лимит для суточных сводок. guard держит в журнале до 800 строк (при
#: переполнении оставляет последние 400), а лимит панели в 60 записей обрезал
#: бы старые лечения; берём запас и на кэши обновлений/аудита.
HISTORY_LIMIT = 1000
#: Фразы, которыми guard сообщает, что не вмешивался. Такая строка — факт
#: наблюдения, а не лечение, даже если в ней есть слово «VPN».
NO_ACTION_MARKERS = (
    "не трогаю",
    "не вмешива",
    "без вмешательства",
    "заработали сами",
    "ничего не делаю",
    # `omavpn heal` может штатно ничего не делать: троттлинг, VPN выключен
    # пользователем, таймаут/дедлайн. Это наблюдения, а не восстановления.
    "на паузе",
    "иду дальше",
    "не запущен",
    "heal: ошибка",
    "heal: таймаут",
    "heal упёрся",
    "откладываю",
    "дедлайн прогона",
    # Соседние no-action строки guard, где «VPN» есть, а действия нет:
    # обход уже включён («остаётся VPN»), поднять туннель не удалось
    # («VPN не поднять», «VPN не поднимается»), шаги пропущены (нет
    # cap_net_admin), попытка не удалась («не ожил», «не помог»).
    "остаётся vpn",
    "vpn не поднять",
    "не поднимается",
    "шаги пропущены",
    "не ожил",
    "не помог",
    # Отказ поднять туннель по факту: «VPN не поднялся», «VPN-шаги запрещены
    # (нет cap_net_admin/sing-box) — поднять нечем», «…VPN-шаги пропускаю»,
    # «автозапуск: поднять VPN не удалось». Маркеры узкие: строка «помог
    # перебор стратегий» их не содержит и по-прежнему считается лечением.
    "vpn не поднялся",
    "шаги запрещены",
    "поднять нечем",
    "шаги пропускаю",
    "поднять vpn не удалось",
)
#: Фразы, которыми guard сообщает о состоявшемся восстановлении. Нужны, потому
#: что в них может не быть слова «VPN»: «помог перебор стратегий», «помогла
#: нода 3». Проверяются после :data:`NO_ACTION_MARKERS`, поэтому «не помог» и
#: «не помогло» остаются наблюдениями.
HEAL_MARKERS = ("помог",)

_MAX_TEXT = 300
_GUARD_LINE = re.compile(r"^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})\s+(.*\S)\s*$")


def _num(value: Any, default: float = 0.0) -> float:
    if isinstance(value, bool):
        return default
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def normalize_entry(entry: Any) -> dict | None:
    """Привести запись к ``{ts, kind, text}``; мусор — ``None``."""
    if not isinstance(entry, dict):
        return None
    ts = _num(entry.get("ts", entry.get("at", 0)), 0.0)
    text = str(entry.get("text", "") or "").strip()
    if ts <= 0 or not text:
        return None
    kind = str(entry.get("kind", "") or "guard").strip().lower() or "guard"
    # Журнал читает пользователь и может переслать его дальше: ссылки, UUID и
    # ключи REALITY маскируются прямо при нормализации.
    text = secrets.redact_text(" ".join(text.split()))[:_MAX_TEXT]
    return {"ts": int(ts), "kind": kind, "text": text}


def merge_entries(
    existing: Iterable[Any],
    incoming: Iterable[Any],
    *,
    now: float | None = None,
    window: float = WINDOW_SECONDS,
    limit: int = LIMIT,
) -> list[dict]:
    """Склеить старые и новые записи: окно, дедуп, лимит, новые сверху."""
    moment = time.time() if now is None else float(now)
    lowest = moment - max(1.0, float(window))
    merged: dict[tuple[int, str, str], dict] = {}
    for entry in list(existing or []) + list(incoming or []):
        row = normalize_entry(entry)
        if row is None:
            continue
        # Будущее дальше пары минут — это мусор из чужого часового пояса,
        # а не запись «через час».
        if row["ts"] < lowest or row["ts"] > moment + 120:
            continue
        merged[(row["ts"], row["kind"], row["text"])] = row
    rows = sorted(merged.values(), key=lambda item: (item["ts"], item["text"]), reverse=True)
    return rows[: max(1, int(limit))]


def _infer_kind(text: str) -> str:
    low = text.lower()
    if any(word in low for word in ("маршрут", "route", "аудит", "audit")):
        return "route"
    if any(word in low for word in ("обнов", "update", "версия", "release")):
        return "update"
    # Guard прямо пишет, что не вмешивался: «сервисы заработали сами — VPN не
    # трогаю». Слово «VPN» в такой строке не делает её лечением.
    if any(marker in low for marker in NO_ACTION_MARKERS):
        return "guard"
    # Успешное восстановление может не упоминать VPN: «помог перебор
    # стратегий», «помогла нода 3». Но «не помог» уже отсечён выше.
    if any(marker in low for marker in HEAL_MARKERS):
        return "heal"
    if any(
        word in low
        for word in ("поднял", "перезапуст", "restart", "heal", "леч", "туннел", "vpn")
    ):
        return "heal"
    return "guard"


def _guard_log_entries(path: Path) -> list[dict]:
    try:
        lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return []
    rows: list[dict] = []
    # Читаем все строки: guard сам держит журнал в пределах 800 строк (при
    # переполнении оставляет последние 400). Срез «последние 400» скрывал
    # восстановление, если после него появилось ровно 400 новых строк, —
    # а суточной сводке нужны все события за окно. Отбор по времени делает
    # merge_entries.
    for line in lines:
        match = _GUARD_LINE.match(line)
        if not match:
            continue
        try:
            ts = time.mktime(time.strptime(match.group(1), "%Y-%m-%d %H:%M:%S"))
        except (ValueError, OverflowError):
            continue
        text = match.group(2)
        rows.append({"ts": int(ts), "kind": _infer_kind(text), "text": text})
    return rows


def _json_entries(path: Path, kind: str, text_key: str = "text") -> list[dict]:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return []
    if not isinstance(data, dict):
        return []
    checked = _num(data.get("checked", 0), 0.0)
    if checked <= 0:
        return []
    verdict = str(data.get("verdict", "") or "").strip()
    text = str(data.get(text_key, "") or "").strip()
    if not text:
        text = {"update": "проверены обновления", "route": "аудит маршрутов"}.get(kind, kind)
    if verdict:
        text += f": {verdict}"
    return [{"ts": int(checked), "kind": kind, "text": text}]


class ActivityJournal:
    """Лента действий с чтением источников и накоплением в памяти."""

    def __init__(
        self,
        root: str | Any | None = None,
        *,
        window: float = WINDOW_SECONDS,
        limit: int = LIMIT,
        clock: Any = time.time,
    ) -> None:
        self.root = root
        self.window = float(window)
        self.limit = int(limit)
        self._clock = clock
        self.entries: list[dict] = []

    # --- источники --------------------------------------------------------
    def _guard_log_path(self) -> Path:
        # guard.log лежит не в state_dir/omavpn, а рядом: .../omavpn-guard/.
        return paths.state_dir(self.root).parent / "omavpn-guard" / "guard.log"

    def _cache_path(self, name: str) -> Path:
        return paths.cache_dir(self.root) / name

    def read_sources(self) -> list[dict]:
        """Прочитать все источники. Битый/отсутствующий файл — просто пусто."""
        rows: list[dict] = []
        rows.extend(_guard_log_entries(self._guard_log_path()))
        rows.extend(_json_entries(self._cache_path("updates.json"), "update"))
        rows.extend(_json_entries(self._cache_path("route-audit.json"), "route"))
        # Лента прошлого запуска агента: не теряем при рестарте.
        try:
            snapshot = json.loads(paths.state_path(self.root).read_text(encoding="utf-8"))
        except (OSError, ValueError):
            snapshot = None
        if isinstance(snapshot, dict):
            previous = snapshot.get("activity")
            if isinstance(previous, list):
                rows.extend(previous)
        return rows

    # --- накопление -------------------------------------------------------
    def collect(self) -> list[dict]:
        """Прочитать источники и вернуть обновлённую ленту."""
        return self.merge(self.read_sources())

    def merge(self, incoming: Iterable[Any]) -> list[dict]:
        self.entries = merge_entries(
            self.entries,
            incoming,
            now=self._clock(),
            window=self.window,
            limit=self.limit,
        )
        return self.entries

    def snapshot(self) -> list[dict]:
        return [dict(item) for item in self.entries]

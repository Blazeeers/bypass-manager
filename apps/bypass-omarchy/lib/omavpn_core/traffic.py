"""Сэмплер трафика: счётчики интерфейса, EWMA и ring buffer на 120 точек.

Данные для графа (план 2.2, п.10): ``state.traffic`` и событие ``traffic``
раз в секунду. Источник — счётчики интерфейса TUN:

* ``/proc/net/dev`` (по умолчанию, без внешних процессов);
* либо готовые ``(rx, tx)`` из ``omavpn status --json`` (``iface_stats``),
  если вызывающий уже их прочитал.

Счётчики монотонны, поэтому скорость = прирост / прошедшее время. Резкое
уменьшение счётчика (интерфейс пересоздали) не даёт отрицательной скорости:
база сбрасывается, точка остаётся нулевой.

Кроме скорости сэмплер считает расход:

* ``day_rx``/``day_tx`` — с начала календарных суток. Сумма и последние
  счётчики хранятся в ``<state>/traffic_day.json``: новый TUN продолжает
  сумму дня с новой базы, при смене даты сумма обнуляется;
* ``session_rx``/``session_tx`` — только в памяти, с момента создания сэмплера.
"""

from __future__ import annotations

import json
import os
import threading
import time
from pathlib import Path
from typing import Any, Callable

__all__ = [
    "CAPACITY",
    "ALPHA",
    "read_netdev_counters",
    "TrafficSampler",
]

#: Сколько точек хранит ring buffer (2 минуты при 1 Гц).
CAPACITY = 120
#: Коэффициент EWMA: 0.4 сглаживает одноминутные всплески, но реагирует быстро.
ALPHA = 0.4


def read_netdev_counters(
    iface: str,
    proc_path: str = "/proc/net/dev",
) -> tuple[int, int] | None:
    """Суммарные rx/tx байты интерфейса из ``/proc/net/dev``.

    ``None`` — файла нет или интерфейса в нём нет (TUN выключен). Это не
    ошибка: сэмплер честно запишет нулевую скорость.
    """
    try:
        with open(proc_path, "r", encoding="utf-8") as handle:
            lines = handle.readlines()
    except OSError:
        return None
    for line in lines:
        name, sep, rest = line.partition(":")
        if not sep or name.strip() != iface:
            continue
        fields = rest.split()
        if len(fields) < 9:
            return None
        try:
            return int(fields[0]), int(fields[8])
        except ValueError:
            return None
    return None


def _local_day(moment: float) -> str:
    """Календарная дата момента в локальной зоне: ``YYYY-MM-DD``."""
    return time.strftime("%Y-%m-%d", time.localtime(moment))


def _is_count(value: Any) -> bool:
    """Неотрицательное целое без ``bool`` (в JSON ``true`` тоже ``int``)."""
    return isinstance(value, int) and not isinstance(value, bool) and value >= 0


class TrafficSampler:
    """Потокобезопасный сэмплер. Один экземпляр на агент."""

    def __init__(
        self,
        iface: str = "omavpn0",
        *,
        capacity: int = CAPACITY,
        alpha: float = ALPHA,
        clock: Callable[[], float] = time.time,
        reader: Callable[[str], tuple[int, int] | None] | None = None,
        day_file: str | os.PathLike[str] | None = None,
        day_of: Callable[[float], str] | None = None,
    ) -> None:
        self.iface = iface or "omavpn0"
        self.capacity = max(2, int(capacity))
        self.alpha = min(1.0, max(0.0, float(alpha)))
        self._clock = clock
        self._reader = reader or read_netdev_counters
        self._day_file = Path(day_file) if day_file is not None else None
        self._day_of = day_of or _local_day
        self._lock = threading.Lock()
        self._last_at: float | None = None
        self._last_rx = 0
        self._last_tx = 0
        self._ewma_rx = 0.0
        self._ewma_tx = 0.0
        self._series: list[list[int]] = []
        # --- расход за сутки и за сеанс -----------------------------------
        self._day_date: str | None = None
        self._day_base_rx: int | None = None
        self._day_base_tx: int | None = None
        self._day_rx = 0
        self._day_tx = 0
        self._session_rx = 0
        self._session_tx = 0
        self._sess_base_rx: int | None = None
        self._sess_base_tx: int | None = None
        #: Интерфейс пропадал: первый замер после возврата — новая база, не трафик.
        self._resync = False
        self._load_day()

    # --- публичный API ----------------------------------------------------
    def sample(
        self,
        counters: tuple[int, int] | None = None,
        now: float | None = None,
    ) -> dict[str, Any]:
        """Одна точка: ``{rx, tx, rx_total, tx_total, series, iface, updated}``.

        Плюс расход: ``day_rx, day_tx, session_rx, session_tx, day_date``
        (байты, не скорость). ``day_date`` — дата, к которой относится база.

        ``counters`` — готовые ``(rx, tx)``; без них читается ``/proc/net/dev``.
        ``now`` подменяется в тестах, чтобы не зависеть от реального времени.
        """
        moment = self._clock() if now is None else float(now)
        present = counters is not None
        if not present:
            counters = self._reader(self.iface)
            present = counters is not None
        if not present:
            counters = (0, 0)
        rx_total = max(0, int(counters[0]))
        tx_total = max(0, int(counters[1]))

        with self._lock:
            if present:
                if self._resync:
                    # Счётчики вернулись после пропажи интерфейса: принимаем их
                    # за новую базу, чтобы простой не превратился в «трафик».
                    rx_rate = tx_rate = 0.0
                    self._last_rx = rx_total
                    self._last_tx = tx_total
                    self._sess_base_rx = rx_total
                    self._sess_base_tx = tx_total
                    self._resync = False
                else:
                    rx_rate, tx_rate = self._rates(rx_total, tx_total, moment)
                self._last_at = moment
                self._last_rx = rx_total
                self._last_tx = tx_total
                self._update_totals(rx_total, tx_total, moment)
            else:
                # Интерфейса нет: сохраняем расход, но следующий замер — новая база.
                rx_rate = tx_rate = 0.0
                self._last_rx = self._last_tx = 0
                self._last_at = moment
                self._resync = True
                self._update_day(None, None, moment)
            self._ewma_rx = self._ewma(self._ewma_rx, rx_rate)
            self._ewma_tx = self._ewma(self._ewma_tx, tx_rate)
            point = [int(moment), int(round(self._ewma_rx)), int(round(self._ewma_tx))]
            self._series.append(point)
            if len(self._series) > self.capacity:
                del self._series[: len(self._series) - self.capacity]
            return {
                "rx": point[1],
                "tx": point[2],
                "rx_total": rx_total,
                "tx_total": tx_total,
                "day_rx": self._day_rx,
                "day_tx": self._day_tx,
                "session_rx": self._session_rx,
                "session_tx": self._session_tx,
                "day_date": self._day_date,
                # Копия: вызывающий не должен менять внутренний буфер.
                "series": [list(item) for item in self._series],
                "iface": self.iface,
                "updated": int(moment),
            }

    def snapshot(self) -> dict[str, Any]:
        """Последнее состояние без нового замера (для записи state)."""
        with self._lock:
            return {
                "rx": int(round(self._ewma_rx)),
                "tx": int(round(self._ewma_tx)),
                "rx_total": self._last_rx,
                "tx_total": self._last_tx,
                "day_rx": self._day_rx,
                "day_tx": self._day_tx,
                "session_rx": self._session_rx,
                "session_tx": self._session_tx,
                "day_date": self._day_date,
                "series": [list(item) for item in self._series],
                "iface": self.iface,
                "updated": int(self._last_at or 0),
            }

    def reset(self) -> None:
        """Сбросить базу скорости (смена интерфейса/сети). История сохраняется.

        Расход за сутки и за сеанс не сбрасывается: это накопление, а не
        мгновенная скорость.
        """
        with self._lock:
            self._last_at = None
            self._last_rx = 0
            self._last_tx = 0
            self._ewma_rx = 0.0
            self._ewma_tx = 0.0

    # --- расход за сутки и за сеанс ---------------------------------------
    def _update_totals(self, rx_total: int, tx_total: int, moment: float) -> None:
        # Сеанс: прирост считается по сегментам между замерами. Уменьшение
        # счётчика (TUN пересоздали) не даёт минуса — сегмент начинается заново,
        # накопленное остаётся.
        if self._sess_base_rx is None or self._sess_base_tx is None:
            self._sess_base_rx = rx_total
            self._sess_base_tx = tx_total
        else:
            if rx_total >= self._sess_base_rx:
                self._session_rx += rx_total - self._sess_base_rx
            if tx_total >= self._sess_base_tx:
                self._session_tx += tx_total - self._sess_base_tx
            self._sess_base_rx = rx_total
            self._sess_base_tx = tx_total

        self._update_day(rx_total, tx_total, moment)

    def _update_day(self, rx: int | None, tx: int | None, moment: float) -> None:
        day = self._day_of(moment)
        dirty = (day, rx, tx) != (self._day_date, self._day_base_rx, self._day_base_tx)
        if day != self._day_date:
            self._day_rx = self._day_tx = 0
        else:
            if rx is not None and self._day_base_rx is not None:
                self._day_rx += max(0, rx - self._day_base_rx)
            if tx is not None and self._day_base_tx is not None:
                self._day_tx += max(0, tx - self._day_base_tx)
        self._day_date = day
        self._day_base_rx, self._day_base_tx = rx, tx
        if dirty:
            self._save_day()

    def _load_day(self) -> None:
        """Прочитать базу дня. Битого/чужого файла достаточно, чтобы начать заново."""
        if self._day_file is None:
            return
        try:
            raw = json.loads(self._day_file.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return
        if not isinstance(raw, dict):
            return
        date = raw.get("date")
        base_rx = raw.get("base_rx")
        base_tx = raw.get("base_tx")
        if not isinstance(date, str) or not date:
            return
        day_rx = raw.get("day_rx", 0)
        day_tx = raw.get("day_tx", 0)
        if not _is_count(day_rx) or not _is_count(day_tx):
            return
        # Старый файл: сумма не записывалась, первый замер добавит прирост
        # от начала дня. Новая пара null означает наблюдавшееся отсутствие TUN.
        has_base = _is_count(base_rx) and _is_count(base_tx)
        no_base = (
            "day_rx" in raw and "day_tx" in raw
            and "base_rx" in raw and "base_tx" in raw
            and base_rx is None and base_tx is None
        )
        if not (has_base or no_base):
            return
        self._day_date = date
        self._day_base_rx = base_rx
        self._day_base_tx = base_tx
        self._day_rx = day_rx
        self._day_tx = day_tx

    def _save_day(self) -> None:
        """Атомарно записать базу дня; ошибка записи не роняет сэмплер."""
        if self._day_file is None:
            return
        payload = {
            "date": self._day_date,
            "base_rx": self._day_base_rx,
            "base_tx": self._day_base_tx,
            "day_rx": self._day_rx,
            "day_tx": self._day_tx,
        }
        tmp = self._day_file.with_name(self._day_file.name + ".tmp")
        try:
            self._day_file.parent.mkdir(parents=True, exist_ok=True)
            tmp.write_text(json.dumps(payload), encoding="utf-8")
            os.replace(tmp, self._day_file)
        except OSError:
            # Статистика дня — украшение, а не работа VPN: молча живём дальше.
            try:
                tmp.unlink()
            except OSError:
                pass

    # --- внутреннее -------------------------------------------------------
    def _rates(self, rx_total: int, tx_total: int, moment: float) -> tuple[float, float]:
        if self._last_at is None:
            return 0.0, 0.0
        dt = moment - self._last_at
        if dt <= 0:
            return 0.0, 0.0
        delta_rx = rx_total - self._last_rx
        delta_tx = tx_total - self._last_tx
        # Счётчик уменьшился: интерфейс пересоздали. Не показываем «минус
        # гигабайт в секунду» — просто новая база с этого момента.
        if delta_rx < 0:
            delta_rx = 0
        if delta_tx < 0:
            delta_tx = 0
        return delta_rx / dt, delta_tx / dt

    def _ewma(self, previous: float, instant: float) -> float:
        return self.alpha * instant + (1.0 - self.alpha) * previous

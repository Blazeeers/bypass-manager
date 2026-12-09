"""Валидация geosite-списков Re:filter (фаза 2, листовой модуль).

Чистый protobuf-разбор формата GeoSiteList: категория и число доменов из
байтов — без файлов, сети и кэшей. Чтение файла, stat-кэш и проверка
``xray -test`` остаются в приложении.

Происхождение (PLAN.md §4, D-021): алгоритм — bypass-tray ``blocked.py``
(``_read_varint``/``_take``/``_skip_field``/``_parse_site``/``_parse``),
копирование без переписывания; пути/состояние/кэш не портились (прикладские).
"""

from __future__ import annotations

#: Категория списка в GeoSite (поле 1 записи «country» у записей REFILTER).
CATEGORY = "REFILTER"


def read_varint(data: bytes, pos: int) -> tuple[int, int]:
    """Varint protobuf: значение и новая позиция."""
    value = 0
    shift = 0
    while True:
        if pos >= len(data):
            raise ValueError("varint за пределами файла")
        byte = data[pos]
        pos += 1
        value |= (byte & 0x7F) << shift
        if not byte & 0x80:
            return value, pos
        shift += 7
        if shift > 63:
            raise ValueError("слишком длинный varint")


def take(data: bytes, pos: int) -> tuple[bytes, int]:
    """Length-delimited поле: возвращает содержимое и новую позицию."""
    length, pos = read_varint(data, pos)
    end = pos + length
    if end > len(data):
        raise ValueError("длина поля выходит за файл")
    return data[pos:end], end


def skip_field(data: bytes, pos: int, wire: int) -> int:
    """Пропуск поля по wire-типу; неизвестный тип — ошибка разбора."""
    if wire == 0:
        _value, pos = read_varint(data, pos)
        return pos
    if wire == 1:
        return pos + 8
    if wire == 2:
        _blob, pos = take(data, pos)
        return pos
    if wire == 5:
        return pos + 4
    raise ValueError(f"неизвестный wire-тип {wire}")


def parse_site(blob: bytes) -> tuple[str, int]:
    """Одна запись GeoSite: код категории и число доменов."""
    pos = 0
    country = ""
    domains = 0
    size = len(blob)
    while pos < size:
        key, pos = read_varint(blob, pos)
        field, wire = key >> 3, key & 7
        if field == 0:
            raise ValueError("нулевое поле")
        if field == 1 and wire == 2:
            raw, pos = take(blob, pos)
            country = raw.decode("utf-8", "replace")
        elif field == 2 and wire == 2:
            _raw, pos = take(blob, pos)
            domains += 1
        else:
            pos = skip_field(blob, pos, wire)
            if pos > size:
                raise ValueError("поле выходит за запись")
    return country, domains


def parse_bytes(data: bytes) -> dict:
    """Минимальный разбор GeoSiteList: категория и число доменов.

    Никогда не бросает наружу: при любой ошибке возвращает ``ok=False``.
    """
    try:
        pos = 0
        total = 0
        category = ""
        size = len(data)
        while pos < size:
            key, pos = read_varint(data, pos)
            field, wire = key >> 3, key & 7
            if field == 0:
                raise ValueError("нулевое поле")
            if field == 1 and wire == 2:
                blob, pos = take(data, pos)
                country, domains = parse_site(blob)
                if country == CATEGORY:
                    category = country
                    total += domains
            else:
                pos = skip_field(data, pos, wire)
                if pos > size:
                    raise ValueError("поле выходит за файл")
        return {"ok": True, "count": total, "category": category}
    except Exception:  # noqa: BLE001
        return {"ok": False, "count": 0, "category": ""}


def is_valid(data: bytes, *, min_size: int, min_count: int) -> bool:
    """Байты — целый список с категорией REFILTER и достаточным числом.

    Пороги ``min_size``/``min_count`` явные: это прикладные требования
    (в bypass-tray — ``MIN_SIZE``/``MIN_COUNT``), ядро их не навязывает.
    """
    if len(data) <= min_size:
        return False
    parsed = parse_bytes(data)
    return bool(parsed["ok"] and parsed["category"] == CATEGORY
                and parsed["count"] > min_count)

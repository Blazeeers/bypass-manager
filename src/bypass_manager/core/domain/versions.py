"""Сравнение версий (фаза 2, листовой модуль).

Числовая версия — кортеж int'ов: «0.6.9» < «0.6.10» строками проверить
нельзя (как тексты они дают обратный порядок). Хвостовые нули отбрасываются:
версия из ресурсов exe — «1.11.2.0», тег релиза — «v1.11.2».

Происхождение (PLAN.md §4, D-020): алгоритм — bypass-omarchy 4.1.2
(``updater._version_key``, суперсет tray: ядра печатают версию не с начала
строки — «Xray 26.3.27 (…», «sing-box version 1.14.1»); юнион-тесты с
bypass-tray — в ``tests/test_versions.py`` ядра.

Модуль чистый: только stdlib ``re``, без I/O и глобального состояния.
"""

from __future__ import annotations

import re

#: Первая «похожая на версию» подстрока — запасной разбор, если строка
#: начинается не с числа («Xray 26.3.27 (test)»). Минимум одна точка,
#: чтобы не принять за версию «64» или «v2». ``[0-9]`` вместо ``\d``:
#: юникод-цифры (``²``) — не цифры версии, ``int`` их не берёт
#: (issue #3 ревью, H07).
_ANYWHERE_RE = re.compile(r"[0-9]+(?:\.[0-9]+)+")


def version_key(text: str) -> tuple[int, ...] | None:
    """Числовая версия строкой-кортежем; ``None`` — если это не версия.

    ``v``, регистр и хвостовые нули не важны. При неудаче разбора с начала
    ищем первое похожее на версию число в любом месте строки.
    """
    value = str(text or "").strip()
    if value[:1] in ("v", "V"):
        value = value[1:]
    parts: list[int] = []
    for chunk in value.split("."):
        digits = ""
        for char in chunk:
            # issue #3 ревью, H07: ``char.isdigit`` принимает юникод-цифры
            # (``²``), которые ``int`` не берёт — Value вместо разбора.
            # Формат версии — только ASCII-цифры.
            if not char.isascii() or not char.isdigit():
                break
            digits += char
        if not digits:
            break
        parts.append(int(digits))
    if not parts:
        match = _ANYWHERE_RE.search(value)
        if match is None:
            return None
        parts = [int(piece) for piece in match.group(0).split(".")]
    while len(parts) > 1 and parts[-1] == 0:
        parts.pop()
    return tuple(parts)


def version_gt(left: str, right: str) -> bool:
    """``left`` строго новее ``right``; нераспознанная версия — False.

    Вызывающий код получился бы из сравнения кортежей в обоих приложениях;
    здесь это один публичный шов вместо дублирования.
    """
    left_key = version_key(left)
    right_key = version_key(right)
    if left_key is None or right_key is None:
        return False
    return left_key > right_key

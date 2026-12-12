"""Безопасный вывод CLI: непредставимые символы не роняют процесс.

Зачем (issue #3, пункт 1): консоль/пайп Windows может иметь кодировку без
кириллицы — раннер CI windows-latest (локаль en-US) даёт stdout в CP1252,
где «ё» (U+0451) и прочие кириллические символы непредставимы. Сырой
``print("Перебор уже идёт")`` там бросает UnicodeEncodeError раньше штатного
возврата кода 0 — второй запуск перебора выглядит как авария.

:func:`safe_print` печатает строку, заменяя непредставимые символы текущей
кодировки потока на ``?`` (``errors="replace"``): сообщение доходит до
stdout (на консоль с кириллицей — целиком), процесс не падает. Переключение
CI на UTF-8 проблему не решает: она у пользователей с CP1252-консолью.

Помощник намеренно простой и без зависимостей: его достаточно в служебных
CLI-ветках (``--sweep-strategies`` и точка входа UAC ``run_sweep``), где
печать не должна ронять процесс ни при какой кодировке.
"""

from __future__ import annotations

import sys


def safe_print(text: str, *, stream=None) -> None:
    """Напечатать ``text`` с переводом строки, устойчиво к кодировке потока.

    Непредставимые в кодировке ``stream`` символы заменяются на ``?``;
    ошибка самой печати не пробрасывается (печать не роняет процесс).
    ``stream`` по умолчанию — ``sys.stdout``; если он ``None`` (собранное
    приложение без консоли), вывод молча пропускается.
    """
    target = stream if stream is not None else sys.stdout
    if target is None:
        return
    encoding = getattr(target, "encoding", None) or "utf-8"
    try:
        # Кодируем и декодируем той же кодировкой с replace: в результате
        # остаются только символы, которые поток точно представит.
        safe = text.encode(encoding, errors="replace").decode(
            encoding, errors="replace")
    except (LookupError, UnicodeError, ValueError):
        safe = text
    try:
        target.write(safe)
        target.write("\n")
        target.flush()
    except Exception:  # noqa: BLE001 — печать не должна валить процесс
        pass
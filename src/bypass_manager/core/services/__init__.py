"""Сервисы ядра: I/O только через порты (``ports.py``).

Прямые импорты ``subprocess``/``socket``/``urllib``/``winreg``/``ctypes``
запрещены (проверяет tests/test_import_rules.py); исключение — psutil в
``traffic`` (PLAN.md §1). Services не импортирует ``platforms``.
"""

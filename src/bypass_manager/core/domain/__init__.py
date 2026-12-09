"""Чистая доменная логика: ноль I/O, ноль системных вызовов.

Запрещённые импорты (проверяет tests/test_import_rules.py): subprocess,
socket, os, psutil, platform, winreg, ctypes, threading, urllib, http;
импорты ``core.services`` и ``platforms``. pathlib — только по явно
переданным путям.
"""

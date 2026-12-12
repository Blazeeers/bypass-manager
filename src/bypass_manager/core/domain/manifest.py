"""Схема манифеста и чистая логика загрузчика (PLAN.md §5).

Чистые функции без I/O: валидация схемы манифеста, определение платформы
по явным аргументам, сборка URL загрузки, сверка sha256. Чтение файла —
через порт ``Fs`` (core/services/manifest/loader.py), загрузка — через
порт ``Http`` (installer.py).

Правила схемы (§5):
- структура: schema_version, components — непустой словарь;
- форма компонента: ``assets`` (os/arch → файл+хеш), платформенная
  (``windows``/``linux``) или одиночный файл (``file``);
- ``pinned`` — непустая строка, но не ``latest``/``latest-checked`` (§5.2.2);
- ``sha256`` — 64 строчных hex-символа или literal ``TODO``;
- ``TODO`` — не ошибка структуры, а строка чек-листа §5.2.1: до включения
  отказа установщиков все TODO должны стать реальными хешами.
"""

from __future__ import annotations

import hashlib
import re

_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_PLATFORM_ASSET_RE = re.compile(r"^[a-z0-9]+/[a-z0-9-]+$")
#: Значения pinned, которые запрещены правилом «только закреплённый тег».
_FORBIDDEN_PINNED = {"latest", "latest-checked", ""}


def is_safe_file_name(name: str) -> bool:
    """Простое имя файла: без пути и без точки в начале.

    Защита от подменённого манифеста: ``file`` не должен уводить запись за
    пределы целевого каталога («../evil», «C:\\…», скрытые «.part»-имена).
    """
    return bool(name) and "/" not in name and "\\" not in name \
        and not name.startswith(".")


def _validate_asset(where: str, asset, errors: list[str],
                    todos: list[str]) -> None:
    if not isinstance(asset, dict):
        errors.append(f"{where}: ассет должен быть объектом")
        return
    name = str(asset.get("file") or "").strip()
    if not name:
        errors.append(f"{where}: нет поля file")
    elif not is_safe_file_name(name):
        errors.append(f"{where}: небезопасное имя файла «{name}» — "
                      f"нужно простое имя без пути")
    sha = asset.get("sha256")
    if not isinstance(sha, str) or not sha.strip():
        errors.append(f"{where}: нет sha256")
    elif sha == "TODO":
        todos.append(f"{where}: sha256 TODO")
    elif not _SHA256_RE.fullmatch(sha):
        errors.append(f"{where}: sha256 не формат sha256 "
                      f"(64 строчных hex): {sha!r}")


def _validate_assets_component(name: str, component: dict,
                               errors: list[str], todos: list[str]) -> None:
    where = f"components.{name}"
    if not component.get("repo") and not component.get("url_base"):
        errors.append(f"{where}: нет repo и url_base")
    assets = component.get("assets")
    if not isinstance(assets, dict) or not assets:
        errors.append(f"{where}: assets должен быть непустым объектом")
        return
    for platform_arch, asset in assets.items():
        if not isinstance(platform_arch, str) or \
                not _PLATFORM_ASSET_RE.fullmatch(platform_arch):
            errors.append(f"{where}.assets: ключ «{platform_arch}» — "
                          f"ожидался вид os/arch (например linux/amd64)")
            continue
        _validate_asset(f"{where}.assets.{platform_arch}", asset,
                        errors, todos)


def _validate_platform_component(name: str, component: dict,
                                 errors: list[str],
                                 todos: list[str]) -> None:
    where = f"components.{name}"
    for platform in ("windows", "linux"):
        if platform not in component:
            continue
        sub = component[platform]
        if not isinstance(sub, dict):
            errors.append(f"{where}.{platform}: должен быть объектом")
            continue
        if not str(sub.get("repo") or "").strip():
            errors.append(f"{where}.{platform}: нет repo")
        fname = str(sub.get("file") or "").strip()
        if fname and not is_safe_file_name(fname):
            errors.append(f"{where}.{platform}: небезопасное имя файла "
                          f"«{fname}» — нужно простое имя без пути")
        # issue #3 ревью, M02: нормализация перед сверкой (пробелы вокруг
        # «latest» не должны обманывать проверку).
        pinned = str(sub.get("pinned") or "").strip()
        if pinned in _FORBIDDEN_PINNED:
            if pinned == "":
                errors.append(f"{where}.{platform}: нет pinned")
            else:
                errors.append(f"{where}.{platform}: pinned «{pinned}» "
                              f"запрещён (§5.2.2)")
        elif pinned == "TODO":
            todos.append(f"{where}.{platform}: pinned TODO")


def _validate_file_component(name: str, component: dict,
                             errors: list[str], todos: list[str]) -> None:
    where = f"components.{name}"
    if not str(component.get("repo") or "").strip():
        errors.append(f"{where}: нет repo")
    fname = str(component.get("file") or "").strip()
    if not fname:
        errors.append(f"{where}: нет file")
    elif not is_safe_file_name(fname):
        errors.append(f"{where}: небезопасное имя файла «{fname}» — "
                      f"нужно простое имя без пути")
    # issue #3 ревью, M02: sha256 для формы file обязателен — установщик
    # его требует (иначе компонент недоступен), а валидатор молча выпускал
    # запись без хеша. Формат проверки — как у assets: нет/пусто — ошибка,
    # TODO — строка чек-листа §5.2.1.
    sha = component.get("sha256")
    if not isinstance(sha, str) or not sha.strip():
        errors.append(f"{where}: нет sha256")
    elif sha == "TODO":
        todos.append(f"{where}: sha256 TODO")
    elif not _SHA256_RE.fullmatch(sha):
        errors.append(f"{where}: sha256 не формат sha256 "
                      f"(64 строчных hex): {sha!r}")


def validate(manifest: dict) -> tuple[list[str], list[str]]:
    """Проверить манифест: (ошибки, строки чек-листа TODO)."""
    errors: list[str] = []
    todos: list[str] = []

    version = manifest.get("schema_version")
    if not isinstance(version, int) or version < 1:
        errors.append("schema_version: ожидается целое ≥ 1")

    components = manifest.get("components")
    if not isinstance(components, dict) or not components:
        errors.append("components: ожидается непустой объект")
        return errors, todos

    for name, component in components.items():
        if not isinstance(component, dict):
            errors.append(f"components.{name}: должен быть объектом")
            continue
        if "assets" in component:
            _validate_assets_component(name, component, errors, todos)
        elif "windows" in component or "linux" in component:
            _validate_platform_component(name, component, errors, todos)
        elif "file" in component:
            _validate_file_component(name, component, errors, todos)
        else:
            errors.append(f"components.{name}: неизвестная форма — нужна "
                          f"assets, windows/linux или file")
            continue
        # Для форм assets/file pinned обязателен (у платформенной формы он
        # внутри windows/linux); отсутствие ключа — ошибка, а не молчаливый
        # пропуск (нашёл аудит 09.12.2026).
        if ("assets" in component or "file" in component) \
                and "pinned" not in component:
            errors.append(f"components.{name}: нет pinned")
        # issue #3 ревью, M02: нормализуем значение ПЕРЕД сверкой —
        # пробелы вокруг «latest» обманывали проверку _FORBIDDEN_PINNED,
        # а asset_url уже приводит тег к нормализованному виду.
        pinned = str(component.get("pinned") or "").strip()
        if "pinned" in component:
            if pinned in _FORBIDDEN_PINNED:
                if pinned == "":
                    errors.append(f"components.{name}: нет pinned")
                else:
                    errors.append(f"components.{name}: pinned «{pinned}» "
                                  f"запрещён (§5.2.2)")
            elif pinned == "TODO":
                todos.append(f"components.{name}: pinned TODO")
        # issue #3 ревью, M02: release_tag — фактический тег загрузки;
        # «latest» там так же недопустим (иначе URL уходит на …/latest/).
        release_tag = str(component.get("release_tag") or "").strip()
        if release_tag and release_tag in _FORBIDDEN_PINNED:
            errors.append(f"components.{name}: release_tag «{release_tag}» "
                          f"запрещён (§5.2.2)")
    return errors, todos


#: Архитектуры Linux → ключ манифеста. Прочее — честный отказ (§5.5.1).
_LINUX_ARCH = {
    "x86_64": "amd64",
    "aarch64": "arm64",
    "arm64": "arm64",
    "armv7l": "armv7",
    "armv6l": "armv6",
}
#: Windows: в манифесте закреплён только 64-битный amd64 (§5.5.1 —
#: 32-битная exe и windows/arm64 честно отклоняются, а не ставятся «на авось»).
_WINDOWS_ARCH_64 = {"amd64", "x86_64"}


def detect_platform(sys_platform: str, machine: str, *,
                    exe64: bool = True) -> str | None:
    """Ключ платформы «os/arch» для манифеста или None — честный отказ.

    Аргументы явные (вызывающий передаёт ``sys.platform``,
    ``platform.machine``, разрядность exe) — функция чистая и тестируемая;
    сам ``sys``/``platform`` трогает только вызывающая сторона.
    """
    arch = (machine or "").strip().lower()
    system = (sys_platform or "").strip().lower()
    if system.startswith("linux"):
        mapped = _LINUX_ARCH.get(arch)
        return f"linux/{mapped}" if mapped else None
    if system == "win32":
        if exe64 and arch in _WINDOWS_ARCH_64:
            return "windows/amd64"
        return None
    return None


def asset_url(component: dict, asset: dict) -> str:
    """URL загрузки: GitHub-релиз по закреплённому тегу или url_base (§5.5.2).

    «latest» источником никогда не бывает. Тег: явный ``release_tag`` из
    манифеста (zapret-discord-youtube — числовой ``2.0.0``, Re-filter —
    ``25112026``), иначе ``pinned`` с нормализацией префикса ``v`` (XTLS и
    SagerNet публикуют ``v<версия>``, tun2socks закреплён как ``v2.7.0`` —
    двойного ``vv`` не будет).
    """
    file_name = str(asset.get("file") or "").strip()
    if not file_name:
        raise ValueError("у ассета нет файла — загрузка невозможна")
    url_base = str(component.get("url_base") or "").strip()
    if url_base:
        return url_base.rstrip("/") + "/" + file_name
    repo = str(component.get("repo") or "").strip()
    if not repo:
        raise ValueError("у компонента нет repo и url_base — загрузка "
                         "невозможна")
    tag = str(component.get("release_tag") or "").strip()
    if not tag:
        tag = str(component.get("pinned") or "").strip()
        if tag and not tag.lower().startswith("v"):
            tag = "v" + tag
    if not tag:
        raise ValueError("у компонента нет pinned — загрузка невозможна "
                         "(§5.2)")
    return f"https://github.com/{repo}/releases/download/{tag}/{file_name}"


def verify_sha256(data: bytes, expected: str) -> bool:
    """Сверка sha256 ДО распаковки/публикации (§5.5.3)."""
    return hashlib.sha256(data).hexdigest() == \
        str(expected or "").strip().lower()

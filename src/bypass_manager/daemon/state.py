"""Состояние демона: конфиг, каталог узлов, ревизии и намерение (§3.3).

Ревизии разделены (план §3.3), иначе трафик или фоновое событие мешали бы
сохранению настроек:
- ``config_rev`` — хранится на диске вместе с конфигурацией; защита от
  перезаписи чужой правки, не зависит от обновлений графика трафика;
- ``catalog_rev`` — одна версия списка узлов; обнаруживает изменение
  подписки между показом списка и выбором сервера.

Счётчик ``seq`` принадлежит шине событий (``events.EventBus``): снимок
содержит номер последнего учтённого события. Состояние не имеет права
запускать лечение или трогать системные ресурсы — это задачи бэкенда.
"""

from __future__ import annotations

import copy
import json
import threading
from pathlib import Path
from typing import Any

from .errors import IpcError

#: Имена файлов состояния в каталоге данных профиля.
CONFIG_FILENAME = "config.json"
CATALOG_FILENAME = "catalog.json"

#: Намерение соединения: выключено/включено (план §6.3 Omarchy).
DESIRED_OFF = "off"
DESIRED_ON = "on"

#: Sentinel отсутствующего ключа настроек (отличает «ключа нет» от null).
_MISSING = object()


def _values_equal(a: Any, b: Any) -> bool:
    """Равенство с учётом типа, рекурсивно (аудит c2dbaa8, D10; d5d0ed4, D10).

    Проверка типа отделяет ``false`` от ``0`` (bool против int) и ``null``
    от ``0``; сравнение ``==`` — сами значения. Иначе замена ``false`` на
    ``0`` прошла бы как «без изменений» и ревизия не выросла бы.
    Аудит d5d0ed4, D10: сравнение рекурсивно для вложенных объектов и
    списков — ``{"flag": false}`` против ``{"flag": 0}`` раньше считалось
    равенством (``False == 0``), и правка терялась без роста ревизии.
    """
    if type(a) is not type(b):
        return False
    if isinstance(a, dict):
        return (a.keys() == b.keys()
                and all(_values_equal(a[k], b[k]) for k in a))
    if isinstance(a, list):
        return (len(a) == len(b)
                and all(_values_equal(x, y)
                        for x, y in zip(a, b, strict=False)))
    return a == b


def _migrate_nested_settings(settings: dict[str, Any]) -> dict[str, Any]:
    """Поднять лишний уровень ``settings.settings`` (аудит c2dbaa8, D07).

    Прежний ``profiles.apply`` писал в ``settings`` оболочку профиля
    целиком (``settings.settings.mtu``). Миграция поднимает вложенный
    уровень наверх; явные верхнеуровневые значения имеют приоритет.
    """
    nested = settings.get("settings")
    if not isinstance(nested, dict):
        return settings
    merged = dict(nested)
    for key, value in settings.items():
        if key != "settings":
            merged[key] = value
    return merged


def _default_config() -> dict[str, Any]:
    return {
        "config_rev": 1,
        "settings": {},
        "connection": {
            "desired": DESIRED_OFF,
            "selected": None,
            "mode": "manual",
        },
    }


def _default_catalog() -> dict[str, Any]:
    return {"catalog_rev": 1, "nodes": []}


class DaemonState:
    """Конфиг/каталог профиля с ревизиями; потокобезопасно (RLock).

    Изменения (``patch_settings``, ``select``) повышают ``config_rev`` и
    сохраняют файл атомарно; читатель снимка видит согласованное состояние.
    Битый файл конфигурации — не молчаливый сброс: бросается
    ``DATA_INCOMPATIBLE``, чтобы обновлятор/пользователь увидели проблему.
    """

    def __init__(self, data_dir: Path) -> None:
        self._dir = Path(data_dir)
        self._config_path = self._dir / CONFIG_FILENAME
        self._catalog_path = self._dir / CATALOG_FILENAME
        self._lock = threading.RLock()
        self._config = self._load_config()
        self._catalog = self._load_catalog()

    # -- загрузка/сохранение ------------------------------------------------

    def _read_json(self, path: Path, default: dict[str, Any]) -> dict[str, Any]:
        if not path.exists():
            return copy.deepcopy(default)
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError) as exc:
            raise IpcError("DATA_INCOMPATIBLE",
                           f"нечитаем файл состояния {path.name}: {exc}") \
                from exc
        if not isinstance(data, dict):
            raise IpcError("DATA_INCOMPATIBLE",
                           f"{path.name} — не JSON-объект")
        return data

    def _load_config(self) -> dict[str, Any]:
        data = self._read_json(self._config_path, _default_config())
        # Аудит c2dbaa8, D11: структура, версия и перечисления проверяются
        # ДО открытия на запись — битый файл не сбрасывается молча.
        self._validate_config(data)
        base = _default_config()
        # Слияние с умолчаниями: старые файлы без новых полей не ломаются.
        for key, value in base.items():
            data.setdefault(key, value)
        if not isinstance(data.get("settings"), dict):
            data["settings"] = {}
        else:
            # Аудит c2dbaa8, D07: лишний вложенный уровень ``settings.settings``
            # (остаток прежнего ``profiles.apply``) поднимается наверх.
            data["settings"] = _migrate_nested_settings(data["settings"])
        conn = data.get("connection")
        if not isinstance(conn, dict):
            data["connection"] = base["connection"]
        else:
            for key, value in base["connection"].items():
                conn.setdefault(key, value)
        data["config_rev"] = int(data.get("config_rev") or 1)
        return data

    @staticmethod
    def _validate_config(data: dict[str, Any]) -> None:
        """Проверить структуру конфига (аудит c2dbaa8, D11; d5d0ed4, D11).

        Неверная ревизия, настройки или режим — ``DATA_INCOMPATIBLE``:
        исходные байты сохраняются, молчаливый сброс запрещён (иначе
        последующая запись закрепила бы сброс).
        Аудит d5d0ed4, D11: отсутствие ключа и неверный тип различаются —
        присутствующий ключ с неверным значением (``config_rev=null``,
        ``settings=null``, ``connection=[]``) отклоняется, а не подменяется
        умолчанием.
        """
        if "config_rev" in data:
            rev = data["config_rev"]
            if isinstance(rev, bool) or not isinstance(rev, int) or rev < 1:
                raise IpcError(
                    "DATA_INCOMPATIBLE",
                    f"config.json: config_rev — положительное целое, "
                    f"получено {rev!r}")
        if "settings" in data and not isinstance(data["settings"], dict):
            raise IpcError(
                "DATA_INCOMPATIBLE",
                f"config.json: settings — объект, получено "
                f"{type(data['settings']).__name__}")
        if "connection" in data and not isinstance(data["connection"], dict):
            raise IpcError(
                "DATA_INCOMPATIBLE",
                f"config.json: connection — объект, получено "
                f"{type(data['connection']).__name__}")
        conn = data.get("connection")
        if isinstance(conn, dict):
            # Аудит d5d0ed4, D11: отсутствие поля и недопустимое значение
            # различаются — присутствующий ``desired=null`` / ``selected=123``
            # отклоняется (схема снимка требует on/off и строку|null), а не
            # молча подменяется умолчанием и не ломает схему снимка.
            if "desired" in conn and \
                    conn["desired"] not in (DESIRED_OFF, DESIRED_ON):
                raise IpcError(
                    "DATA_INCOMPATIBLE",
                    f"config.json: неизвестный режим соединения "
                    f"{conn['desired']!r}")
            if "selected" in conn:
                selected = conn["selected"]
                if selected is not None and not isinstance(selected, str):
                    raise IpcError(
                        "DATA_INCOMPATIBLE",
                        "config.json: connection.selected — строка или null")
            mode = conn.get("mode")
            if mode is not None and not isinstance(mode, str):
                raise IpcError(
                    "DATA_INCOMPATIBLE",
                    "config.json: connection.mode — строка")

    def _load_catalog(self) -> dict[str, Any]:
        data = self._read_json(self._catalog_path, _default_catalog())
        # Аудит d5d0ed4, D11: каталог и версия формата — отсутствие ключа и
        # неверный тип различаются; присутствующий ключ с неверным значением
        # отклоняется, а не подменяется умолчанием.
        if "nodes" in data and not isinstance(data["nodes"], list):
            raise IpcError(
                "DATA_INCOMPATIBLE",
                f"catalog.json: nodes — список, получено "
                f"{type(data['nodes']).__name__}")
        # Аудит d5d0ed4, D11: элементы каталога проверяются — узел
        # ``nodes=[null]`` не должен читаться и попадать в снимок.
        if isinstance(data.get("nodes"), list):
            for node in data["nodes"]:
                if not isinstance(node, dict):
                    raise IpcError(
                        "DATA_INCOMPATIBLE",
                        "catalog.json: элемент nodes — объект")
        if "catalog_rev" in data:
            rev = data["catalog_rev"]
            if isinstance(rev, bool) or not isinstance(rev, int) or rev < 1:
                raise IpcError(
                    "DATA_INCOMPATIBLE",
                    f"catalog.json: catalog_rev — положительное целое, "
                    f"получено {rev!r}")
        data.setdefault("nodes", [])
        data["catalog_rev"] = int(data.get("catalog_rev") or 1)
        return data

    def reload(self) -> None:
        """Перечитать конфиг/каталог с диска (после замены файлов обновлятором)."""
        with self._lock:
            self._config = self._load_config()
            self._catalog = self._load_catalog()

    def _save_config(self) -> None:
        self._write_config(self._config)

    def _write_config(self, config: dict[str, Any]) -> None:
        """Атомарно записать КОНКРЕТНЫЙ конфиг на диск.

        Аудит c2dbaa8, D08: запись выполняется для независимой копии до
        публикации её в памяти — сбой записи не меняет живое состояние.
        """
        self._dir.mkdir(parents=True, exist_ok=True)
        tmp = self._config_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(config, ensure_ascii=False, indent=2),
                       encoding="utf-8")
        tmp.replace(self._config_path)

    def _save_catalog(self) -> None:
        self._write_catalog(self._catalog)

    def _write_catalog(self, catalog: dict[str, Any]) -> None:
        """Атомарно записать КОНКРЕТНЫЙ каталог на диск (см. ``_write_config``)."""
        self._dir.mkdir(parents=True, exist_ok=True)
        tmp = self._catalog_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(catalog, ensure_ascii=False, indent=2),
                       encoding="utf-8")
        tmp.replace(self._catalog_path)

    # -- ревизии -------------------------------------------------------------

    @property
    def config_rev(self) -> int:
        with self._lock:
            return int(self._config["config_rev"])

    @property
    def catalog_rev(self) -> int:
        with self._lock:
            return int(self._catalog["catalog_rev"])

    def check_config_rev(self, expected: int) -> None:
        """Сверка ревизии конфигурации; расхождение → STALE_REVISION."""
        current = self.config_rev
        if int(expected) != current:
            raise IpcError("STALE_REVISION",
                           "Настройки изменились. Обновите данные перед "
                           "сохранением.",
                           data={"current_config_rev": current},
                           retryable=False)

    def check_catalog_rev(self, expected: int) -> None:
        current = self.catalog_rev
        if int(expected) != current:
            raise IpcError("STALE_REVISION",
                           "Список узлов изменился. Обновите данные.",
                           data={"current_catalog_rev": current},
                           retryable=False)

    # -- чтение --------------------------------------------------------------

    def settings(self) -> dict[str, Any]:
        with self._lock:
            return copy.deepcopy(self._config["settings"])

    def settings_with_rev(self) -> tuple[dict[str, Any], int]:
        """Настройки И их ревизия в одной операции (аудит c2dbaa8, D09).

        Раньше читатель брал снимок настроек и номер ревизии отдельными
        захватами блокировки: между ними входило изменение, и клиент
        получал старые значения вместе с новой ревизией (и мог формально
        верным номером перезаписать чужую правку).
        """
        with self._lock:
            return (copy.deepcopy(self._config["settings"]),
                    int(self._config["config_rev"]))

    def connection_intent(self) -> dict[str, Any]:
        """Намерение пользователя: desired/selected/mode (без actual)."""
        with self._lock:
            conn = self._config["connection"]
            return {"desired": conn["desired"],
                    "selected": conn["selected"],
                    "mode": conn["mode"]}

    def connection_with_rev(self) -> tuple[dict[str, Any], int]:
        """Намерение соединения И ревизия в одной операции (D09)."""
        with self._lock:
            conn = self._config["connection"]
            return ({"desired": conn["desired"],
                    "selected": conn["selected"],
                    "mode": conn["mode"]},
                    int(self._config["config_rev"]))

    def nodes(self) -> list[dict[str, Any]]:
        with self._lock:
            return copy.deepcopy(self._catalog["nodes"])

    def nodes_with_rev(self) -> tuple[list[dict[str, Any]], int]:
        """Каталог узлов И их ревизия в одной операции (аудит d5d0ed4, D09).

        Раньше ``connection.nodes`` брал список узлов и ``catalog_rev``
        отдельными захватами блокировки: между ними входило изменение
        каталога, и ответ содержал старые узлы вместе с новой ревизией.
        """
        with self._lock:
            return (copy.deepcopy(self._catalog["nodes"]),
                    int(self._catalog["catalog_rev"]))

    def find_node(self, node_id: str) -> dict[str, Any] | None:
        with self._lock:
            for node in self._catalog["nodes"]:
                if isinstance(node, dict) and node.get("id") == node_id:
                    return copy.deepcopy(node)
        return None

    # -- изменение -----------------------------------------------------------

    def patch_settings(self, patch: dict[str, Any]) -> list[str]:
        """Применить точечное изменение; вернуть список изменённых ключей.

        Ревизия повышается один раз на правку (не на поле): клиент со
        старым снимком получит STALE_REVISION, а не тихо перезапишет чужое.

        Аудит c2dbaa8, D08: изменения готовятся в НЕЗАВИСИМОЙ копии и
        публикуются в памяти только после успешной записи на диск —
        сбой записи (диск, замена файла) не оставляет в памяти изменений,
        которые на диске нет. Аудит c2dbaa8, D10: сравнение учитывает тип
        и наличие ключа (``false`` против ``0``, новый ключ против null).
        """
        with self._lock:
            settings = self._config["settings"]
            changed: list[str] = []
            for key, value in patch.items():
                current = settings.get(key, _MISSING)
                if current is _MISSING or not _values_equal(current, value):
                    changed.append(key)
            if not changed:
                return changed
            new_config = copy.deepcopy(self._config)
            for key, value in patch.items():
                new_config["settings"][key] = value
            new_config["config_rev"] = \
                int(new_config["config_rev"]) + 1
            self._write_config(new_config)  # сбой — память не трогаем
            self._config = new_config
            return changed

    def select(self, node_id: str, mode: str) -> None:
        """Зафиксировать выбор узла и режим; повышает config_rev."""
        with self._lock:
            new_config = copy.deepcopy(self._config)
            new_config["connection"]["selected"] = node_id
            new_config["connection"]["mode"] = mode
            new_config["config_rev"] = int(new_config["config_rev"]) + 1
            self._write_config(new_config)  # сбой — память не трогаем
            self._config = new_config

    def set_desired(self, desired: str) -> None:
        with self._lock:
            new_config = copy.deepcopy(self._config)
            new_config["connection"]["desired"] = desired
            new_config["config_rev"] = int(new_config["config_rev"]) + 1
            self._write_config(new_config)  # сбой — память не трогаем
            self._config = new_config

    def replace_nodes(self, nodes: list[dict[str, Any]]) -> int:
        """Заменить список узлов; возвращает новый catalog_rev."""
        with self._lock:
            new_catalog = copy.deepcopy(self._catalog)
            new_catalog["nodes"] = copy.deepcopy(nodes)
            new_catalog["catalog_rev"] = \
                int(new_catalog["catalog_rev"]) + 1
            self._write_catalog(new_catalog)  # сбой — память не трогаем
            self._catalog = new_catalog
            return self._catalog["catalog_rev"]

    def apply_profile(self, profile: dict[str, Any]) -> list[str]:
        """Применить профиль маршрутов/настроек; changed-ключи.

        Аудит c2dbaa8, D07: поле ``settings`` профиля РАСКРЫВАЕТСЯ в
        отдельные ключи настроек, а не пишется вложенным объектом
        ``settings.settings`` — раньше в ``settings`` попадала оболочка
        профиля целиком.
        """
        settings = profile.get("settings")
        patch = settings if isinstance(settings, dict) else {}
        return self.patch_settings(patch)

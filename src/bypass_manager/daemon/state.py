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
        base = _default_config()
        # Слияние с умолчаниями: старые файлы без новых полей не ломаются.
        for key, value in base.items():
            data.setdefault(key, value)
        if not isinstance(data.get("settings"), dict):
            data["settings"] = {}
        conn = data.get("connection")
        if not isinstance(conn, dict):
            data["connection"] = base["connection"]
        else:
            for key, value in base["connection"].items():
                conn.setdefault(key, value)
        data["config_rev"] = int(data.get("config_rev") or 1)
        return data

    def _load_catalog(self) -> dict[str, Any]:
        data = self._read_json(self._catalog_path, _default_catalog())
        if not isinstance(data.get("nodes"), list):
            data["nodes"] = []
        data["catalog_rev"] = int(data.get("catalog_rev") or 1)
        return data

    def reload(self) -> None:
        """Перечитать конфиг/каталог с диска (после замены файлов обновлятором)."""
        with self._lock:
            self._config = self._load_config()
            self._catalog = self._load_catalog()

    def _save_config(self) -> None:
        self._dir.mkdir(parents=True, exist_ok=True)
        tmp = self._config_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(self._config, ensure_ascii=False, indent=2),
                       encoding="utf-8")
        tmp.replace(self._config_path)

    def _save_catalog(self) -> None:
        self._dir.mkdir(parents=True, exist_ok=True)
        tmp = self._catalog_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(self._catalog, ensure_ascii=False, indent=2),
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

    def connection_intent(self) -> dict[str, Any]:
        """Намерение пользователя: desired/selected/mode (без actual)."""
        with self._lock:
            conn = self._config["connection"]
            return {"desired": conn["desired"],
                    "selected": conn["selected"],
                    "mode": conn["mode"]}

    def nodes(self) -> list[dict[str, Any]]:
        with self._lock:
            return copy.deepcopy(self._catalog["nodes"])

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
        """
        with self._lock:
            settings = self._config["settings"]
            changed: list[str] = []
            for key, value in patch.items():
                if settings.get(key) != value:
                    changed.append(key)
                settings[key] = value
            if changed:
                self._config["config_rev"] = int(self._config["config_rev"]) + 1
                self._save_config()
            return changed

    def select(self, node_id: str, mode: str) -> None:
        """Зафиксировать выбор узла и режим; повышает config_rev."""
        with self._lock:
            conn = self._config["connection"]
            conn["selected"] = node_id
            conn["mode"] = mode
            self._config["config_rev"] = int(self._config["config_rev"]) + 1
            self._save_config()

    def set_desired(self, desired: str) -> None:
        with self._lock:
            self._config["connection"]["desired"] = desired
            self._config["config_rev"] = int(self._config["config_rev"]) + 1
            self._save_config()

    def replace_nodes(self, nodes: list[dict[str, Any]]) -> int:
        """Заменить список узлов; возвращает новый catalog_rev."""
        with self._lock:
            self._catalog["nodes"] = copy.deepcopy(nodes)
            self._catalog["catalog_rev"] = \
                int(self._catalog["catalog_rev"]) + 1
            self._save_catalog()
            return self._catalog["catalog_rev"]

    def apply_profile(self, profile: dict[str, Any]) -> list[str]:
        """Применить профиль маршрутов/настроек; changed-ключи."""
        patch = {k: v for k, v in profile.items()
                 if k not in ("id", "name", "description")}
        return self.patch_settings(patch)

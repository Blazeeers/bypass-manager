"""Порты ввода-вывода ядра.

``core/services`` выполняет любой I/O только через эти порты. Реализации
подсовываются снаружи: платформенные адаптеры — в приложении, фейки — в
тестах. Список портов финализирован по инвентаризации побочных эффектов
(docs/inventory/side-effects.md, фаза 0.1); кандидаты на фазу 4 —
``Scheduler`` (threading/jobs), ``Dns`` (DoH-разрешение), ``Logging``
(журнал действий и предупреждений).

Первый этап — только сигнатуры и докстринги (PLAN.md §7).
"""

from __future__ import annotations

from pathlib import Path
from typing import Protocol, runtime_checkable


@runtime_checkable
class Clock(Protocol):
    """Время и паузы: ядро не вызывает time напрямую."""

    def now(self) -> float:
        """Монотонное или системное время в секундах (контракт уточняется)."""
        ...

    def sleep(self, seconds: float) -> None:
        """Пауза на ``seconds`` секунд."""
        ...


@runtime_checkable
class Fs(Protocol):
    """Файловая система: чтение/запись/бэкапы в каталогах, выданных портом Paths."""

    def read_text(self, path: Path) -> str:
        """Прочитать файл целиком; OSError/ValueError — на усмотрение вызывающего."""
        ...

    def read_bytes(self, path: Path) -> bytes:
        """Прочитать файл как байты (скачанные ассеты)."""
        ...

    def write_text(self, path: Path, text: str, *,
                   atomic: bool = True) -> None:
        """Записать файл; при ``atomic`` — временный файл + rename (§5.4)."""
        ...

    def write_bytes(self, path: Path, data: bytes, *,
                    atomic: bool = True) -> None:
        """Записать байты; при ``atomic`` — временный файл + rename: обрыв
        записи не оставляет полуправого файла (§9, фаза 1)."""
        ...

    def exists(self, path: Path) -> bool:
        """Существует ли путь."""
        ...

    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        """Удалить файл; ``missing_ok`` — не ронять при отсутствии."""
        ...

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        """Создать каталог; существующий — не ошибка."""
        ...

    def rename(self, src: Path, dst: Path) -> None:
        """Атомарное переименование/замена в пределах одной ФС (файл или
        каталог); разные ФС — ошибка.

        Замена существующей цели ОБЯЗАТЕЛЬНА и атомарна: на Windows это
        ``os.replace``, а не ``os.rename`` (тот падает с WinError 183, если
        цель есть — CI windows-latest поймал это 09.12.2026). Для
        непустых каталогов Windows требует junction/symlink (фаза 5).
        """
        ...

    def listdir(self, path: Path) -> list[Path]:
        """Содержимое каталога."""
        ...

    def backup(self, path: Path, *, limit: int = 3) -> None:
        """Бэкап файла с лимитом копий (как в bypass-omarchy 4.0.12)."""
        ...


@runtime_checkable
class Http(Protocol):
    """HTTP-загрузки: подписки, GitHub-релизы, проверка хешей."""

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        """GET-запрос: (код ответа, тело). Сетевая ошибка — исключение."""
        ...


@runtime_checkable
class Net(Protocol):
    """Сетевые пробы без запуска процессов."""

    def tcp_probe(self, host: str, port: int, *,
                  timeout: float = 5.0) -> int:
        """TCP-доступность: задержка в мс или -1."""
        ...

    def default_gateway(self) -> str | None:
        """Шлюз по умолчанию или None (для NetworkWatch-политики)."""
        ...


@runtime_checkable
class Process(Protocol):
    """Процессы: запуск и остановка только через адаптеры платформ."""

    def run(self, argv: list[str], *,
            timeout: float | None = None) -> tuple[int, str, str]:
        """Синхронный запуск: (код, stdout, stderr)."""
        ...

    def start(self, argv: list[str]) -> int:
        """Фоновый запуск, возврат PID."""
        ...

    def kill_exact_path(self, path: Path) -> bool:
        """Убить ТОЛЬКО по точному пути исполняемого файла (урок
        bypass-omarchy 4.0.12: убийство по имени задевает чужие процессы)."""
        ...

    def list_by_name(self, name: str) -> list[int]:
        """PID процессов с именем ``name`` (без убийства)."""
        ...


@runtime_checkable
class Paths(Protocol):
    """Каталоги приложения: Windows %APPDATA% против Linux XDG (§11)."""

    def data_dir(self) -> Path:
        """Каталог данных (конфиги, профили)."""
        ...

    def state_dir(self) -> Path:
        """Каталог состояния (история, кэши обновлений)."""
        ...

    def cache_dir(self) -> Path:
        """Каталог кэшей (скачанные архивы, staging)."""
        ...


@runtime_checkable
class SecretsStore(Protocol):
    """Хранилище секретов (ключи REALITY, токены): ядро не логирует значения."""

    def put(self, key: str, value: str) -> None:
        ...

    def get(self, key: str) -> str | None:
        ...


@runtime_checkable
class Notify(Protocol):
    """Уведомления пользователя (трей/бар): ядро не рисует UI."""

    def info(self, text: str) -> None:
        ...

    def warn(self, text: str) -> None:
        ...


@runtime_checkable
class Locks(Protocol):
    """Сериализация обновлений одного компонента (PLAN.md §5.4.2).

    Механика платформенная: flock (Linux) / мьютекс или лок-файл (Windows);
    реализация — в адаптерах. Ядро использует только acquire/release.
    """

    def acquire(self, key: str, timeout: float = 10.0) -> bool:
        """Занять лок; False — не удалось (уже занят / истёк timeout)."""
        ...

    def release(self, key: str) -> None:
        ...

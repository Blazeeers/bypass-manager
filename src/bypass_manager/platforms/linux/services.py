"""Сервисные адаптеры Linux (PLAN.md §7, фаза 5, подшаг 5B).

Источники паттернов — вендоренный bypass-omarchy 4.1.2:

* ``lib/omavpn_core/actions.py`` — вызовы systemctl (``_systemctl``,
  ``_run_command``, маркеры отказа в правах, ``enable --now``/``disable --now``
  для zapret, ``--user`` для tg-ws-proxy, выбор юнита zapret2/zapret1);
* ``lib/omavpn_core/zapret2.py`` — файл стратегии (``zapret-strategy.json``);
* ``bin/omavpn``/``bin/omavpn-guard`` — pid-файл sing-box (``singbox.pid``,
  ``sing-box run -c <config>``).

Швы (``runner``/``popen``/``terminate``/``environ``/``reload_fn``) — точки
подмены для контрактных тестов: реальные systemctl/sing-box тесты не зовут.
Политика omarchy «``pkexec`` не зовём из автоциклов — человек жмёт кнопку»
сохраняется на вызывающей стороне; адаптер даёт только механизм
(``system.PkexecElevation``).
"""

from __future__ import annotations

import json
import os
import signal
import subprocess
import time
from collections.abc import Callable, Sequence
from pathlib import Path
from typing import Any

#: Таймаут systemctl: это команда, а не служба (копия actions.py).
SYSTEMCTL_TIMEOUT = 30.0
#: Таймаут установочной команды zapret2 (AUR-сборка может быть долгой).
INSTALL_TIMEOUT = 900.0
#: Допуск сверки времени создания процесса с моментом записи pid-файла
#: (секунды). Аудит c2dbaa8, F07: расхождение больше допуска — PID
#: переустановлен другим процессом, чужой не останавливаем.
PID_IDENTITY_TOLERANCE = 5.0

#: Юниты zapret: целевой — zapret2, откат — zapret1 (копия actions.py).
ZAPRET_UNIT = "zapret.service"
ZAPRET2_UNIT = "zapret2.service"
ZAPRET_UNIT_DIRS = (
    "/etc/systemd/system",
    "/usr/lib/systemd/system",
    "/lib/systemd/system",
    "/run/systemd/system",
)

#: Признаки отказа в правах в выводе systemctl/polkit (копия actions.py).
PRIVILEGE_MARKERS = (
    "interactive authentication required",
    "authentication is required",
    "access denied",
    "permission denied",
    "not permitted",
    "polkit",
)


def _run_command(command: Sequence[str], timeout: float):
    """Точка запуска systemctl по образцу ``actions._run_command``."""
    return subprocess.run(
        [str(item) for item in command],
        capture_output=True, text=True, timeout=max(0.1, float(timeout)),
    )


def _unit_arg(name: Any) -> str:
    """Дешёвая защита аргумента юнита (философия actions.py): без пробелов,
    управляющих символов и ведущего дефиса — аргумент не попадёт в командную
    строку даже при ошибке верхнего слоя."""
    text = str(name or "").strip()
    if not text or text.startswith("-"):
        raise ValueError("имя юнита пустое или начинается с дефиса")
    if any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in text):
        raise ValueError("имя юнита не должно содержать пробелов и "
                         "управляющих символов")
    return text


def _privilege_marker(text: str) -> bool:
    lowered = text.lower()
    return any(marker in lowered for marker in PRIVILEGE_MARKERS)


class SystemdServices:
    """Протокол ``Services`` на systemctl: копия паттерна ``actions._systemctl``.

    ``autostart=True`` — семантика zapret: ``start`` = ``enable --now``
    (намерение переживает ребут), ``stop`` = ``disable --now``; ``restart``
    автозапуск не меняет. ``user=True`` — пользовательские юниты
    (``systemctl --user``, семантика tg-ws-proxy). Возврат ``bool`` — по
    протоколу; детальный результат (включая ``needs_privileges``) даёт
    :meth:`run_op` — его прикладной слой использует на внедрении.
    """

    def __init__(self, *, user: bool = False, autostart: bool = False,
                 timeout: float = SYSTEMCTL_TIMEOUT,
                 runner: Callable[[list, float], Any] | None = None) -> None:
        self._user = user
        self._autostart = autostart
        self._timeout = timeout
        self._runner = runner or _run_command

    def _prefix(self) -> list[str]:
        return ["systemctl", "--user"] if self._user else ["systemctl"]

    def run_op(self, op: str, name: Any) -> dict:
        """Один вызов systemctl с честным различением «нет прав» и «не вышло»
        (копия ``actions._systemctl``)."""
        if op not in ("start", "stop", "restart"):
            return {"ok": False,
                    "error": f"{op}: допустимо start, stop или restart"}
        try:
            unit = _unit_arg(name)
        except ValueError as exc:
            return {"ok": False, "reason": str(exc)}
        command = self._prefix()
        if self._autostart and op == "start":
            command += ["enable", "--now"]
        elif self._autostart and op == "stop":
            command += ["disable", "--now"]
        else:
            command += [op]
        command.append(unit)
        try:
            done = self._runner(command, self._timeout)
        except (OSError, subprocess.SubprocessError, ValueError) as exc:
            return {"ok": False, "reason": f"{type(exc).__name__}: {exc}"}
        if done.returncode == 0:
            return {"ok": True}
        lines = (done.stderr or done.stdout or "").strip().splitlines()
        detail = lines[0][:200] if lines \
            else f"systemctl: код {done.returncode}"
        if _privilege_marker(detail):
            return {"ok": False, "error": "needs_privileges",
                    "reason": detail}
        return {"ok": False, "reason": detail}

    def start(self, name: str) -> bool:
        return bool(self.run_op("start", name).get("ok"))

    def stop(self, name: str) -> bool:
        return bool(self.run_op("stop", name).get("ok"))

    def restart(self, name: str) -> bool:
        return bool(self.run_op("restart", name).get("ok"))

    def state(self, name: str) -> str:
        """Состояние юнита: ``running``/``stopped``/``unknown``
        (``systemctl is-active``)."""
        try:
            unit = _unit_arg(name)
        except ValueError:
            return "unknown"
        command = self._prefix() + ["is-active", unit]
        try:
            done = self._runner(command, self._timeout)
        except (OSError, subprocess.SubprocessError, ValueError):
            return "unknown"
        words = (done.stdout or "").strip().split()
        first = words[0] if words else ""
        if first == "active":
            return "running"
        if first in ("inactive", "failed"):
            return "stopped"
        return "unknown"


class Zapret2DpiBypass:
    """Протокол ``DpiBypass``: юнит zapret2/zapret1 + файл стратегии.

    Выбор юнита — копия ``actions._zapret_unit``: override-переменная
    окружения, затем наличие ``zapret2.service`` в каталогах юнитов, иначе
    ``zapret.service``. Стратегия — JSON-файл (образец ``zapret_set``:
    валидация длины/символов; запись вне песочницы упадёт в правах —
    честный ``False``, без тихого успеха). Установка zapret2 на Linux —
    shell-часть (root из терминала): по умолчанию честный отказ;
    ``install_command`` подключает фактическую команду.
    """

    def __init__(self, *, services: Any | None = None,
                 unit_override_env: str = "OMAVPN_ZAPRET_UNIT",
                 unit_dirs: Sequence[str] = ZAPRET_UNIT_DIRS,
                 strategy_path: Path | None = None,
                 install_command: Sequence[str] | None = None,
                 install_timeout: float = INSTALL_TIMEOUT,
                 environ: dict[str, str] | None = None,
                 runner: Callable[[list, float], Any] | None = None) -> None:
        self._services = services or SystemdServices(autostart=True)
        self._unit_override_env = unit_override_env
        self._unit_dirs = tuple(unit_dirs)
        self._strategy_path = Path(strategy_path) \
            if strategy_path is not None else None
        self._install_command = list(install_command) \
            if install_command else None
        self._install_timeout = install_timeout
        self._environ = environ
        self._runner = runner or _run_command

    def unit(self) -> str:
        """Какой юнит zapret дёргать: override → zapret2 при наличии → zapret1."""
        env = os.environ if self._environ is None else self._environ
        override = str(env.get(self._unit_override_env, "")).strip()
        if override:
            return override
        for base in self._unit_dirs:
            if os.path.exists(os.path.join(base, ZAPRET2_UNIT)):
                return ZAPRET2_UNIT
        return ZAPRET_UNIT

    def install(self) -> tuple[bool, str]:
        """Установить zapret2. Shell-часть по умолчанию — честный отказ."""
        if self._install_command is None:
            return (False, "установка zapret2 на Linux — shell-часть: "
                           "запустите install.sh из терминала (нужен root)")
        try:
            done = self._runner(self._install_command, self._install_timeout)
        except (OSError, subprocess.SubprocessError, ValueError) as exc:
            return (False, f"{type(exc).__name__}: {exc}")
        if done.returncode == 0:
            return (True, "установка zapret2 выполнена")
        lines = (done.stderr or done.stdout or "").strip().splitlines()
        detail = lines[0][:200] if lines \
            else f"код {done.returncode}"
        return (False, f"установка zapret2 не удалась: {detail}")

    def start(self, strategy: str) -> bool:
        """Запустить обход; непустая стратегия сначала сохраняется в файл.

        Пустая стратегия — «запустить без смены стратегии». Невалидная
        стратегия (длина >120, управляющие символы, не задан путь файла) —
        ``False``: тихий запуск без стратегии хуже честного отказа.
        """
        text = str(strategy or "").strip()
        if text:
            if len(text) > 120 or any(ord(ch) < 32 or ord(ch) == 127
                                      for ch in text):
                return False
            if not self._write_strategy(text):
                return False
        return bool(self._services.start(self.unit()))

    def stop(self) -> bool:
        return bool(self._services.stop(self.unit()))

    def strategy(self) -> str:
        """Текущая стратегия из файла или пустая строка (битый файл — «нет»)."""
        if self._strategy_path is None:
            return ""
        try:
            data = json.loads(self._strategy_path.read_text(
                encoding="utf-8", errors="replace"))
        except (OSError, ValueError):
            return ""
        if not isinstance(data, dict):
            return ""
        return str(data.get("strategy") or "")

    def _write_strategy(self, text: str) -> bool:
        if self._strategy_path is None:
            return False
        payload = {"strategy": text, "ts": int(time.time()),
                   "source": "platform"}
        try:
            self._strategy_path.parent.mkdir(parents=True, exist_ok=True)
            self._strategy_path.write_text(
                json.dumps(payload, ensure_ascii=False) + "\n",
                encoding="utf-8")
        except OSError:
            return False
        return True


class SingBoxTun:
    """Протокол ``Tun``: sing-box по pid-файловому образцу omarchy.

    Монолитный CLI omavpn запускает ``sing-box run -c <config>`` и ведёт
    pid-файл; адаптер зеркалит паттерн: запуск → pid-файл, остановка →
    сигнал живому pid, статус → pid-файл + жизнь процесса (``/proc``).
    Генерация конфига — дело приложения (``profiles``): адаптер принимает
    готовый путь. Швы ``popen``/``terminate``/``reload_fn`` — подмена для
    тестов и для прикладного цикла при внедрении.
    """

    def __init__(self, *, config_path: Path, pid_path: Path | None = None,
                 run_argv: Sequence[str] | None = None,
                 popen: Callable[[list], Any] | None = None,
                 terminate: Callable[[int], None] | None = None,
                 reload_fn: Callable[[], None] | None = None,
                 started_fn: Callable[[int], float | None] | None = None
                 ) -> None:
        self._config = Path(config_path)
        self._pid_path = Path(pid_path) if pid_path is not None else None
        self._run_argv = list(run_argv) if run_argv is not None else None
        self._popen = popen or subprocess.Popen
        self._terminate = terminate or (
            lambda pid: os.kill(pid, signal.SIGTERM))
        self._reload = reload_fn
        # Аудит c2dbaa8, F07: шов времени создания процесса (epoch-секунды или
        # None). По нему pid-файловый PID сверяется с моментом записи файла:
        # переустановленный PID (чужой процесс) не останавливается.
        self._started_fn = started_fn
        # Аудит c2dbaa8, F06: дескриптор процесса в памяти (текущая сессия).
        # pid_path необязателен и может быть недоступен — тогда единственный
        # источник pid этот дескриптор, иначе контроллер теряет процесс:
        # статус без pid, повторный старт дублирует запуск, остановка не
        # вызывает terminate.
        self._process: Any | None = None

    def _argv(self) -> list[str]:
        if self._run_argv is not None:
            return list(self._run_argv)
        return ["sing-box", "run", "-c", str(self._config)]

    def _read_pid(self) -> int | None:
        if self._pid_path is None:
            return None
        try:
            text = self._pid_path.read_text(encoding="utf-8").strip()
        except OSError:
            return None
        try:
            pid = int(text)
        except ValueError:
            return None
        return pid if pid > 0 else None

    def _mem_pid(self) -> int | None:
        """Pid из in-memory дескриптора (текущая сессия), иначе None."""
        if self._process is None:
            return None
        try:
            pid = int(getattr(self._process, "pid", 0) or 0)
        except (TypeError, ValueError):
            return None
        return pid if pid > 0 else None

    def _running_pid(self) -> int | None:
        """Pid живого процесса: сначала дескриптор, затем pid-файл.

        Аудит d5d0ed4, F07: pid-файловый pid сверяется с идентичностью —
        устаревший pid (переустановлен чужим процессом) не считается
        работающим ни в ``status``, ни в ``start``.
        """
        mem = self._mem_pid()
        if mem is not None and self._is_alive(mem):
            return mem
        file_pid = self._read_pid()
        if file_pid is not None and self._is_alive(file_pid) \
                and not self._identity_mismatch(file_pid):
            return file_pid
        return None

    def _identity_mismatch(self, pid: int) -> bool:
        """PID переустановлен чужим процессом? (аудит c2dbaa8, F07).

        Pid-файловый pid может указывать на процесс, занявший место прежнего.
        Сверяем время создания (шов ``started_fn``) с моментом записи
        pid-файла (≈ время старта): расхождение больше допуска — это чужой
        процесс. Нет шва или времени — не блокируем (откат к проверке
        жизни), иначе остановка легитимного процесса стала бы невозможной.
        """
        if self._started_fn is None or self._pid_path is None:
            return False
        try:
            creation = self._started_fn(pid)
        except (OSError, ValueError, TypeError):
            return False
        if creation is None:
            return False
        try:
            written = self._pid_path.stat().st_mtime
        except OSError:
            return False
        return abs(float(creation) - written) > PID_IDENTITY_TOLERANCE

    @staticmethod
    def _is_alive(pid: int) -> bool:
        return Path(f"/proc/{pid}").exists()

    def start(self) -> bool:
        """Запустить туннель; уже живой процесс — идемпотентный успех.

        Аудит c2dbaa8, F06: живой процесс ищется по in-memory дескриптору и
        pid-файлу; после запуска дескриптор сохраняется — управляемость не
        теряется, даже если pid_path не задан или записать его не удалось.
        """
        if self._running_pid() is not None:
            return True
        try:
            process = self._popen(self._argv())
        except (OSError, ValueError):
            return False
        self._process = process  # дескриптор — управляемость и без pid-файла
        new_pid = int(getattr(process, "pid", 0) or 0)
        if self._pid_path is not None and new_pid > 0:
            try:
                self._pid_path.parent.mkdir(parents=True, exist_ok=True)
                self._pid_path.write_text(f"{new_pid}\n", encoding="utf-8")
            except OSError:
                pass  # pid-файл не записан; дескриптор сохраняет управляемость
        return True

    def stop(self) -> bool:
        """Остановить туннель: сигнал живому процессу; «уже не работает» —
        успех. Приоритет — in-memory дескриптор, затем pid-файл (F06).

        Аудит c2dbaa8, F07: pid-файловый pid может быть переустановлен
        чужим процессом — перед сигналом сверяем время создания; при
        неопределённости чужой процесс не останавливаем.
        """
        pid = self._mem_pid()
        from_descriptor = pid is not None
        if pid is None:
            pid = self._read_pid()
        if pid is None:
            return True
        if self._is_alive(pid):
            if not from_descriptor and self._identity_mismatch(pid):
                # Чужой процесс (PID переустановлен) — не сигналим; pid-файл
                # устарел.
                self._process = None
                if self._pid_path is not None:
                    try:
                        self._pid_path.unlink(missing_ok=True)
                    except OSError:
                        pass
                return True
            try:
                self._terminate(pid)
            except OSError:
                return False
        self._process = None
        if self._pid_path is not None:
            try:
                self._pid_path.unlink(missing_ok=True)
            except OSError:
                pass
        return True

    def status(self) -> dict:
        """Состояние туннеля: жизнь процесса по дескриптору и pid-файлу
        (детали — CONTRACT)."""
        pid = self._running_pid()
        return {"running": pid is not None,
                "pid": pid,
                "config": str(self._config)}

    def refresh_anti_loop(self) -> None:
        """Обновить анти-цикл после смены маршрутов.

        Пересборка конфига sing-box — дело приложения (CLI omavpn); адаптер
        зовёт инъектированный ``reload_fn``, если он задан, иначе no-op.
        """
        if self._reload is not None:
            self._reload()

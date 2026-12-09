# Инвентаризация побочных эффектов (фаза 0.1)

Метод: grep по категориям I/O в обоих кодовых базах (09.12.2026):

- **tray**: `bypass-tray/src/bypass_tray/*.py` (54 модуля, master v2.0.3.1);
- **omarchy**: `bypass-release-4111/lib/omavpn_core/*.py` + `bin/omavpn*`
  (4.0.11.1; в 4.1.2 состав lib чуть шире — 34 файла, пересчитать
  `tools/stats.py` на 4.1.2).

Подсчёт — вхождений паттернов в строках (грубо, но достаточно для выбора
портов; точные точки будут уточняться при переносе модулей).

## Таблица категорий

| Категория | tray | omarchy | Куда относится | Фаза |
|---|---:|---:|---|---|
| `subprocess` (sc.exe, taskkill, netsh, systemctl, ip, nmcli…) | 71 | 51 | протоколы `platforms/base.py` (Services, DpiBypass, Tun, Processes) + порт `Process` | 5 (адаптеры), порт — 0 |
| `socket` (TCP-пробы, unix-сокет агента) | 16 | 68 | порт `Net` (пробы); unix-сокет JSON-RPC — платформенный (Linux) | 0/4 |
| `urllib` (подписки, GitHub-релизы, DoH) | 100 | 37 | порт `Http`; DoH — кандидат порт `Dns` | 1 (загрузчик), 4 (Dns) |
| `winreg` (реестр HKCU: прокси, автозапуск) | 110 | 0 | только `platforms/windows` (SystemProxy, автозапуск) | 5 |
| `ctypes` (WinDivert, системные вызовы Windows) | 84 | 0 | только `platforms/windows` | 5 |
| `psutil` (процессы, трафик) | 78 | 0 | порт `Processes`/`Process`; `psutil` разрешён только в `services/traffic` (PLAN.md §1) | 4 |
| `time.sleep` (паузы, дедлайны) | 45 | 4 | порт `Clock` | 0 |
| `threading` (фоновые задачи, guard, опрос) | 92 | 38 | кандидат порт `Scheduler` + `services/jobs` | 4 |
| `random` (джиттер, выбор сервера) | 0 | 5 | чистая доменная логика (seed — явный аргумент) | 4 |
| `shutil` (копии, бэкапы, удаление) | 41 | 28 | порт `Fs` (backup/copy/remove) | 0 |
| `tempfile` (staging, временные копии) | 13 | 13 | порт `Fs` (staging-каталоги, §5.4) | 1 |
| файловые записи (`write_text`/`atomic_write`/`json.dump`) | 72 | 18 | порт `Fs` (атомарная запись) | 0 |

## Выводы

1. **Порты первого этапа подтверждены**: `Clock`, `Fs`, `Http`, `Net`,
   `Process`, `Paths`, `SecretsStore`, `Notify` — покрывают категории,
   нужные фазам 0–2 (links, манифест, секреты, сравнение версий).
2. **Кандидаты на фазу 4**: `Scheduler` (threading: guard, jobs, опрос —
   130 вхождений суммарно), `Dns` (DoH-разрешение в tray), `Logging`
   (журнал действий: `activity.log`, `_warn_once`).
3. **winreg/ctypes — не порты**: только Windows-специфика, живут в
   `platforms/windows` (фаза 5). В ядро не тащить.
4. **psutil** — единственная сторонняя библиотека ядра, только в
   `services/traffic` (разрешение PLAN.md §1).
5. **Асимметрия tray/omarchy видна**: tray — 110 winreg + 84 ctypes
   (платформенная глубина Windows), omarchy — 68 socket + 37 urllib
   (сетевая активность ядра: пробы, агент). Это подтверждает границу
   PLAN.md §16: объединяется логика, не механизмы.

Пересчёт таблицы: `tools/stats.py` (модули/строки/тесты) + повторный grep
по категориям при старте фазы 4.
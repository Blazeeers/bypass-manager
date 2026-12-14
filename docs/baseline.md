# Baseline — воспроизводимый снимок (карточка A02)

Дата снимка: 14.12.2026. Стенд: рабочая машина Windows (см. «Версии»).
Инвентаризация поведения Python-эталопа — отдельно, в
[docs/go/BASELINE.md](go/BASELINE.md); здесь — ревизии, версии, результаты
старых тестов и перечень непроверенных сценариев.

## Снимок

| Проект | URL | Ревизия | Состояние дерева |
|---|---|---|---|
| Ядро bypass-manager | https://github.com/Blazeeers/bypass-manager.git | ветка `Go-migration`, `62589c5b0df03243b0b03771a38ee5c49b0e7a42` | локальные правки (ниже); исходный код Python не изменён |
| apps/bypass-tray | венорен в ядро, отдельного `.git` нет | та же ревизия, что ядро | без изменений |
| apps/bypass-omarchy | венорен в ядро, отдельного `.git` нет | та же ревизия, что ядро | без изменений |
| bypass-tray-audit (отдельный checkout Tray) | https://github.com/Blazeeers/bypass-tray | ветка `main`, `0bd990cf59a8d6a5d65e2fa30e508fd5a79dbe22` | отслеживаемое дерево чисто; неотслеживаемые файлы аудита (ниже) |

Ревизия `main` ядра на момент снимка: `6c354b7` (origin/main = origin/Go-migration
до локального коммита `62589c5`).

## Версии стенда

- Python 3.12.10 (изолированное окружение `.venv-a02`, создано для A02)
- Go 1.27.4 windows/amd64 (`C:\Program Files\Go\bin`)
- Windows 11 Домашняя, NT 10.0.26300.0
- git 2.55.0.windows.3

## Локальные правки (хэши без содержимого)

Ядро, отслеживаемые изменения (diff-хэш `git diff HEAD` на момент снимка):
`fcb55173294bc33b7823823c7435b2adc15a1a09` — изменены `.gitignore`,
`QWEN.md`, `docs/go/README.md`, `go/README.md` (правки A01, документация).

Новые файлы на момент снимка (git hash-object):

| Файл | Хэш |
|---|---|
| CONTRIBUTING.md | `1a932ffe418777aac88c46191728b8880a351158` |
| SECURITY.md | `ed1731ca8eed9104502e73ebfd9bc866e3bd8e1c` |
| docs/GO-PLAN.md | `4526772fd1c8e8971184b2783f2fa296feecf069` |
| docs/index.md | `552e777422580154dd2ca0b91abc08f1e7c5a0b3` |
| docs/progress/tasks.tsv | `6119f9e4d84d85b2b3ab440b9441e4c8a8822a41` |
| docs/progress/NEXT.md | `706bccec70873326ee44cc8cf117c4b89b19bad8` |

bypass-tray-audit: неотслеживаемые файлы аудита — `.tools/`, `.venv-audit/`,
`AUDIT-FEEDBACK-ADDENDUM.md`, `AUDIT-NOTES.md`, `AUDIT-REPORT.md`,
`WORK-PLAN.md`, `packaging/obhody-setup.iss`, `ruff-full.txt`, `ruff-out.txt`,
`tests-out.txt` (содержимое не фиксируется).

## Результаты старых тестов (изолированное окружение, 14.12.2026)

Отчёты: `artifacts/62589c5/windows/A02/` (каталог исключён из Git).

| Сьют | Команда | Результат | Отчёт |
|---|---|---|---|
| Ядро (офлайн) | `python -m pytest` | 1716 passed, 33 skipped, 86 subtests, 25.78 с | core-pytest.txt |
| Ruff | `ruff check src tests tools packages` | All checks passed | ruff.txt |
| Реестр IPC | `python tools/gen_ipc_registry.py --check` | актуален | ipc-registry-check.txt |
| Манифест | `python tools/validate_manifest.py` | валиден; TODO-строк чек-листа: 0 | validate-manifest.txt |
| Tray (unittest) | `python -m unittest discover -s tests -p "test_*.py" -v` (из apps/bypass-tray) | 1762 тестов, OK, 56.8 с | tray-unittest.txt |
| Omarchy (pytest) | `python -m pytest tests/ -q` (из apps/bypass-omarchy) | срыв сборки на Windows: 5 модулей (см. ниже) | omarchy-pytest.txt |
| Go-каркас | `go vet ./...`, `go test -count=1 ./...` (из go/) | 8 пакетов OK | — |

## Исходные сбои и их воспроизводимость

1. **Omarchy на Windows** — 5 ошибок сборки: `ModuleNotFoundError: No module
   named 'fcntl'` (test_fix3_regressions, test_review_408_shell и др.),
   `AttributeError: module 'socketserver' has no attribute
   'ThreadingUnixStreamServer'` (test_audit_updates_qml,
   test_review_409_dashboard_buttons, test_review_410_settings). Это
   ОС-зависимые модули (Linux-only); в CI сьют идёт на ubuntu. На Windows
   не воспроизводятся по конструкции — не дефект.
2. **Сьют Tray на рабочей машине** — прошёл (1762 OK), но имеет системные
   побочные эффекты: тронул системный прокси, у пользователя прервалось
   соединение (инцидент 14.12.2026, зафиксирован владельцем). На рабочей
   машине более не запускать; только изолированная VM.
3. **xray-золотые тесты** (`tools/ci_xray_goldens.py`) — не запускались:
   требуют загрузки закреплённого бинарника из сети. Отложены решением
   владельца от 14.12.2026 («реальную сеть не трогай»).

## Непроверенные сценарии (перечень)

- Сьют Omarchy целиком — нужна Linux VM (CI-задача apps-omarchy).
- xray -test по golden-конфигам — нужна загрузка бинарника (сеть) либо
  локальный стенд с готовым xray.
- wheel-e2e (`ci_wheel_check.py`, `ci_daemon_e2e.py`) — не запускался.
- Race-детектор (`go test -race`) — нет gcc/cgo на машине; только CI Linux.
- Матрица Python 3.10/3.11/3.13 — локально доступна только 3.12.10.
- CI-матрица целиком (ubuntu/windows × 3.10–3.13) — только локальная
  подмножества; полный прогон — в CI.
- Повтор A02 с того же снимка — отложен до отдельной сессии (приёмка
  карточки).

## Повтор

Повтор с того же снимка: те же команды в изолированном окружении
(`.venv-a02`), тот же перечень отчётов. Расхождения фиксировать как drift
снимка. Сьюты Tray/Omarchy на рабочей машине не запускать (инцидент выше).
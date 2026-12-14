# HISTORY — история этапов Go-миграции

## 14.12.2026 — Этап 0: подготовка репозитория

- Инвентаризация исходного состояния (BASELINE.md), SHA 6c354b7.
- Создан Go-модуль go/ (module github.com/Blazeeers/bypass-manager/go,
  go 1.27): cmd/bypass-manager (version/help), internal/buildinfo, тесты.
- Документация docs/go/: README, BASELINE, ARCHITECTURE (7 диаграмм),
  ADR-001…ADR-015, DEVELOPMENT, TESTING, ROADMAP, STATUS, progress/.
- CI: .github/workflows/go-ci.yml (Linux+Windows, gofmt/vet/test/build/race
  на Linux, проверка go.mod/go.sum после tidy).
- .gitignore (Go-секция), README.md (секция ветки), QWEN.md (правила).
- Решения: ADR-001 (Go), ADR-003 (один модуль), ADR-011 (Python-эталон),
  ADR-013 (ветка Go-migration) — приняты; остальные — предложены.
- Блокеры зафиксированы: GO-PLAN.md отсутствует; race недоступен на Windows.

## 14.12.2026 (вечер) — Этап 2 ROADMAP: ядро-каркас (без GO-PLAN, по решению владельца)

- internal/protocol: константы/коды ошибок/кадровый строгий разбор/оболочка
  (зеркало daemon/protocol.py + jsonrpc.py Python-эталона).
- internal/transport: unix-сокет (Linux) / TCP-loopback+токен (Windows),
  endpoint.json (атомарно), блокировка профиля (flock / LockFileEx).
- internal/kernel: реестр модулей с ленивой инициализацией и retry; шина
  событий (буфер, подписки, resync при переполнении).
- internal/storage: состояние с ревизией (атомарная запись), журнал JSONL.
- internal/daemon: реестр методов (core.hello/core.health/state.get),
  валидация параметров, сервер соединений, negotiate (API_INCOMPATIBLE),
  токен-сверка; CLI-команда serve.
- internal/client: SDK (endpoint.json → dial → Call/Hello).
- Интеграционные тесты (build-tag integration, 5 тестов); юнит-тесты всех
  пакетов. Все проверки зелёные (windows; linux build/vet — cross).
- Задачи R2-01…R2-08 — VERIFIED в tasks.tsv; R2-09/R2-10 — TODO.
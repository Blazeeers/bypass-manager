# NEXT — входная точка новой сессии (журнал по docs/GO-PLAN.md)

Дата: 14.12.2026. Ветка: Go-migration. HEAD: 62589c5.
Читать перед работой: этот файл, QWEN.md, docs/GO-PLAN.md (§1), docs/index.md.

## Текущая цель

Фаза A закрыта (A01–A06 VERIFIED). Следующая — фаза B (инструменты Go и CI):
B01 (Go-модуль и точки входа — каркас уже есть в go/, проверить по приёмке
B01), затем B02 (CI), B03 (devcheck), B04 (диагностика без секретов).

## Последние проверенные ID

A01 — VERIFIED 14.12.2026 (артефакты созданы, ссылки проверены).
A02 — VERIFIED 14.12.2026 (docs/baseline.md, отчёты в
artifacts/62589c5/windows/A02/).
A03 — VERIFIED 14.12.2026 (requirements.md + parity.tsv 356 строк, три
контура API сверены, все дочерние проходы закрыты).
A04 — VERIFIED 14.12.2026 (architecture.md, threat-model.md, ADR-016,
15 ADR обновлены под план).
A05 — VERIFIED 14.12.2026 (fixtures/legacy: 25 сценариев, детерминизм,
самтест подмены поля).
A06 — VERIFIED 14.12.2026 (docs/performance/baseline.md, 2 прогона).
Отложенные проверки: A01.3 — маршрут README в новом сеансе без истории чата;
A02 — повтор снимка; omarchy-сьют на Linux VM; xray-золотые (сеть — решение
владельца от 14.12.2026); A05 — корпус transfer/xrayconfig/secrets;
A06 — idle-замеры на VM.

## Незакоммиченные правки

Нет — фаза A закоммичена (см. git log). Состав коммита: новые docs/GO-PLAN.md,
docs/index.md, docs/baseline.md, docs/requirements.md, docs/architecture.md,
docs/threat-model.md, docs/performance/baseline.md, docs/progress/,
docs/go/adr/ADR-016-plugins.md, CONTRIBUTING.md, SECURITY.md, fixtures/legacy/;
изменены .gitignore, QWEN.md, docs/go/README.md, docs/go/adr/ADR-001..015,
go/README.md, go/contracts/parity.tsv.

## Открытые риски

- Race-детектор недоступен на рабочей машине Windows (нет gcc/cgo) — гонки
  только через CI на Linux (наследует прежний журнал).
- Системные испытания (фазы H, I01, K01) — только на одноразовых VM со
  снимками; на рабочей машине не запускать (GO-PLAN §1, правило 5).
- **Сьюты клиентов имеют системные побочные эффекты.** Инцидент 14.12.2026:
  прогон unittest-сьюта Tray на рабочей машине тронул системный прокси —
  у пользователя прервалось соединение (Discord). Правило: на рабочей
  машине запускать только ядро-сьют (офлайн, без системных эффектов);
  сьюты Tray/Omarchy — только на VM. Инцидент зафиксирован владельцем.
- Два журнала прогресса: docs/progress/ (действующий, по плану) и
  docs/go/progress/ (история прежней работы по ROADMAP, R2-xx).

## Сопоставление путей (план ↔ репозиторий)

- Пути кода из плана (cmd/, internal/, contracts/, fixtures/, sdk/,
  packaging/, tests/) — относительны каталога `go/` (модуль
  github.com/Blazeeers/bypass-manager/go; см. go/README.md).
- docs/GO-PLAN.md и docs/progress/ — корень репозитория (явно по §1 плана).
- Прочие пути документации из плана (docs/baseline.md, docs/requirements.md,
  docs/architecture.md, docs/threat-model.md) — уточнить в A02–A05 по
  фактическому составу Python-репозитория; существующие Go-документы —
  docs/go/ (BASELINE.md, ARCHITECTURE.md, adr/).

## Сопоставление прежнего журнала (R2-xx → карточки GO-PLAN)

| Прежняя задача | Карточка плана | Состояние каркаса |
|---|---|---|
| R2-01 internal/protocol | C01 | каркас есть; проверить по C01 (fuzz, дубли ключей, границы кадра) |
| R2-02 internal/transport | C02 | каркас есть (endpoint.json, блокировка профиля); C02 требует пооперационных реализаций Linux/Windows |
| R2-03 internal/kernel (реестр, события) | C04, D07 | каркас реестра есть; проверить по C04 |
| R2-04 internal/storage | D02 | каркас — файловое состояние с ревизией; D02 требует SQLite |
| R2-05 internal/daemon | G01, C03 | каркас есть (hello/health/state.get) |
| R2-06 internal/client | C03, G03 | каркас есть |
| R2-07 интеграционные тесты | C03 | есть (build-tag integration) |
| R2-08 CLI serve | C03 | cmd/bypass-ctl не создан |
| R2-09 events.subscribe | D07 | не начато |
| R2-10 методы API v1 | G01 | не начато |

Каркас не считается VERIFIED по карточкам плана, пока не пройдена приёмка
карточки (план §1, правило 5).

## Точная команда следующей проверки

A02: `git -C <репозиторий> rev-parse HEAD` и состояние дерева для ядра и
обоих клиентов; затем запуск старых офлайн-тестов в изолированном окружении.

## Файлы для чтения

docs/GO-PLAN.md (§1, фаза A), docs/index.md, QWEN.md, go/README.md,
docs/go/progress/NEXT.md (история).
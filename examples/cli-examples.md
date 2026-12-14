# Примеры использования CLI (карточка G04)

## 1. Запуск демона и проверка статуса

```bash
# Из каталога go/
# 1. Запустить демон в отдельном терминале (каталог профиля — временный):
go run ./cmd/bypass-manager serve -data-dir /tmp/bypass-profile

# 2. В другом терминале — статус сервера (hello + health):
go run ./cmd/bypass-ctl status -data-dir /tmp/bypass-profile
# stdout (JSON): {"hello": {...}, "health": {...}}
# код выхода 0 — успех; 1 — демон недоступен; 3 — несовместимость API.
```

## 2. Версия сборки (без сети и профиля)

```bash
go run ./cmd/bypass-manager version
# bypass-manager dev (unknown, api v1, go1.27.4, windows/amd64)
# локальная сборка без SHA → версия "dev", commit "unknown".
```

## 3. Проверка границ импортов (devcheck)

```bash
go run ./cmd/devcheck arch
# id=arch platform=... expected="нарушений границ нет" actual="рёбер проекта: N, нарушений: 0" result=pass
# при запрещённой связи (напр. domain → storage) — result=fail, ненулевой код.
```

## 4. Останов демона

```bash
# SIGINT/SIGTERM — демон останавливается (событие daemon.stopped в stderr),
# endpoint.json и блокировка профиля освобождаются.
```
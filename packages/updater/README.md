# bypass-manager-updater

Самостоятельный обновлятор `bypass-managerd`: транзакционная установка новых
версий ядра с откатом. Пакет не импортирует ядро `bypass_manager` и запускается
даже при отсутствующем или повреждённом каталоге действующего ядра.

## Жизненный цикл транзакции

```
checking → staging → draining → backed_up → switching → verifying → committed
```

Сбой после `draining` запускает откат `rolling_back → rolled_back`. Демон
координируется через `core.prepare_update` / `core.commit_update` /
`core.abort_update`; файлы подменяет обновлятор. Возврат к предыдущей версии
(сценарий A → B → A) выполняется откатом закоммиченной транзакции.

## Методы IPC

`updater.hello`, `updater.status`, `updater.check`, `updater.install`,
`updater.rollback`, `updater.policy.get`, `updater.policy.set`.

## Запуск

```sh
python -m bypass_manager_updater \
    --data-dir DIR --active-version X.Y.Z --releases-dir DIR \
    [--daemon-data-dir DIR]
```

`--daemon-data-dir` включает IPC-координацию с демоном; без него используется
заглушка (обновление без паузы соединения, например для тестов).

## Политика обновлений

Канал (`stable`/`beta`), диапазон совместимых версий и флаг автообновления
хранятся в `policy.json` каталога данных; меняются через `updater.policy.set`.

Требуется Python 3.10+. Зависимостей нет.
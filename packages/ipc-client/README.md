# bypass-manager-ipc-client

Самостоятельный клиент локального IPC API v1 демона `bypass-managerd`
(JSON-RPC 2.0). Пакет не импортирует ядро `bypass_manager`: он держит
собственную копию констант протокола и работает с демоном через локальный
транспорт (Unix-сокет на Linux, TCP-loopback на Windows).

## Возможности

- подключение по файлу эндпоинта `endpoint.json` каталога данных профиля;
- рукопожатие `core.hello` (согласование версии API и возможностей);
- запросы командного канала (`call`);
- подписка на события отдельным соединением канала событий;
- переподключение с растущей задержкой до 30 с при обрыве.

## Пример

```python
from bypass_manager_ipc import IpcClient

client = IpcClient("~/.local/share/bypass-manager/default")
client.connect()
snapshot = client.call("state.get")
print(snapshot["connection"])
client.close()
```

## Установка

```sh
pip install .
```

Требуется Python 3.10+. Зависимостей нет.

Протокол описан в `docs/IPC.md` корневого репозитория и в
`contracts/ipc/v1/` (схема методов — `registry.json`).
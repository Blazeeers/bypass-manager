# zapret: DPI-обход и автотюн

Каталог со скриптами обхода блокировок Discord/YouTube (zapret/nfqws) и
автоматического подбора стратегии под текущую сеть.

**Версии.** Скрипты версионно-осознанные: общий слой `zapret-env.sh`
автоматически выбирает **zapret2** (`/opt/zapret2`, ядро `nfqws2`,
`NFQWS2_OPT`/`NFQWS2_ENABLE`, `zapret2.service`, `blockcheck2.sh`) при его
наличии, иначе откатывается на zapret1 (`/opt/zapret`, `nfqws`). Переопределение
для тестов/ops: `ZAPRET_FORCE_VERSION=2|1`, `ZAPRET_DIR_OVERRIDE=<dir>`.

Полная документация — [../docs/zapret.md](../docs/zapret.md).

## Файлы

| Файл | Запуск | Назначение |
|---|---|---|
| `zapret-env.sh` | подключается | выбор версии zapret и общих путей/переменных |
| `zapret-autotune` | от root (сервис) | подбор/применение стратегии, кэш по сетям, откат на VPN |
| `zapret-autotune-install.sh` | `sudo bash` | установка сервиса, таймера, NM-хука |
| `zapret2-strategy.sh` | от root (сервис) | автоподбор рабочей стратегии штатным `blockcheck2.sh`, кэш по сети |
| `zapret2-strategy-install.sh` | `sudo bash` | установка юнитов таймера и NM-хука автоподбора |
| `zapret-blockcheck.sh` | `sudo bash` | глубокий перебор штатным `blockcheck(2).sh` |
| `zapret-setup.sh` | `sudo bash` | базовый конфиг zapret + исключение серверов omavpn |
| `zapret-hostlist.sh` | `sudo bash` | режим hostlist + списки Discord/YouTube |
| `zapret-strategy.sh` | `sudo bash` | ручное переключение/перебор пресетов |

## Системная установка

Для новой установки используйте только [zapret2](https://github.com/bol-van/zapret2).
[Мастер](../README.md#установка) проверяет официальный релиз и архив, но
не выполняет системную установку. Это отдельный шаг администратора через
доверенный пакетный источник. Если `zapret.service` активен или включён,
сначала вручную мигрируйте его настройки; не включайте оба юнита одновременно.
Совместимость скриптов ниже с zapret1 предназначена только для старых установок.

Автоподбор стратегии **zapret2** (blockcheck2 → `NFQWS2_OPT`, кэш по сети,
таймер + NM-хук) ставится сам из `zapret-setup.sh` для версии 2; отключается
через `ZAPRET2_STRATEGY_INSTALL=0` или запуском вручную:

```bash
sudo bash zapret2-strategy-install.sh
sudo zapret2-strategy rescan
sudo zapret2-strategy show
```

Управление:

```bash
sudo zapret-autotune run|rescan|tune-wan
zapret-autotune show
```

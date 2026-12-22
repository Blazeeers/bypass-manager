# Нагрузочный стенд автоматики — результаты

Сгенерировано: 2026-12-22T16:58:27+03:00 · Go: `go1.27.4` · ОС: `windows/amd64` · логических ядер: 16

Команда запуска (файл перезаписывается каждым прогоном):

```
go run -tags lab ./tools/lab/bench -variants E -scenarios lowrate -scale 1 -repeats 1 -warmup 0s -out C:\Users\EGOREG~1\AppData\Local\Temp\bm-e-lowrate.json -md C:\Users\EGOREG~1\AppData\Local\Temp\bm-e-lowrate.md
```

**Тракты (один и тот же генератор и приёмник, отдельные процессы):**

- **E** — §4 lowrate: реальная AdaptiveSession (PlanFlow, StarterClassifierConfig) + flowproxy, выход A (малый RTT, серверный лимитер 1МиБ/с→1024 Б/с→восстановление), выход B (RTT +60 мс, нормальная скорость), ручной режим, простой/малый поток и управляемые UDP-последовательности нумерованных пакетов

## Условия прогона

| Параметр | Значение |
|---|---|
| seed | 20261221 |
| scale | 1 |
| повторов на сценарий | 1 |
| прогрев перед каждым замером | 0 мс |
| сценариев | 1 |
| long включён | false |

## Сценарии: план и фактические длительности

| Сценарий | Нагрузка | План, с | Факт. длительность замера, с | Прогрев, с | Масштаб |
|---|---|---:|---:|---:|---:|
| lowrate | §4: выход A — малый RTT, 1 МиБ/с → 1024 Б/с (лимитер на сервере echo), выход B — RTT +60 мс, нормальная скорость; авто (следующая попытка через B), ручной A (маршрут сохранён + диагностика), простой/малый поток, восстановление, управляемые UDP-последовательности | 330 | 330.00 | 0.00 | 1 |

## Сводка по сценариям (медиана [min..max] по повторам)

### lowrate

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| E | 0.000 [0.000..0.000] | 0.00 [0.00..0.00] | 0 [0..0] | 0 [0..0] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0 [0..0] |

_Вариант E (lowrate): нули в строке E этой сводки — CPU/RSS/байты/латентности процесса стенда в режиме E не измеряются; метрики, временная шкала (Б/с, RTT/jitter мс, потери/sample) и проверки — в разделе «Вариант E: низкая скорость при хорошем ping (§4)»._

## Цена аналитики (C−B) и полная добавочная стоимость (C−A)

| Сценарий | C−B CPU, п.п. | C−A CPU, п.п. | C−B p50, мс | C−B p95, мс | C−B p99, мс | C−B RSS пик, МБ |
|---|---|---|---|---|---|---|
| lowrate | — | — | — | — | — | — |

## Вариант D: PlanFlow, пробы, TTFB резерва и освобождение ресурсов

_Нет данных: вариант D не запускался._

## Вариант E: низкая скорость при хорошем ping (§4)

Единая конфигурация: окна 5 с, 3 плохих окна подряд при подтверждённом спросе, минимум 30 с между переключениями, 3 хороших окна для восстановления (StarterClassifierConfig). Единицы: скорость — байт/с, RTT/jitter — мс, потери — доля 0..1 с размером выборки loss_sample.

### Временная шкала (loopback)

| Фаза | t, мс | Состояние direct | direct Б/с | proxy Б/с | RTT direct, мс | Jitter direct, мс | Loss direct / sample | Событие |
|---|---:|---|---:|---:|---:|---:|---|---|
| baseline | 2000 | idle | — | — | — | — | — |  |
| baseline | 4000 | idle | 0 | — | — | — | — |  |
| baseline | 6000 | idle | 0 | — | — | — | — |  |
| baseline | 8000 | warming | 1048400 | — | — | — | — |  |
| baseline | 10001 | warming | 1048400 | — | — | — | — |  |
| baseline | 12000 | warming | 1048400 | — | — | — | — |  |
| baseline | 14000 | warming | 1048400 | — | — | — | — |  |
| baseline | 16000 | warming | 1048400 | — | — | — | — |  |
| baseline | 18001 | warming | 1048400 | — | — | — | — |  |
| baseline | 20000 | warming | 1048400 | — | — | — | — |  |
| baseline | 22000 | warming | 1048400 | — | — | — | — |  |
| baseline | 24000 | warming | 1048400 | — | — | — | — |  |
| baseline | 26000 | warming | 1048400 | — | — | — | — |  |
| baseline | 28001 | warming | 1048400 | — | — | — | — |  |
| baseline | 30000 | warming | 1048400 | — | — | — | — |  |
| baseline | 32000 | warming | 1048400 | — | — | — | — |  |
| baseline | 34000 | warming | 1048400 | — | — | — | — |  |
| throttle | 36000 | warming | 1048400 | — | — | — | — |  |
| throttle | 38000 | suspect | 16494 | — | — | — | — |  |
| throttle | 40001 | suspect | 16494 | — | — | — | — |  |
| throttle | 42000 | suspect | 16494 | — | — | — | — |  |
| throttle | 44001 | suspect | 1024 | — | — | — | — |  |
| throttle | 46001 | suspect | 1024 | — | — | — | — |  |
| throttle | 48000 | degraded | 1024 | — | — | — | — |  |
| degraded | 48095 | degraded | 1024 | — | — | — | — | quality.degraded |
| throttle | 50000 | degraded | 1024 | — | — | — | — |  |
| attempt_after_degrade | 51282 | degraded | 1024 | — | — | — | — | attempt |
| throttle | 52000 | degraded | 1024 | — | — | — | — |  |
| throttle | 54000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 56001 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 58000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 60000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 62000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 64000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 66000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 68000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 70000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 72000 | degraded | 1024 | 0 | — | — | — |  |
| throttle | 74000 | degraded | 1024 | 0 | — | — | — |  |
| recovery | 76000 | degraded | 1024 | 0 | — | — | — |  |
| recovery | 78000 | degraded | 1024 | 0 | — | — | — |  |
| recovery | 80000 | degraded | 1024 | 0 | — | — | — |  |
| recovery | 82000 | degraded | 1024 | 0 | — | — | — |  |
| recovery | 84000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 86000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 88000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 90000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 92001 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 94000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 96000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 98000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 100000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 102000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 104000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 106000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 108000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 110001 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 112000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 114000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 116000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 118000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 120000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 122000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 124001 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 126000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 128000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 130000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 132000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 134000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 136000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 138001 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 140000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 142000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 144000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 146000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 148000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 150000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 152000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 154000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 156000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 158000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 160000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 162000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 164000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 166000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 168000 | degraded | 1048400 | 0 | — | — | — |  |
| recovery | 170001 | recovering | 1048400 | 0 | — | — | — |  |
| recovery | 172000 | recovering | 1048400 | 0 | — | — | — |  |
| recovery | 174000 | recovering | 1048400 | 0 | — | — | — |  |
| recovery | 176000 | recovering | 1048400 | 0 | — | — | — |  |
| recovery | 178000 | recovering | 1048400 | 0 | — | — | — |  |
| recovered | 178221 | healthy | 1048400 | 0 | — | — | — | quality.recovered |
| recovery | 180000 | healthy | 1048400 | 0 | — | — | — |  |
| attempt_after_recovery | 181339 | healthy | 1048400 | 0 | — | — | — | attempt |
| recovery | 182000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 184000 | healthy | 917350 | 0 | — | — | — |  |
| recovery | 186000 | healthy | 917350 | 0 | — | — | — |  |
| recovery | 188000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 190000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 192000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 194000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 196000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 198000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 200000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 202001 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 204000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 206000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 208000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 210000 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 212001 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 214001 | healthy | 1048400 | 0 | — | — | — |  |
| recovery | 216001 | healthy | 1048400 | 0 | — | — | — |  |

### Попытки новых потоков

| Фаза | Режим | Primary | Причина PlanFlow | Получено, байт | Скорость, Б/с | Длительность, мс |
|---|---|---|---|---:|---:|---:|
| after_degrade | auto | proxy | quality_degraded | 114272256 | 35855649 | 3187 |
| after_recovery | auto | direct | direct_confirmed | 1126912 | 361412 | 3118 |
| manual_degraded | manual | direct | default_path | 2048 | 656 | 3123 |

### Управляемые UDP-последовательности (нумерованные пакеты)

| Выход | Ответчик | RTT, мс | Jitter, мс | Потери | Sample (sent) | Получено | Переставлено | Дубли | Пакетов принято ответчиком | Отброшено политикой |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| proxy (A) | udpresp lossy | 0.00 | 16.94 | 0.2000 | 30 | 24 | 0 | 0 | 90 | 18 |
| alt-b (B) | udpresp clean | 0.00 | 0.09 | 0.0000 | 30 | 30 | 0 | 0 | 90 | 0 |

### Счётчики и решения

- фактическая стена прогона E: **321438 мс (321.4 с)** (wallMs); колонка «Факт. длительность замера» в таблице сценариев выше — EffectiveSec, плановая длительность 330 с, а не факт
- простой: probes=0 попыток=0 пропусков=0; запросов сравнения=0; ключей классификатора=0 ожидается; degraded-событий=0
- малый поток (2 КиБ/с): проба попыток=0; degraded=0; состояние direct=insufficient_data; скорость direct=2048 Б/с
- счётчики проб **только авто-этапа** (пассивный классификатор): лимит=10485760 байт, TCP=0 UDP=0, попыток=0 ok=0 fail=0 skip=0
- счётчики проб **UDP-этапа** (активные нумерованные серии через оба выхода): UDP=17100 байт / 342 пакетов, попыток=6 ok=6 fail=0 skip=0 (проверка «UDP: активные пробы в рамках бюджета»)
- решения PlanFlow по primary: direct=2, proxy=1; по причинам: direct_confirmed=1, insufficient_evidence=1, quality_degraded=1
- освобождение ресурсов: Released=true

### Проверки варианта E

| Проверка | Ожидание | Измерено | Итог |
|---|---|---|---|
| три плохих окна при подтверждённом спросе → degraded | slow_windows=3, window_goodput_bps≈1024, state=degraded | primary=proxy reason=quality_degraded state=degraded slow_windows=3 window_goodput_bps=1024 | да |
| событие API: шкала, Б/с, причины, кандидаты, timeline | goodput_unit=bytes/s, window_s=5, timeline>0, candidates>0, choice_reason, reject_reason | goodput_unit="bytes/s" window_s=5 timeline=6 candidates=2 choice="quality_degraded_switch_proxy" reject="" | да |
| авто: следующая попытка идёт через B | primary=proxy, reason=quality_degraded, скорость ≥ 256 КиБ/с | primary=proxy reason=quality_degraded bps=35855649 bytes=114272256 | да |
| восстановление: hold ≥120 с и три хороших окна → direct | quality.recovered, Plan=direct, задержка ≥120 с | recovered=true через 130.1 с, событие=true, state=healthy | да |
| после восстановления новая попытка идёт через A (direct) | primary=direct, reason≠quality_degraded, скорость ≥ 256 КиБ/с | primary=direct reason=direct_confirmed bps=361412 | да |
| выход A до ограничения: нормальная скорость | ≥ 64 КиБ/с | медиана 1048400 Б/с, последняя 1048400 Б/с (точек 16) | да |
| выход A после серверного ограничения: 1024 Б/с | 512..2048 Б/с | последняя 1024 Б/с (точек 20) | да |
| освобождение ресурсов после Close (авто) | Released=да | Released=true  | да |
| активные проверки в рамках бюджета (авто, пассивный классификатор) | байты проб ≤ лимита, попыток 0 | limit=10485760 tcp=0 udp=0 attempts=0 runs=0 | да |
| ручной режим: маршрут A сохраняется | state=degraded, Plan=direct, попытка direct и медленная (~1024 Б/с), без авто-переключения | state=degraded Plan=direct [direct] reason=default_path попытка primary=direct bps=656 blocked_by="select_path_off" action_required=0 | да |
| ручной режим: диагностика доступна (API-событие) | quality.degraded с blocked_by, Б/с, кандидатами, причинами и timeline | blocked_by="select_path_off" window_goodput_bps=1024 timeline=6 candidates=2 choice_reason=keep_direct reject_reason=select_path_off | да |
| ручной режим: освобождение ресурсов после Close | Released=да | Released=true  | да |
| простой: ноль активных проверок и постоянных загрузок | probes=0, qualityRequests=0, attempts=0, keys=0, degraded=0 | probes=0 qualityRequests=0 attempts=0 skipped=0 keys=0 degraded=0 | да |
| малый поток (2 КиБ/с, 32 с): не классифицируется как замедление | state≠degraded, degraded=0, Plan=direct, попыток проб 0 | state=insufficient_data degraded=0 Plan=direct [direct,proxy] reason=direct_confirmed bps=2048 attempts=0 | да |
| простой и малый поток: освобождение ресурсов после Close | Released=да | Released=true  | да |
| UDP: управляемая серия нумерованных пакетов через A (потери/задержки) | loss≈0.2, sample=30, RTT измерен (≥0 мс на loopback), jitter>0 мс; ответчик отбросил seq%5==0 | loss=0.200 sample=30 rtt=0.00 мс jitter=16.94 мс; ответчик received=90 dropped=18 | да |
| UDP: управляемая серия через B (чистый выход) | loss=0, sample=30, jitter B меньше jitter A, RTT B ≤ RTT A | loss=0.000 sample=30 rtt=0.00 мс jitter=0.09 мс; ответчик received=90 dropped=0 | да |
| UDP: quality.Rank выбрал выход B по потерям/jitter | primary=alt-b, reason=confirmed_goodput | primary=alt-b allowed=[alt-b,proxy] reason=confirmed_goodput | да |
| UDP: активные пробы в рамках бюджета, бюджет учтён | 0 < UDP-байты ≤ лимита, попыток>0, misses нет | limit=10485760 udpBytes=17100 udpPackets=342 attempts=6 ok=6 failed=0 | да |
| UDP: освобождение ресурсов после Close | Released=да | Released=true | да |

## Сырые повторы

### lowrate

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | E | 0.0000 | 0.00 | 0.00 | 0.00 | 0 / 0 | 0 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |

## Пассивная аналитика (вариант C)

| Сценарий | Повтор | Тиков | Снимков Flows() | Событий классификатора | suspect | degraded | recovered | insufficient_data | Ключей | Overflow | probes | cacheWrites | OnDemand переключений | Uplink/Downlink байт | Состояния | Goodput (окно 30 с), Б/с |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|---|---|
_Нет данных: вариант C не запускался._

## Проверка ориентиров (только по измеренному)

| Сценарий | Проверка | Ориентир | Измерено | Итог |
|---|---|---|---|---|
| lowrate | три плохих окна при подтверждённом спросе → degraded | slow_windows=3, window_goodput_bps≈1024, state=degraded | primary=proxy reason=quality_degraded state=degraded slow_windows=3 window_goodput_bps=1024 | да |
| lowrate | событие API: шкала, Б/с, причины, кандидаты, timeline | goodput_unit=bytes/s, window_s=5, timeline>0, candidates>0, choice_reason, reject_reason | goodput_unit="bytes/s" window_s=5 timeline=6 candidates=2 choice="quality_degraded_switch_proxy" reject="" | да |
| lowrate | авто: следующая попытка идёт через B | primary=proxy, reason=quality_degraded, скорость ≥ 256 КиБ/с | primary=proxy reason=quality_degraded bps=35855649 bytes=114272256 | да |
| lowrate | восстановление: hold ≥120 с и три хороших окна → direct | quality.recovered, Plan=direct, задержка ≥120 с | recovered=true через 130.1 с, событие=true, state=healthy | да |
| lowrate | после восстановления новая попытка идёт через A (direct) | primary=direct, reason≠quality_degraded, скорость ≥ 256 КиБ/с | primary=direct reason=direct_confirmed bps=361412 | да |
| lowrate | выход A до ограничения: нормальная скорость | ≥ 64 КиБ/с | медиана 1048400 Б/с, последняя 1048400 Б/с (точек 16) | да |
| lowrate | выход A после серверного ограничения: 1024 Б/с | 512..2048 Б/с | последняя 1024 Б/с (точек 20) | да |
| lowrate | освобождение ресурсов после Close (авто) | Released=да | Released=true  | да |
| lowrate | активные проверки в рамках бюджета (авто, пассивный классификатор) | байты проб ≤ лимита, попыток 0 | limit=10485760 tcp=0 udp=0 attempts=0 runs=0 | да |
| lowrate | ручной режим: маршрут A сохраняется | state=degraded, Plan=direct, попытка direct и медленная (~1024 Б/с), без авто-переключения | state=degraded Plan=direct [direct] reason=default_path попытка primary=direct bps=656 blocked_by="select_path_off" action_required=0 | да |
| lowrate | ручной режим: диагностика доступна (API-событие) | quality.degraded с blocked_by, Б/с, кандидатами, причинами и timeline | blocked_by="select_path_off" window_goodput_bps=1024 timeline=6 candidates=2 choice_reason=keep_direct reject_reason=select_path_off | да |
| lowrate | ручной режим: освобождение ресурсов после Close | Released=да | Released=true  | да |
| lowrate | простой: ноль активных проверок и постоянных загрузок | probes=0, qualityRequests=0, attempts=0, keys=0, degraded=0 | probes=0 qualityRequests=0 attempts=0 skipped=0 keys=0 degraded=0 | да |
| lowrate | малый поток (2 КиБ/с, 32 с): не классифицируется как замедление | state≠degraded, degraded=0, Plan=direct, попыток проб 0 | state=insufficient_data degraded=0 Plan=direct [direct,proxy] reason=direct_confirmed bps=2048 attempts=0 | да |
| lowrate | простой и малый поток: освобождение ресурсов после Close | Released=да | Released=true  | да |
| lowrate | UDP: управляемая серия нумерованных пакетов через A (потери/задержки) | loss≈0.2, sample=30, RTT измерен (≥0 мс на loopback), jitter>0 мс; ответчик отбросил seq%5==0 | loss=0.200 sample=30 rtt=0.00 мс jitter=16.94 мс; ответчик received=90 dropped=18 | да |
| lowrate | UDP: управляемая серия через B (чистый выход) | loss=0, sample=30, jitter B меньше jitter A, RTT B ≤ RTT A | loss=0.000 sample=30 rtt=0.00 мс jitter=0.09 мс; ответчик received=90 dropped=0 | да |
| lowrate | UDP: quality.Rank выбрал выход B по потерям/jitter | primary=alt-b, reason=confirmed_goodput | primary=alt-b allowed=[alt-b,proxy] reason=confirmed_goodput | да |
| lowrate | UDP: активные пробы в рамках бюджета, бюджет учтён | 0 < UDP-байты ≤ лимита, попыток>0, misses нет | limit=10485760 udpBytes=17100 udpPackets=342 attempts=6 ok=6 failed=0 | да |
| lowrate | UDP: освобождение ресурсов после Close | Released=да | Released=true | да |

## Ограничения и примечания

- Все числа в отчёте — измеренные значения; целевые цифры плана в результаты не подставляются.
- CPU = процессорное время измеряемого процесса (user+kernel, GetProcessTimes на Windows / getrusage на Linux) / время стены × 100% на одно логическое ядро. Для A измеряемый процесс — сам стенд без relay (нативный прямой путь), поэтому его CPU ≈ фон процесса.
- Генератор, echo-приёмник и локальная заглушка служебного SOCKS5-входа работают в отдельных процессах и в CPU/RSS измеряемого процесса не входят.
- RSS — рабочий набор процесса (GetProcessMemoryInfo на Windows, /proc/self/statm на Linux); heap — runtime.MemStats (HeapAlloc пик, HeapSys, Sys), goroutines — runtime.NumGoroutine (пик по выборке 100 мс).
- p50/p95/p99 — линейная интерполяция по резервуарной выборке (до 200 000 значений на поток; для throttle — отдельные выборки на фазу).
- Вариант E (сценарий lowrate, §4): loopback-стенд с двумя выходами. Выход A (прямой путь) — малый RTT и серверный лимитер echo на 1 МиБ/с, затем 1024 Б/с (фаза восстановления возвращает 1 МиБ/с); выход B (proxy) — задержка CONNECT +60 мс и нормальная скорость. Классификатор — реальный quality.Classifier с единой конфигурацией StarterClassifierConfig (окна 5 с, 3 плохих окна, min 30 с между переключениями, 3 хороших окна восстановления), PlanFlow — реальный AdaptiveSession. Проверяются авто-режим, ручной режим, простой/малый поток, восстановление и управляемые UDP-последовательности (udpresponder с известными номерами).
- Вариант E: это не реальные VPN-движки и не полевая сеть РФ; RTT выхода B и ограничение скорости выхода A эмулируются на серверных заглушках loopback.
- Прогрев в этом прогоне 0s (по умолчанию 10 с).
- Точность процессорного времени: на Windows учёт идёт квантами ≈15,6 мс, поэтому на самом коротком замере этого прогона (330.00 с) один квант = 0.00 п.п., и разница C−B на масштабированных коротких замерах шумная (видно по разбросу min..max в сырых повторах). На полных длительностях 30–120 с квант = 0,013–0,052 п.п.; для достоверной цены аналитики нужен полный прогон.
- Измерение задержек генератором использует QueryPerformanceCounter (монотонное время): time.Now() на этой машине имеет шаг ≈0,5 мс и для RTT долей миллисекунды не годится.
- Генератор эха использует полезную нагрузку с номером порции/датаграммы в первых 8 байтах и сверяет номера при приёме; для game измеряется RTT по номеру датаграммы и потери = отправлено − получено после паузы 500 мс.
- Сценарий throttle: лимитер стоит на приёмнике (эхо-процесс, глобальный token bucket: сначала 8 МиБ/с, затем 1024 байт/с). В A/B/C Decide фиксирован (один разрешённый выход), поэтому «B держит стабильный путь» как смена пути не моделируется: измеряется падение пропускной способности на всех трактах и фиксация degraded классификатором C (когда длительности хватает на 3 окна по 5 с после базы). В D лимитер включён на обоих приёмниках сценария, а Decide — реальный PlanFlow.
- Сценарий failover (только D): выход A (proxy) с фазовым лимитером target→client 1 МиБ/с → 8 КиБ/с; пассивный классификатор фиксирует деградацию, активные HTTPS-пробы сравнивают proxy и alt-b (независимый echoB), новые потоки переключаются на alt-b; TTFB резерва считается от решения PlanFlow до первого ответа через alt-b.
- Сценарий video: порции по 8 с с темпом 512 КиБ/с и паузы 2,5 с без записи; пауза распознаётся пассивно (тишина потока > 0,75 с снимает OnDemand). Полноценная проверка «пауза не деградация» требует длительности ≥ 10,5 с; при меньшем масштабе она помечена «н/п», а семантика классификатора дополнительно покрыта тестом с fake clock (`go test -tags lab ./tools/lab/bench`).
- Сценарий long включается флагом `-long` (по умолчанию выключен); при scale=1 это около 15 минут.
- Внешние процессы (echo, upstream-заглушка, генератор) не входят в CPU/RSS измеряемого процесса; их собственные накладные расходы не измеряются.
- CPU/RSS — показатели процесса стенда: на Windows CPU через GetProcessTimes, RSS через GetProcessMemoryInfo (psapi); на Linux — getrusage и /proc/self/statm; на прочих ОС CPU = 0 (заглушка), RSS = MemStats.Sys.
- Публичные сервисы не используются: только loopback 127.0.0.1.

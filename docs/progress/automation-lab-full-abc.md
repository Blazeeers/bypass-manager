# Нагрузочный стенд автоматики — результаты

Сгенерировано: 2026-12-22T10:24:33+03:00 · Go: `go1.27.4` · ОС: `windows/amd64` · логических ядер: 16

Команда запуска (файл перезаписывается каждым прогоном):

```
go run -tags lab ./tools/lab/bench -scale 1 -repeats 3 -warmup 10s -scenarios idle,browser,game,video,bulk,massConnect,throttle -out C:\Users\EGOREG~1\AppData\Local\Temp\opencode\bm-load-ABC.json -md C:\Users\EGOREG~1\AppData\Local\Temp\opencode\bm-load-ABC.md
```

**Тракты (один и тот же генератор и приёмник, отдельные процессы):**

- **A** — нативный прямой путь (TCP/UDP эхо), измеряемый процесс простаивает
- **B** — flowproxy.Server с фиксированным Decide (один разрешённый выход), без аналитики и проб
- **C** — B + пассивная аналитика: OnEvent, снимки Flows() по таймеру, quality.Tracker.OnBytesOnce/OnDemand/Tick, Classifier.Evaluate; активных проб нет

## Условия прогона

| Параметр | Значение |
|---|---|
| seed | 20261221 |
| scale | 1 |
| повторов на сценарий | 3 |
| прогрев перед каждым замером | 10000 мс |
| сценариев | 7 |
| long включён | false |

## Сценарии: план и фактические длительности

| Сценарий | Нагрузка | План, с | Факт. длительность замера, с | Прогрев, с | Масштаб |
|---|---|---:|---:|---:|---:|
| idle | 120 с без трафика после прогрева | 120 | 120.00 | 10.00 | 1 |
| browser | 20 TCP/с × 16 КиБ | 60 | 60.00 | 10.00 | 1 |
| game | 120 UDP/с × 256 байт | 60 | 60.00 | 10.00 | 1 |
| video | порции 8 с / пауза 2.5 с, 512 КиБ/с | 60 | 60.00 | 10.00 | 1 |
| bulk | 100 Мбит/с | 60 | 60.00 | 10.00 | 1 |
| massConnect | 200 новых TCP-соединений/с | 30 | 30.00 | 10.00 | 1 |
| throttle | 40 с × 8 МиБ/с, затем 60 с × 1024 байт/с (лимитер на приёмнике) | 100 | 100.00 | 10.00 | 1 |

## Сводка по сценариям (медиана [min..max] по повторам)

### idle

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.000 [0.000..0.742] | 11.30 [11.15..11.82] | 3 [3..3] | 0 [0..0] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0 [0..0] |
| B | 0.000 [0.000..0.000] | 12.79 [8.88..13.45] | 5 [5..5] | 0 [0..0] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0 [0..0] |
| C | 0.117 [0.026..0.703] | 12.27 [11.22..13.23] | 6 [6..6] | 0 [0..0] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0 [0..0] |

### browser

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.000 [0.000..0.000] | 13.45 [9.26..13.85] | 6 [6..6] | 327680 [327680..327680] | 0.558 [0.507..0.562] | 0.669 [0.661..0.680] | 0.744 [0.706..0.768] | 0 [0..0] |
| B | 0.651 [0.130..1.642] | 13.30 [12.85..14.33] | 8 [8..8] | 327680 [327680..327680] | 1.484 [1.471..1.557] | 1.852 [1.761..1.923] | 2.145 [1.962..2.235] | 0 [0..0] |
| C | 3.049 [2.996..4.638] | 13.42 [13.16..13.94] | 9 [9..9] | 327680 [327680..327680] | 1.457 [1.437..1.464] | 1.722 [1.722..1.796] | 1.941 [1.892..2.024] | 0 [0..0] |

### game

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.000 [0.000..0.026] | 14.40 [13.54..14.55] | 6 [6..6] | 30720 [30720..30720] | 0.057 [0.056..0.064] | 0.118 [0.117..0.141] | 0.146 [0.142..0.183] | 0 [0..0] |
| B | 2.453 [0.542..3.021] | 15.08 [14.96..15.31] | 13 [13..13] | 30720 [30720..30720] | 0.169 [0.168..0.182] | 0.299 [0.294..0.301] | 0.367 [0.366..0.369] | 0 [0..0] |
| C | 0.852 [0.155..1.756] | 15.07 [14.85..15.20] | 14 [14..14] | 30720 [30720..30720] | 0.174 [0.172..0.183] | 0.306 [0.301..0.323] | 0.373 [0.373..0.404] | 0 [0..0] |

### video

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.000 [0.000..0.000] | 13.70 [13.43..14.64] | 6 [6..6] | 420250 [419977..420523] | 0.080 [0.079..0.100] | 0.133 [0.131..0.151] | 0.157 [0.153..0.186] | 0 [0..0] |
| B | 0.026 [0.000..0.078] | 13.70 [13.59..14.64] | 11 [11..11] | 420250 [419703..420250] | 0.201 [0.201..0.210] | 0.289 [0.281..0.291] | 0.344 [0.329..0.356] | 0 [0..0] |
| C | 0.677 [0.000..3.593] | 13.66 [13.36..13.83] | 12 [12..12] | 420250 [420250..420250] | 0.209 [0.203..0.215] | 0.292 [0.282..0.299] | 0.342 [0.334..0.349] | 0 [0..0] |

### bulk

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.000 [0.000..0.026] | 12.16 [12.07..13.53] | 6 [6..6] | 12499900 [12499900..12499900] | 0.096 [0.091..0.121] | 0.172 [0.162..0.186] | 0.207 [0.204..0.230] | 0 [0..0] |
| B | 4.452 [4.348..4.452] | 12.16 [11.99..12.23] | 11 [11..11] | 12499900 [12499900..12499900] | 0.278 [0.267..0.279] | 0.373 [0.367..0.392] | 0.457 [0.449..0.510] | 0 [0..0] |
| C | 4.296 [3.853..4.660] | 11.98 [11.91..12.05] | 12 [12..12] | 12499900 [12499900..12499900] | 0.277 [0.270..0.304] | 0.381 [0.375..0.412] | 0.474 [0.463..0.542] | 0 [0..0] |

### massConnect

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.625 [0.000..0.833] | 16.60 [12.89..16.70] | 6 [6..6] | 12800 [12800..12800] | 0.336 [0.334..0.370] | 0.610 [0.608..0.618] | 0.674 [0.673..0.704] | 0 [0..0] |
| B | 16.764 [16.555..17.441] | 15.48 [14.39..16.36] | 11 [8..11] | 12800 [12800..12800] | 1.233 [1.220..1.340] | 1.535 [1.525..1.707] | 1.759 [1.734..1.960] | 0 [0..0] |
| C | 17.337 [16.557..17.754] | 16.11 [15.22..16.18] | 10 [9..10] | 12800 [12800..12800] | 1.237 [1.231..1.253] | 1.539 [1.539..1.540] | 1.762 [1.747..1.770] | 0 [0..0] |

### throttle

| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |
|---|---|---|---|---|---|---|---|---|
| A | 0.000 [0.000..0.016] | 56.17 [16.02..56.23] | 6 [6..6] | 3355730 [3354900..3355730] | 1.953 [1.952..1.960] | 2.054 [2.042..2.067] | 2.135 [2.100..2.169] | 0 [0..0] |
| B | 5.139 [2.546..10.138] | 55.45 [15.65..55.71] | 11 [11..11] | 3354962 [3354225..3355730] | 1.948 [1.947..1.949] | 2.088 [2.086..2.103] | 2.159 [2.150..2.199] | 0 [0..0] |
| C | 1.312 [0.375..8.404] | 56.01 [55.64..56.01] | 12 [12..12] | 3355607 [3354235..3355689] | 1.944 [1.940..1.946] | 2.086 [2.085..2.088] | 2.162 [2.154..2.173] | 0 [0..0] |

## Цена аналитики (C−B) и полная добавочная стоимость (C−A)

| Сценарий | C−B CPU, п.п. | C−A CPU, п.п. | C−B p50, мс | C−B p95, мс | C−B p99, мс | C−B RSS пик, МБ |
|---|---|---|---|---|---|---|
| idle | 0.1172 [0.0260..0.7031] | 0.1172 [-0.7161..0.7031] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0.000 [0.000..0.000] | 0.44 [-1.18..2.34] |
| browser | 2.3972 [1.3549..4.5078] | 3.0486 [2.9965..4.6381] | -0.033 [-0.094..-0.028] | -0.057 [-0.201..-0.039] | -0.121 [-0.294..-0.070] | 0.12 [-0.39..0.31] |
| game | -1.2653 [-2.2982..0.3099] | 0.8522 [0.1291..1.7560] | 0.004 [0.001..0.005] | 0.007 [0.007..0.022] | 0.005 [0.004..0.039] | -0.11 [-0.23..0.12] |
| video | 0.6509 [-0.0781..3.5927] | 0.6769 [0.0000..3.5927] | 0.002 [-0.001..0.014] | 0.003 [-0.009..0.017] | -0.010 [-0.014..0.021] | 0.07 [-1.28..0.12] |
| bulk | -0.1562 [-0.5988..0.3123] | 4.2960 [3.8273..4.6603] | 0.010 [-0.008..0.025] | 0.008 [-0.017..0.045] | 0.014 [-0.035..0.084] | -0.10 [-0.31..-0.01] |
| massConnect | 0.7814 [-0.8837..0.9901] | 16.5570 [16.5037..17.1294] | -0.001 [-0.088..0.018] | 0.005 [-0.168..0.014] | -0.012 [-0.198..0.036] | 0.70 [-0.25..0.84] |
| throttle | -4.7645 [-8.8259..5.8580] | 1.2966 [0.3749..8.4042] | -0.004 [-0.007..-0.004] | -0.003 [-0.015..-0.001] | -0.005 [-0.026..0.012] | 0.56 [0.30..39.99] |

### throttle — фазы (медиана по повторам)

Эхо-байты/с — сколько байт прошло через лимитер приёмника за фазу, делённое на длительность фазы (главный показатель темпа). recv Б/с — сколько байт генератор получил эхом обратно за фазу. goodput — оценка quality.Tracker.Goodput(окно 30 с) в C на конец измерения.

| Путь | Фаза 1 длит., мс | Ф1 эхо Б/с | Ф1 recv Б/с | Ф1 p50/p95/p99, мс | Фаза 2 длит., мс | Ф2 эхо Б/с | Ф2 recv Б/с | Ф2 p50/p95/p99, мс |
|---|---|---|---|---|---|---|---|---|
| A | 40000 | 8387789 | 8387789 | 1.95 / 2.05 / 2.13 | 60000 | 1024 | 1024 | 15999.89 / 16000.32 / 16000.42 |
| B | 40000 | 8385869 | 8385869 | 1.95 / 2.09 / 2.16 | 60000 | 1024 | 1024 | 15999.91 / 16000.33 / 16000.41 |
| C | 40000 | 8387482 | 8387482 | 1.94 / 2.09 / 2.16 | 60000 | 1024 | 1024 | 15999.91 / 16000.33 / 16000.46 |

## Вариант D: PlanFlow, пробы, TTFB резерва и освобождение ресурсов

_Нет данных: вариант D не запускался._

## Сырые повторы

### idle

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0000 | 11.82 | 11.82 | 1.10 | 3 / 3 | 0 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 1 | 2 | B | 0.0000 | 12.79 | 12.79 | 1.48 | 5 / 5 | 0 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 1 | 3 | C | 0.7031 | 13.23 | 11.59 | 1.87 | 6 / 6 | 0 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 2 | 1 | B | 0.0000 | 13.45 | 12.47 | 1.00 | 5 / 5 | 1 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 2 | 2 | C | 0.0260 | 12.27 | 11.14 | 1.09 | 6 / 6 | 1 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 2 | 3 | A | 0.7422 | 11.30 | 11.09 | 1.01 | 3 / 3 | 1 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 3 | 1 | C | 0.1172 | 11.22 | 11.22 | 1.09 | 6 / 6 | 1 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 3 | 2 | A | 0.0000 | 11.15 | 9.02 | 1.02 | 3 / 3 | 1 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |
| 3 | 3 | B | 0.0000 | 8.88 | 8.79 | 1.08 | 5 / 5 | 1 | 0 | 0.000 | 0.000 | 0.000 | 0 | 0 | 0 / 0 |

### browser

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0000 | 9.26 | 9.26 | 1.18 | 6 / 3 | 1 | 327680 | 0.562 | 0.680 | 0.768 | 1200 | 0 | 19660800 / 19660800 |
| 1 | 2 | B | 0.6514 | 12.85 | 12.09 | 2.78 | 8 / 5 | 4 | 327680 | 1.471 | 1.761 | 1.962 | 1200 | 0 | 19660800 / 19660800 |
| 1 | 3 | C | 3.0486 | 13.16 | 12.85 | 2.85 | 9 / 6 | 5 | 327680 | 1.437 | 1.722 | 1.892 | 1200 | 0 | 19660800 / 19660800 |
| 2 | 1 | B | 1.6416 | 13.30 | 12.68 | 2.87 | 8 / 5 | 4 | 327680 | 1.557 | 1.923 | 2.235 | 1200 | 0 | 19660800 / 19660800 |
| 2 | 2 | C | 2.9965 | 13.42 | 13.42 | 2.71 | 9 / 6 | 5 | 327680 | 1.464 | 1.722 | 1.941 | 1200 | 0 | 19660800 / 19660800 |
| 2 | 3 | A | 0.0000 | 13.45 | 13.45 | 2.57 | 6 / 3 | 0 | 327680 | 0.507 | 0.661 | 0.706 | 1200 | 0 | 19660800 / 19660800 |
| 3 | 1 | C | 4.6381 | 13.94 | 13.78 | 2.94 | 9 / 6 | 6 | 327680 | 1.457 | 1.796 | 2.024 | 1200 | 0 | 19660800 / 19660800 |
| 3 | 2 | A | 0.0000 | 13.85 | 13.85 | 1.66 | 6 / 3 | 0 | 327680 | 0.558 | 0.669 | 0.744 | 1200 | 0 | 19660800 / 19660800 |
| 3 | 3 | B | 0.1303 | 14.33 | 13.46 | 3.15 | 8 / 5 | 5 | 327680 | 1.484 | 1.852 | 2.145 | 1200 | 0 | 19660800 / 19660800 |

### game

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0000 | 13.54 | 13.48 | 1.59 | 6 / 3 | 0 | 30720 | 0.057 | 0.117 | 0.142 | 7200 | 0 | 1843200 / 1843200 |
| 1 | 2 | B | 3.0213 | 15.08 | 15.08 | 3.19 | 13 / 8 | 2 | 30720 | 0.169 | 0.301 | 0.366 | 7200 | 0 | 1843200 / 1843200 |
| 1 | 3 | C | 1.7560 | 14.85 | 14.62 | 3.10 | 14 / 9 | 2 | 30720 | 0.174 | 0.323 | 0.404 | 7200 | 0 | 1843200 / 1843200 |
| 2 | 1 | B | 0.5423 | 15.31 | 14.49 | 3.35 | 13 / 5 | 2 | 30720 | 0.182 | 0.294 | 0.369 | 7200 | 0 | 1843200 / 1843200 |
| 2 | 2 | C | 0.8522 | 15.20 | 14.40 | 3.06 | 14 / 6 | 2 | 30720 | 0.183 | 0.301 | 0.373 | 7200 | 0 | 1843200 / 1843200 |
| 2 | 3 | A | 0.0000 | 14.40 | 14.40 | 1.93 | 6 / 3 | 0 | 30720 | 0.056 | 0.118 | 0.146 | 7200 | 0 | 1843200 / 1843200 |
| 3 | 1 | C | 0.1549 | 15.07 | 14.53 | 3.10 | 14 / 9 | 2 | 30720 | 0.172 | 0.306 | 0.373 | 7200 | 0 | 1843200 / 1843200 |
| 3 | 2 | A | 0.0258 | 14.55 | 14.55 | 1.98 | 6 / 3 | 0 | 30720 | 0.064 | 0.141 | 0.183 | 7200 | 0 | 1843200 / 1843200 |
| 3 | 3 | B | 2.4532 | 14.96 | 14.96 | 3.20 | 13 / 8 | 1 | 30720 | 0.168 | 0.299 | 0.367 | 7200 | 0 | 1843200 / 1843200 |

### video

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0000 | 14.64 | 14.64 | 1.19 | 6 / 3 | 0 | 420250 | 0.080 | 0.133 | 0.157 | 1539 | 0 | 25214976 / 25214976 |
| 1 | 2 | B | 0.0260 | 14.64 | 13.23 | 1.64 | 11 / 5 | 1 | 420250 | 0.201 | 0.291 | 0.356 | 1539 | 0 | 25214976 / 25214976 |
| 1 | 3 | C | 0.6769 | 13.36 | 13.36 | 2.02 | 12 / 6 | 0 | 420250 | 0.203 | 0.282 | 0.342 | 1539 | 0 | 25214976 / 25214976 |
| 2 | 1 | B | 0.0781 | 13.70 | 13.70 | 1.31 | 11 / 5 | 0 | 419703 | 0.201 | 0.281 | 0.329 | 1537 | 0 | 25182208 / 25182208 |
| 2 | 2 | C | 0.0000 | 13.83 | 13.36 | 1.96 | 12 / 6 | 1 | 420250 | 0.215 | 0.299 | 0.349 | 1539 | 0 | 25214976 / 25214976 |
| 2 | 3 | A | 0.0000 | 13.43 | 13.43 | 1.74 | 6 / 3 | 0 | 419977 | 0.100 | 0.151 | 0.186 | 1538 | 0 | 25198592 / 25198592 |
| 3 | 1 | C | 3.5927 | 13.66 | 13.66 | 2.23 | 12 / 6 | 1 | 420250 | 0.209 | 0.292 | 0.334 | 1539 | 0 | 25214976 / 25214976 |
| 3 | 2 | A | 0.0000 | 13.70 | 13.70 | 1.95 | 6 / 3 | 0 | 420523 | 0.079 | 0.131 | 0.153 | 1540 | 0 | 25231360 / 25231360 |
| 3 | 3 | B | 0.0000 | 13.59 | 13.56 | 1.23 | 11 / 5 | 0 | 420250 | 0.210 | 0.289 | 0.344 | 1539 | 0 | 25214976 / 25214976 |

### bulk

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0260 | 13.53 | 12.22 | 1.57 | 6 / 3 | 1 | 12499900 | 0.091 | 0.162 | 0.204 | 11444 | 0 | 749993984 / 749993984 |
| 1 | 2 | B | 4.4522 | 12.16 | 11.85 | 1.53 | 11 / 5 | 0 | 12499900 | 0.267 | 0.392 | 0.510 | 11444 | 0 | 749993984 / 749993984 |
| 1 | 3 | C | 3.8534 | 12.05 | 12.05 | 2.10 | 12 / 6 | 1 | 12499900 | 0.277 | 0.375 | 0.474 | 11444 | 0 | 749993984 / 749993984 |
| 2 | 1 | B | 4.4521 | 11.99 | 11.86 | 1.95 | 11 / 5 | 0 | 12499900 | 0.279 | 0.367 | 0.457 | 11444 | 0 | 749993984 / 749993984 |
| 2 | 2 | C | 4.2960 | 11.98 | 11.98 | 2.37 | 12 / 6 | 1 | 12499900 | 0.304 | 0.412 | 0.542 | 11444 | 0 | 749993984 / 749993984 |
| 2 | 3 | A | 0.0000 | 12.07 | 11.66 | 2.01 | 6 / 3 | 1 | 12499900 | 0.121 | 0.186 | 0.230 | 11444 | 0 | 749993984 / 749993984 |
| 3 | 1 | C | 4.6603 | 11.91 | 11.91 | 2.06 | 12 / 6 | 0 | 12499900 | 0.270 | 0.381 | 0.463 | 11444 | 0 | 749993984 / 749993984 |
| 3 | 2 | A | 0.0000 | 12.16 | 12.16 | 2.39 | 6 / 3 | 1 | 12499900 | 0.096 | 0.172 | 0.207 | 11444 | 0 | 749993984 / 749993984 |
| 3 | 3 | B | 4.3480 | 12.23 | 12.23 | 1.52 | 11 / 5 | 0 | 12499900 | 0.278 | 0.373 | 0.449 | 11444 | 0 | 749993984 / 749993984 |

### massConnect

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0000 | 12.89 | 12.67 | 1.83 | 6 / 3 | 1 | 12800 | 0.370 | 0.608 | 0.674 | 6000 | 0 | 384000 / 384000 |
| 1 | 2 | B | 17.4406 | 14.39 | 14.17 | 3.31 | 11 / 5 | 13 | 12800 | 1.340 | 1.707 | 1.960 | 6000 | 0 | 384000 / 384000 |
| 1 | 3 | C | 16.5570 | 15.22 | 15.16 | 3.34 | 10 / 6 | 16 | 12800 | 1.253 | 1.539 | 1.762 | 6000 | 0 | 384000 / 384000 |
| 2 | 1 | B | 16.7641 | 15.48 | 15.48 | 3.31 | 8 / 5 | 13 | 12800 | 1.233 | 1.535 | 1.734 | 6000 | 0 | 384000 / 384000 |
| 2 | 2 | C | 17.7542 | 16.18 | 15.59 | 3.37 | 9 / 6 | 16 | 12800 | 1.231 | 1.540 | 1.770 | 6000 | 0 | 384000 / 384000 |
| 2 | 3 | A | 0.6248 | 16.70 | 16.70 | 2.07 | 6 / 3 | 0 | 12800 | 0.334 | 0.618 | 0.704 | 6000 | 0 | 384000 / 384000 |
| 3 | 1 | C | 17.3367 | 16.11 | 15.66 | 3.34 | 10 / 6 | 16 | 12800 | 1.237 | 1.539 | 1.747 | 6000 | 0 | 384000 / 384000 |
| 3 | 2 | A | 0.8330 | 16.60 | 16.60 | 3.06 | 6 / 3 | 0 | 12800 | 0.336 | 0.610 | 0.673 | 6000 | 0 | 384000 / 384000 |
| 3 | 3 | B | 16.5553 | 16.36 | 15.80 | 3.34 | 11 / 5 | 14 | 12800 | 1.220 | 1.525 | 1.759 | 6000 | 0 | 384000 / 384000 |

### throttle

| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | A | 0.0000 | 16.02 | 16.02 | 2.31 | 6 / 3 | 0 | 3355730 | 1.953 | 2.054 | 2.169 | 327648 | 0 | 335589376 / 335572992 |
| 1 | 2 | B | 5.1394 | 15.65 | 15.65 | 1.56 | 11 / 7 | 0 | 3354962 | 1.947 | 2.103 | 2.199 | 327573 | 0 | 335512576 / 335496192 |
| 1 | 3 | C | 0.3749 | 55.64 | 55.64 | 2.62 | 12 / 8 | 2 | 3355607 | 1.940 | 2.088 | 2.173 | 327636 | 0 | 335577088 / 335560704 |
| 2 | 1 | B | 10.1381 | 55.71 | 55.71 | 1.86 | 11 / 7 | 0 | 3355730 | 1.948 | 2.086 | 2.150 | 327648 | 0 | 335589376 / 335572992 |
| 2 | 2 | C | 1.3122 | 56.01 | 56.01 | 2.61 | 12 / 8 | 1 | 3354235 | 1.944 | 2.085 | 2.162 | 327502 | 0 | 335439872 / 335423488 |
| 2 | 3 | A | 0.0156 | 56.23 | 56.23 | 2.07 | 6 / 3 | 0 | 3355730 | 1.952 | 2.042 | 2.100 | 327648 | 0 | 335589376 / 335572992 |
| 3 | 1 | C | 8.4042 | 56.01 | 56.01 | 2.61 | 12 / 8 | 1 | 3355689 | 1.946 | 2.086 | 2.154 | 327644 | 0 | 335585280 / 335568896 |
| 3 | 2 | A | 0.0000 | 56.17 | 55.32 | 2.10 | 6 / 3 | 1 | 3354900 | 1.960 | 2.067 | 2.135 | 327567 | 0 | 335506432 / 335490048 |
| 3 | 3 | B | 2.5462 | 55.45 | 55.45 | 1.86 | 11 / 7 | 0 | 3354225 | 1.949 | 2.088 | 2.159 | 327502 | 0 | 335438848 / 335422464 |

## Пассивная аналитика (вариант C)

| Сценарий | Повтор | Тиков | Снимков Flows() | Событий классификатора | suspect | degraded | recovered | insufficient_data | Ключей | Overflow | probes | cacheWrites | OnDemand переключений | Uplink/Downlink байт | Состояния | Goodput (окно 30 с), Б/с |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|---|---|
| idle | 1 | 480 | 480 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 / 0 | — | — |
| idle | 2 | 481 | 481 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 / 0 | — | — |
| idle | 3 | 480 | 480 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 / 0 | — | — |
| browser | 1 | 240 | 240 | 8 | 0 | 0 | 0 | 8 | 4 | 0 | 0 | 0 | 0 | 19660800 / 19660800 | download/tcp/127.0.0.1:59682/direct=insufficient_data; download/tcp/127.0.0.1:59683/direct=insufficient_data; download/tcp/127.0.0.1:59684/direct=insufficient_data; download/tcp/127.0.0.1:59685/direct=insufficient_data; upload/tcp/127.0.0.1:59682/direct=insufficient_data; upload/tcp/127.0.0.1:59683/direct=insufficient_data; upload/tcp/127.0.0.1:59684/direct=insufficient_data; upload/tcp/127.0.0.1:59685/direct=insufficient_data | download/tcp/127.0.0.1:59682/direct=80282; download/tcp/127.0.0.1:59683/direct=80828; download/tcp/127.0.0.1:59684/direct=80828; download/tcp/127.0.0.1:59685/direct=80828; upload/tcp/127.0.0.1:59682/direct=80282; upload/tcp/127.0.0.1:59683/direct=80828; upload/tcp/127.0.0.1:59684/direct=80828; upload/tcp/127.0.0.1:59685/direct=80828 |
| browser | 2 | 240 | 240 | 8 | 0 | 0 | 0 | 8 | 4 | 0 | 0 | 0 | 0 | 19660800 / 19660800 | download/tcp/127.0.0.1:22126/direct=insufficient_data; download/tcp/127.0.0.1:22127/direct=insufficient_data; download/tcp/127.0.0.1:22128/direct=insufficient_data; download/tcp/127.0.0.1:22129/direct=insufficient_data; upload/tcp/127.0.0.1:22126/direct=insufficient_data; upload/tcp/127.0.0.1:22127/direct=insufficient_data; upload/tcp/127.0.0.1:22128/direct=insufficient_data; upload/tcp/127.0.0.1:22129/direct=insufficient_data | download/tcp/127.0.0.1:22126/direct=80282; download/tcp/127.0.0.1:22127/direct=80282; download/tcp/127.0.0.1:22128/direct=80828; download/tcp/127.0.0.1:22129/direct=80828; upload/tcp/127.0.0.1:22126/direct=80282; upload/tcp/127.0.0.1:22127/direct=80282; upload/tcp/127.0.0.1:22128/direct=80828; upload/tcp/127.0.0.1:22129/direct=80828 |
| browser | 3 | 240 | 240 | 8 | 0 | 0 | 0 | 8 | 4 | 0 | 0 | 0 | 0 | 19660800 / 19660800 | download/tcp/127.0.0.1:33537/direct=insufficient_data; download/tcp/127.0.0.1:33538/direct=insufficient_data; download/tcp/127.0.0.1:33539/direct=insufficient_data; download/tcp/127.0.0.1:33540/direct=insufficient_data; upload/tcp/127.0.0.1:33537/direct=insufficient_data; upload/tcp/127.0.0.1:33538/direct=insufficient_data; upload/tcp/127.0.0.1:33539/direct=insufficient_data; upload/tcp/127.0.0.1:33540/direct=insufficient_data | download/tcp/127.0.0.1:33537/direct=80282; download/tcp/127.0.0.1:33538/direct=80282; download/tcp/127.0.0.1:33539/direct=80282; download/tcp/127.0.0.1:33540/direct=80282; upload/tcp/127.0.0.1:33537/direct=80282; upload/tcp/127.0.0.1:33538/direct=80282; upload/tcp/127.0.0.1:33539/direct=80282; upload/tcp/127.0.0.1:33540/direct=80282 |
| game | 1 | 242 | 242 | 2 | 0 | 0 | 0 | 2 | 1 | 0 | 0 | 0 | 0 | 1843200 / 1843200 | download/udp/127.0.0.1:59189/direct=insufficient_data; upload/udp/127.0.0.1:59189/direct=insufficient_data | download/udp/127.0.0.1:59189/direct=29722; upload/udp/127.0.0.1:59189/direct=29722 |
| game | 2 | 242 | 242 | 2 | 0 | 0 | 0 | 2 | 1 | 0 | 0 | 0 | 0 | 1843200 / 1843200 | download/udp/127.0.0.1:59474/direct=insufficient_data; upload/udp/127.0.0.1:59474/direct=insufficient_data | download/udp/127.0.0.1:59474/direct=29978; upload/udp/127.0.0.1:59474/direct=29978 |
| game | 3 | 242 | 242 | 2 | 0 | 0 | 0 | 2 | 1 | 0 | 0 | 0 | 0 | 1843200 / 1843200 | download/udp/127.0.0.1:65509/direct=insufficient_data; upload/udp/127.0.0.1:65509/direct=insufficient_data | download/udp/127.0.0.1:65509/direct=29978; upload/udp/127.0.0.1:65509/direct=29978 |
| video | 1 | 240 | 240 | 0 | 0 | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 11 | 25214976 / 25214976 | download/tcp/127.0.0.1:65177/direct=warming; upload/tcp/127.0.0.1:65177/direct=warming | download/tcp/127.0.0.1:65177/direct=451145; upload/tcp/127.0.0.1:65177/direct=451145 |
| video | 2 | 240 | 240 | 6 | 0 | 0 | 0 | 6 | 1 | 0 | 0 | 0 | 11 | 25214976 / 25214976 | download/tcp/127.0.0.1:32642/direct=warming; upload/tcp/127.0.0.1:32642/direct=warming | download/tcp/127.0.0.1:32642/direct=435588; upload/tcp/127.0.0.1:32642/direct=435588 |
| video | 3 | 240 | 240 | 2 | 0 | 0 | 0 | 2 | 1 | 0 | 0 | 0 | 11 | 25214976 / 25214976 | download/tcp/127.0.0.1:17211/direct=insufficient_data; upload/tcp/127.0.0.1:17211/direct=insufficient_data | download/tcp/127.0.0.1:17211/direct=467854; upload/tcp/127.0.0.1:17211/direct=467854 |
| bulk | 1 | 240 | 240 | 0 | 0 | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 749993984 / 749993984 | download/tcp/127.0.0.1:33803/direct=healthy; upload/tcp/127.0.0.1:33803/direct=healthy | download/tcp/127.0.0.1:33803/direct=12405965; upload/tcp/127.0.0.1:33803/direct=12403780 |
| bulk | 2 | 240 | 240 | 0 | 0 | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 749993984 / 749993984 | download/tcp/127.0.0.1:18517/direct=healthy; upload/tcp/127.0.0.1:18517/direct=healthy | download/tcp/127.0.0.1:18517/direct=12403780; upload/tcp/127.0.0.1:18517/direct=12403780 |
| bulk | 3 | 240 | 240 | 0 | 0 | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 749993984 / 749993984 | download/tcp/127.0.0.1:43433/direct=healthy; upload/tcp/127.0.0.1:43433/direct=healthy | download/tcp/127.0.0.1:43433/direct=12510822; upload/tcp/127.0.0.1:43433/direct=12510822 |
| massConnect | 1 | 120 | 120 | 8 | 0 | 0 | 0 | 8 | 4 | 0 | 0 | 0 | 0 | 384000 / 384000 | download/tcp/127.0.0.1:48220/direct=insufficient_data; download/tcp/127.0.0.1:48221/direct=insufficient_data; download/tcp/127.0.0.1:48222/direct=insufficient_data; download/tcp/127.0.0.1:48223/direct=insufficient_data; upload/tcp/127.0.0.1:48220/direct=insufficient_data; upload/tcp/127.0.0.1:48221/direct=insufficient_data; upload/tcp/127.0.0.1:48222/direct=insufficient_data; upload/tcp/127.0.0.1:48223/direct=insufficient_data | download/tcp/127.0.0.1:48220/direct=3153; download/tcp/127.0.0.1:48221/direct=3153; download/tcp/127.0.0.1:48222/direct=3153; download/tcp/127.0.0.1:48223/direct=3155; upload/tcp/127.0.0.1:48220/direct=3153; upload/tcp/127.0.0.1:48221/direct=3153; upload/tcp/127.0.0.1:48222/direct=3153; upload/tcp/127.0.0.1:48223/direct=3155 |
| massConnect | 2 | 120 | 120 | 8 | 0 | 0 | 0 | 8 | 4 | 0 | 0 | 0 | 0 | 384000 / 384000 | download/tcp/127.0.0.1:27365/direct=insufficient_data; download/tcp/127.0.0.1:27366/direct=insufficient_data; download/tcp/127.0.0.1:27367/direct=insufficient_data; download/tcp/127.0.0.1:27368/direct=insufficient_data; upload/tcp/127.0.0.1:27365/direct=insufficient_data; upload/tcp/127.0.0.1:27366/direct=insufficient_data; upload/tcp/127.0.0.1:27367/direct=insufficient_data; upload/tcp/127.0.0.1:27368/direct=insufficient_data | download/tcp/127.0.0.1:27365/direct=3110; download/tcp/127.0.0.1:27366/direct=3110; download/tcp/127.0.0.1:27367/direct=3110; download/tcp/127.0.0.1:27368/direct=3113; upload/tcp/127.0.0.1:27365/direct=3110; upload/tcp/127.0.0.1:27366/direct=3110; upload/tcp/127.0.0.1:27367/direct=3110; upload/tcp/127.0.0.1:27368/direct=3113 |
| massConnect | 3 | 120 | 120 | 8 | 0 | 0 | 0 | 8 | 4 | 0 | 0 | 0 | 0 | 384000 / 384000 | download/tcp/127.0.0.1:34218/direct=insufficient_data; download/tcp/127.0.0.1:34219/direct=insufficient_data; download/tcp/127.0.0.1:34220/direct=insufficient_data; download/tcp/127.0.0.1:34221/direct=insufficient_data; upload/tcp/127.0.0.1:34218/direct=insufficient_data; upload/tcp/127.0.0.1:34219/direct=insufficient_data; upload/tcp/127.0.0.1:34220/direct=insufficient_data; upload/tcp/127.0.0.1:34221/direct=insufficient_data | download/tcp/127.0.0.1:34218/direct=3200; download/tcp/127.0.0.1:34219/direct=3200; download/tcp/127.0.0.1:34220/direct=3093; download/tcp/127.0.0.1:34221/direct=3095; upload/tcp/127.0.0.1:34218/direct=3200; upload/tcp/127.0.0.1:34219/direct=3200; upload/tcp/127.0.0.1:34220/direct=3093; upload/tcp/127.0.0.1:34221/direct=3095 |
| throttle | 1 | 400 | 400 | 4 | 2 | 2 | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 335576064 / 335560448 | download/tcp/127.0.0.1:43731/direct=degraded; upload/tcp/127.0.0.1:43731/direct=degraded | download/tcp/127.0.0.1:43731/direct=1007; upload/tcp/127.0.0.1:43731/direct=1024 |
| throttle | 2 | 400 | 400 | 4 | 2 | 2 | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 335438848 / 335423232 | download/tcp/127.0.0.1:46780/direct=degraded; upload/tcp/127.0.0.1:46780/direct=degraded | download/tcp/127.0.0.1:46780/direct=998; upload/tcp/127.0.0.1:46780/direct=1024 |
| throttle | 3 | 400 | 400 | 4 | 2 | 2 | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 335584256 / 335568640 | download/tcp/127.0.0.1:16980/direct=degraded; upload/tcp/127.0.0.1:16980/direct=degraded | download/tcp/127.0.0.1:16980/direct=1015; upload/tcp/127.0.0.1:16980/direct=1024 |

### Переходы классификатора (вариант C)

| Сценарий | Повтор | at, мс | kind | reason | направление | состояние | windowGoodput, Б/с | baseline, Б/с | drop | slowWindows | ключ |
|---|---:|---:|---|---|---|---|---:|---:|---:|---:|---|
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59682/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59682/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59683/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59683/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59684/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59684/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59685/direct |
| browser | 1 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:59685/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22126/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22126/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22127/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22127/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22128/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22128/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22129/direct |
| browser | 2 | 6534 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:22129/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33537/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33537/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33538/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33538/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33539/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33539/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | download | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33540/direct |
| browser | 3 | 6784 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 81920 | 0 | 0.00 | 0 | tcp/127.0.0.1:33540/direct |
| game | 1 | 4231 | insufficient_data | no_confirmed_demand | download | insufficient_data | 29696 | 0 | 0.00 | 0 | udp/127.0.0.1:59189/direct |
| game | 1 | 4231 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 29696 | 0 | 0.00 | 0 | udp/127.0.0.1:59189/direct |
| game | 2 | 6981 | insufficient_data | no_confirmed_demand | download | insufficient_data | 30720 | 0 | 0.00 | 0 | udp/127.0.0.1:59474/direct |
| game | 2 | 6981 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 30720 | 0 | 0.00 | 0 | udp/127.0.0.1:59474/direct |
| game | 3 | 4982 | insufficient_data | no_confirmed_demand | download | insufficient_data | 30720 | 0 | 0.00 | 0 | udp/127.0.0.1:65509/direct |
| game | 3 | 4982 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 30720 | 0 | 0.00 | 0 | udp/127.0.0.1:65509/direct |
| video | 2 | 11984 | insufficient_data | no_confirmed_demand | download | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:32642/direct |
| video | 2 | 11984 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:32642/direct |
| video | 2 | 31984 | insufficient_data | no_confirmed_demand | download | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:32642/direct |
| video | 2 | 31984 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:32642/direct |
| video | 2 | 51985 | insufficient_data | no_confirmed_demand | download | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:32642/direct |
| video | 2 | 51985 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:32642/direct |
| video | 3 | 51734 | insufficient_data | no_confirmed_demand | download | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:17211/direct |
| video | 3 | 51734 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 0 | 0 | 0.00 | 0 | tcp/127.0.0.1:17211/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48220/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48220/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48221/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48221/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48222/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48222/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48223/direct |
| massConnect | 1 | 8489 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:48223/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27365/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27365/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27366/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27366/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27367/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27367/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27368/direct |
| massConnect | 2 | 7990 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:27368/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:34218/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:34218/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:34219/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:34219/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3136 | 0 | 0.00 | 0 | tcp/127.0.0.1:34220/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3136 | 0 | 0.00 | 0 | tcp/127.0.0.1:34220/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | download | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:34221/direct |
| massConnect | 3 | 6239 | insufficient_data | no_confirmed_demand | upload | insufficient_data | 3200 | 0 | 0.00 | 0 | tcp/127.0.0.1:34221/direct |
| throttle | 1 | 42727 | suspect | speed_drop | download | suspect | 1024 | 8388608 | 1.00 | 1 | tcp/127.0.0.1:43731/direct |
| throttle | 1 | 42727 | suspect | speed_drop | upload | suspect | 1024 | 8388608 | 1.00 | 1 | tcp/127.0.0.1:43731/direct |
| throttle | 1 | 52727 | degraded | speed_drop | download | degraded | 1024 | 8388608 | 1.00 | 3 | tcp/127.0.0.1:43731/direct |
| throttle | 1 | 52727 | degraded | speed_drop | upload | degraded | 1024 | 8388608 | 1.00 | 3 | tcp/127.0.0.1:43731/direct |
| throttle | 2 | 41977 | suspect | speed_drop | download | suspect | 1024 | 8388608 | 1.00 | 1 | tcp/127.0.0.1:46780/direct |
| throttle | 2 | 41977 | suspect | speed_drop | upload | suspect | 1024 | 8388608 | 1.00 | 1 | tcp/127.0.0.1:46780/direct |
| throttle | 2 | 51977 | degraded | speed_drop | download | degraded | 1024 | 8388608 | 1.00 | 3 | tcp/127.0.0.1:46780/direct |
| throttle | 2 | 51977 | degraded | speed_drop | upload | degraded | 1024 | 8388608 | 1.00 | 3 | tcp/127.0.0.1:46780/direct |
| throttle | 3 | 41477 | suspect | speed_drop | download | suspect | 1024 | 8372224 | 1.00 | 1 | tcp/127.0.0.1:16980/direct |
| throttle | 3 | 41477 | suspect | speed_drop | upload | suspect | 1024 | 8388608 | 1.00 | 1 | tcp/127.0.0.1:16980/direct |
| throttle | 3 | 51478 | degraded | speed_drop | download | degraded | 1024 | 8372224 | 1.00 | 3 | tcp/127.0.0.1:16980/direct |
| throttle | 3 | 51478 | degraded | speed_drop | upload | degraded | 1024 | 8388608 | 1.00 | 3 | tcp/127.0.0.1:16980/direct |

## Проверка ориентиров (только по измеренному)

| Сценарий | Проверка | Ориентир | Измерено | Итог |
|---|---|---|---|---|
| idle | 0 проверок скорости (активных проб) | 0 | probes=0 (C) | да |
| idle | 0 записей состояния трекера/чистого кеша за простой | 0 | tracker keys=0, cacheWrites=0 (C) | да |
| idle | CPU C ≤ 0,1 п.п. (медиана повторов; max указан) | ≤ 0,1 | медиана 0.1172 [0.0260..0.7031] п.п. | нет |
| idle | CPU B ≤ 0,1 п.п. (медиана повторов) | ≤ 0,1 | медиана 0.0000 [0.0000..0.0000] п.п. | да |
| browser | Аналитика C−B ≤ 0,5 п.п. | ≤ 0,5 | медиана 2.3972 [1.3549..4.5078] п.п. | нет |
| browser | Ошибок нет | 0 | 0 | да |
| browser | Переключений пути нет | 0 | 0 | да |
| game | Задержка и потери измерены | N>0 | датаграмм отправлено ≥7200 за замер, потерь всего 0 | да |
| game | Аналитика C−B ≤ 0,5 п.п. | ≤ 0,5 | медиана -1.2653 [-2.2982..0.3099] п.п. | да |
| game | Потерь датаграмм нет | 0 | 0 | да |
| video | Пауза не даёт degraded (событий degraded в C) | 0 | 0 | да |
| video | Аналитика C−B ≤ 0,5 п.п. | ≤ 0,5 | медиана 0.6509 [-0.0781..3.5927] п.п. | нет |
| bulk | Числовой ориентир не задан — сравнение goodput/CPU/хвостов A/B/C | — | медиана goodput A=12499900 B=12499900 C=12499900 Б/с; C−B=-0.1562 п.п. | н/п |
| massConnect | Диагностика C−B ≤ 2 п.п. | ≤ 2 | медиана 0.7814 [-0.8837..0.9901] п.п. | да |
| massConnect | Ошибок соединений нет | 0 | 0 | да |
| massConnect | Очереди ограничены: активных потоков не больше MaxTCP | ≤ 512 | пик 1 | да |
| massConnect | Память/горутины ограничены (пик горутин C) | ≤ 4096 | пик медиана 10 [9..10] | да |
| throttle | Лимитер приёмника: фаза 2 (1024 Б/с) медленнее фазы 1 (8 МиБ/с) — эхо-байты/с | падение > 10× | A: 8387789 → 1024 Б/с; B: 8385869 → 1024 Б/с | да |
| throttle | C: классификатор зафиксировал degraded | ≥ 1 событие | degraded=6, suspect=6 | да |
| throttle | B держит стабильный путь при падении A (смена пути) | смена пути | н/п: Decide фиксирован (один разрешённый выход), альтернативного пути в стенде нет; измерено только падение пропускной способности | н/п |

## Ограничения и примечания

- Все числа в отчёте — измеренные значения; целевые цифры плана в результаты не подставляются.
- CPU = процессорное время измеряемого процесса (user+kernel, GetProcessTimes на Windows / getrusage на Linux) / время стены × 100% на одно логическое ядро. Для A измеряемый процесс — сам стенд без relay (нативный прямой путь), поэтому его CPU ≈ фон процесса.
- Генератор, echo-приёмник и локальная заглушка служебного SOCKS5-входа работают в отдельных процессах и в CPU/RSS измеряемого процесса не входят.
- RSS — рабочий набор процесса (GetProcessMemoryInfo на Windows, /proc/self/statm на Linux); heap — runtime.MemStats (HeapAlloc пик, HeapSys, Sys), goroutines — runtime.NumGoroutine (пик по выборке 100 мс).
- p50/p95/p99 — линейная интерполяция по резервуарной выборке (до 200 000 значений на поток; для throttle — отдельные выборки на фазу).
- Переключений пути (switches) в стенде нет: Decide фиксирован и возвращает один разрешённый выход. Для C счётчики probes=0 и cacheWrites=0 — активных проб и кеша в стенде нет по построению.
- Точность процессорного времени: на Windows учёт идёт квантами ≈15,6 мс, поэтому на самом коротком замере этого прогона (30.00 с) один квант = 0.05 п.п., и разница C−B на масштабированных коротких замерах шумная (видно по разбросу min..max в сырых повторах). На полных длительностях 30–120 с квант = 0,013–0,052 п.п.; для достоверной цены аналитики нужен полный прогон.
- Измерение задержек генератором использует QueryPerformanceCounter (монотонное время): time.Now() на этой машине имеет шаг ≈0,5 мс и для RTT долей миллисекунды не годится.
- massConnect: остывание перед замером (вариант C, повтор 1): TIME_WAIT-портов 32163 → 19298, ждали 87.3 с
- massConnect: остывание перед замером (вариант B, повтор 2): TIME_WAIT-портов 24153 → 19574, ждали 86.6 с
- massConnect: остывание перед замером (вариант C, повтор 2): TIME_WAIT-портов 24152 → 18830, ждали 88.7 с
- massConnect: остывание перед замером (вариант A, повтор 2): TIME_WAIT-портов 24143 → 19933, ждали 86.6 с
- massConnect: остывание перед замером (вариант A, повтор 3): TIME_WAIT-портов 32156 → 19228, ждали 87.4 с
- Генератор эха использует полезную нагрузку с номером порции/датаграммы в первых 8 байтах и сверяет номера при приёме; для game измеряется RTT по номеру датаграммы и потери = отправлено − получено после паузы 500 мс.
- Сценарий throttle: лимитер стоит на приёмнике (эхо-процесс, глобальный token bucket: сначала 8 МиБ/с, затем 1024 байт/с). В A/B/C Decide фиксирован (один разрешённый выход), поэтому «B держит стабильный путь» как смена пути не моделируется: измеряется падение пропускной способности на всех трактах и фиксация degraded классификатором C (когда длительности хватает на 3 окна по 5 с после базы). В D лимитер включён на обоих приёмниках сценария, а Decide — реальный PlanFlow.
- Сценарий failover (только D): выход A (proxy) с фазовым лимитером target→client 1 МиБ/с → 8 КиБ/с; пассивный классификатор фиксирует деградацию, активные HTTPS-пробы сравнивают proxy и alt-b (независимый echoB), новые потоки переключаются на alt-b; TTFB резерва считается от решения PlanFlow до первого ответа через alt-b.
- massConnect: перед каждым замером стенд ждёт снижения числа локальных портов в TIME_WAIT ниже 20000 (Windows: TcpTimedWaitDelay 120 с, динамический диапазон 55 535, ~24 тыс. портов на замер D из 8000 потоков; Linux: /proc/net/tcp(6)) — иначе исчерпываются эфемерные порты и WSAEADDRINUSE; ожидание не входит в замер.
- Сценарий video: порции по 8 с с темпом 512 КиБ/с и паузы 2,5 с без записи; пауза распознаётся пассивно (тишина потока > 0,75 с снимает OnDemand). Полноценная проверка «пауза не деградация» требует длительности ≥ 10,5 с; при меньшем масштабе она помечена «н/п», а семантика классификатора дополнительно покрыта тестом с fake clock (`go test -tags lab ./tools/lab/bench`).
- Сценарий long включается флагом `-long` (по умолчанию выключен); при scale=1 это около 15 минут.
- Внешние процессы (echo, upstream-заглушка, генератор) не входят в CPU/RSS измеряемого процесса; их собственные накладные расходы не измеряются.
- CPU/RSS — показатели процесса стенда: на Windows CPU через GetProcessTimes, RSS через GetProcessMemoryInfo (psapi); на Linux — getrusage и /proc/self/statm; на прочих ОС CPU = 0 (заглушка), RSS = MemStats.Sys.
- Публичные сервисы не используются: только loopback 127.0.0.1.

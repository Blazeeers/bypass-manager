"""История состояния: лимиты, окно, дедуп, сводка, переживание рестарта."""

from __future__ import annotations

import json
import time

from omavpn_core import activity, history, paths, state as state_mod

NOW = 1_800_000_000.0


def _snapshot(
    *,
    level: str = "ok",
    checked: float | None = None,
    vpn_state: str = "on",
    node: tuple[int, str] = (1, "de"),
    items: dict[str, str] | None = None,
) -> dict:
    snapshot = state_mod.initial_state()
    snapshot["health"] = {
        "checked": NOW if checked is None else checked,
        "stale": False,
        "level": level,
        "verdict": level,
        "items": [
            {"id": key, "state": value} for key, value in (items or {"vpn": level}).items()
        ],
    }
    snapshot["vpn"]["state"] = vpn_state
    snapshot["vpn"]["node_index"], snapshot["vpn"]["node_name"] = node
    return snapshot


def test_append_writes_history_file_not_state(sandbox):
    snapshot = _snapshot()

    assert history.append(snapshot, now=NOW) is True
    assert paths.history_path().exists()
    assert not paths.state_path().exists()  # state.json пишет только агент
    rows = history.rows(now=NOW)
    assert len(rows) == 1
    assert rows[0]["level"] == "ok"
    assert rows[0]["vpn"] == "on"
    assert rows[0]["node"] == "1:de"
    assert rows[0]["items"] == {"vpn": "ok"}


def test_append_updates_history_summary_in_state(sandbox):
    snapshot = _snapshot()

    history.append(snapshot, now=NOW)

    summary = snapshot["history_summary"]
    assert summary["checks"] == 1
    assert summary["uptime"] == 100
    assert summary["failures"] == 0
    assert summary["window"] == 24.0
    # В state.json сводка не уехала — файла нет вовсе.
    assert not paths.state_path().exists()


def test_duplicate_signature_is_not_written(sandbox):
    first = _snapshot()

    assert history.append(first, now=NOW) is True
    second = _snapshot(checked=NOW + 60)
    assert history.append(second, now=NOW + 60) is False

    rows = history.rows(now=NOW + 60)
    assert len(rows) == 1
    assert rows[0]["at"] == NOW  # метка не переписана


def test_changed_state_appends_new_row(sandbox):
    assert history.append(_snapshot(), now=NOW) is True
    assert history.append(_snapshot(level="down", vpn_state="off"), now=NOW + 600) is True

    rows = history.rows(now=NOW + 600)
    assert [row["level"] for row in rows] == ["ok", "down"]


def test_rows_filter_window(sandbox):
    assert history.append(_snapshot(level="down"), now=NOW - 30 * 3600) is True
    assert history.append(_snapshot(level="ok"), now=NOW - 3600) is True

    assert len(history.rows(48, now=NOW)) == 2
    recent = history.rows(2, now=NOW)
    assert len(recent) == 1
    assert recent[0]["level"] == "ok"


def test_append_trims_rows_older_than_max_age(sandbox):
    assert history.append(_snapshot(level="down"), now=NOW - 49 * 3600) is True

    assert history.append(_snapshot(level="ok"), now=NOW) is True

    rows = history.rows(history.MAX_AGE_HOURS, now=NOW)
    assert len(rows) == 1
    assert rows[0]["level"] == "ok"


def test_append_keeps_at_most_max_rows(sandbox):
    for index in range(history.MAX_ROWS + 5):
        snapshot = _snapshot(node=(index, f"node-{index}"))
        history.append(snapshot, now=NOW + index)

    rows = history.rows(history.MAX_AGE_HOURS, now=NOW + history.MAX_ROWS + 5)
    assert len(rows) == history.MAX_ROWS
    stored = json.loads(paths.history_path().read_text(encoding="utf-8"))
    assert len(stored["rows"]) == history.MAX_ROWS
    assert rows[-1]["node"] == f"{history.MAX_ROWS + 4}:node-{history.MAX_ROWS + 4}"


def test_summary_counts_failures_switches_and_heals():
    rows = [
        {"at": NOW - 500, "level": "ok", "vpn": "on", "node": "1:de"},
        {"at": NOW - 400, "level": "down", "vpn": "on", "node": "1:de"},
        {"at": NOW - 300, "level": "down", "vpn": "on", "node": "1:de"},
        {"at": NOW - 200, "level": "ok", "vpn": "on", "node": "2:nl"},
        {"at": NOW - 100, "level": "down", "vpn": "off", "node": "2:nl"},
    ]
    activity = [
        {"ts": NOW - 250, "kind": "heal", "text": "перезапустил sing-box"},
        {"ts": NOW - 150, "kind": "guard", "text": "tg-ws-proxy упал — перезапустил"},
        {"ts": NOW - 50, "kind": "update", "text": "проверены обновления"},
        {"ts": NOW - 25 * 3600, "kind": "heal", "text": "старое лечение вне окна"},
    ]

    summary = history.summary(rows=rows, activity=activity, hours=24, now=NOW)

    assert summary["checks"] == 5
    assert summary["uptime"] == 40  # 2 ok из 5 оценённых
    assert summary["failures"] == 2  # ok→down и ok→down после восстановления
    assert summary["switches"] == 1  # 1:de → 2:nl при работающем VPN
    assert summary["heals"] == 2
    assert summary["window"] == 24.0
    assert summary["since"] == NOW - 500
    assert summary["last_at"] == NOW - 100


def test_summary_without_rows_is_empty(sandbox):
    summary = history.summary(now=NOW)

    assert summary["checks"] == 0
    assert summary["uptime"] is None
    assert summary["failures"] == 0


def test_summary_seeds_first_transition_from_before_window():
    rows = [
        {"at": NOW - 86401, "level": "ok", "vpn": "on", "node": "A"},
        {"at": NOW - 86399, "level": "down", "vpn": "on", "node": "B"},
    ]

    summary = history.summary(rows=rows, hours=24, now=NOW)

    # Внутри окна одна проверка, но оба перехода — сбой и смена узла — уже
    # произошли после границы; строка до окна задаёт только исходное состояние.
    assert summary["checks"] == 1
    assert summary["bad"] == 1
    assert summary["failures"] == 1
    assert summary["switches"] == 1


def test_summary_does_not_count_switch_from_disabled_seed():
    rows = [
        {"at": NOW - 86401, "level": "ok", "vpn": "off", "node": "A"},
        {"at": NOW - 86399, "level": "ok", "vpn": "on", "node": "B"},
    ]

    summary = history.summary(rows=rows, hours=24, now=NOW)

    assert summary["failures"] == 0
    assert summary["switches"] == 0


def test_history_survives_agent_restart(sandbox):
    # Две ok-записи различаются узлом — подпись разная, дедуп их не схлопнет.
    rows_src = [
        (0, "ok", (1, "de")),
        (1, "ok", (2, "nl")),
        (2, "down", (2, "nl")),
    ]
    for offset, level, node in rows_src:
        history.append(_snapshot(level=level, node=node, checked=NOW + offset), now=NOW + offset)

    # «Рестарт»: читаем заново с диска, без общего кэша в памяти.
    stored = history.rows(24, now=NOW + 10)
    assert len(stored) == 3
    first = history.summary(rows=stored, now=NOW + 10)

    again = history.summary(rows=history.rows(24, now=NOW + 20), now=NOW + 20)
    assert again["checks"] == first["checks"]
    assert again["uptime"] == first["uptime"] == 67
    assert again["failures"] == 1


def test_corrupt_history_is_empty_and_recoverable(sandbox):
    paths.history_path().parent.mkdir(parents=True, exist_ok=True)
    paths.history_path().write_text("{oops", encoding="utf-8")

    assert history.rows(now=NOW) == []
    assert history.summary(now=NOW)["checks"] == 0

    assert history.append(_snapshot(), now=NOW) is True
    assert len(history.rows(now=NOW)) == 1


def test_append_ignores_garbage_state(sandbox):
    assert history.append(None, now=NOW) is False  # type: ignore[arg-type]
    assert history.append([], now=NOW) is False  # type: ignore[arg-type]
    assert history.rows(now=NOW) == []


def test_151_healthy_reports_keep_daily_uptime_without_transition_rows(sandbox):
    for index in range(151):
        instant = NOW - (150 - index) * 600
        snapshot = _snapshot(checked=instant)
        history.append(snapshot, now=instant)

    daily = history.summary(now=NOW)
    assert history.rows(now=NOW) == [], "steady health must not invent transitions"
    assert daily["checks"] == 145  # both endpoints of the 24-hour window
    assert daily["uptime"] == 100
    assert snapshot["history_summary"] == daily


def test_only_distinct_fresh_checks_contribute_to_uptime(sandbox):
    history.append(_snapshot(checked=NOW - 60), now=NOW - 60)
    history.append(_snapshot(checked=NOW - 60, node=(2, "nl")), now=NOW - 50)
    stale = _snapshot(checked=NOW - 40)
    stale["health"]["stale"] = True
    history.append(stale, now=NOW - 40)
    history.append(_snapshot(checked=NOW + 1), now=NOW)
    history.append(_snapshot(checked=NOW, level="down"), now=NOW)

    summary = history.summary(now=NOW)
    assert (summary["checks"], summary["uptime"]) == (2, 50)


def test_daily_window_expires_recorded_checks(sandbox):
    history.append(_snapshot(), now=NOW)
    summary = history.summary(now=NOW + 25 * 3600)
    assert (summary["checks"], summary["uptime"]) == (0, None)


def test_window_clamps_to_max_age_and_keeps_default_for_bad_input(sandbox):
    """hours > срока хранения — 48 (фактическое окно), ≤0/None/строка — 24."""
    history.append(_snapshot(), now=NOW)
    assert history.summary(hours=168, now=NOW)["window"] == history.MAX_AGE_HOURS
    report = history.report(hours=168, now=NOW)
    assert report["summary"]["window"] == history.MAX_AGE_HOURS
    assert report["history_summary"]["window"] == history.DEFAULT_WINDOW_HOURS
    for bad in (0, -5, None, "abc"):
        assert history.summary(hours=bad, now=NOW)["window"] == history.DEFAULT_WINDOW_HOURS


def test_legacy_observations_survive_conversion_and_age_out(sandbox):
    rows = [
        {"at": NOW - 25 * 3600, "level": "down"},
        {"at": NOW - 60, "level": "ok"},
    ]
    path = paths.history_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(rows))
    summary = history.summary(now=NOW)
    assert (summary["checks"], summary["uptime"]) == (1, 100)
    history.append(_snapshot(level="down"), now=NOW)
    summary = history.summary(now=NOW)
    assert (summary["checks"], summary["uptime"]) == (2, 50)
    summary = history.summary(now=NOW + 24 * 3600)
    assert (summary["checks"], summary["uptime"]) == (1, 0)


def test_real_check_replaces_same_timestamp_legacy_observation(sandbox):
    path = paths.history_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps([{"at": NOW - 60, "level": "down"}]))
    for delay in (0, 1):
        history.append(_snapshot(checked=NOW - 60), now=NOW + delay)
    summary = history.summary(now=NOW + 1)
    assert (summary["checks"], summary["uptime"]) == (1, 100)


def test_daily_summary_keeps_heal_older_than_panel_feed(sandbox):
    moment = time.time()
    old = moment - 3 * 3600
    guard_dir = paths.state_dir().parent / "omavpn-guard"
    guard_dir.mkdir(parents=True, exist_ok=True)
    stamp = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(old))
    (guard_dir / "guard.log").write_text(
        f"{stamp} перезапустил sing-box\n", encoding="utf-8"
    )

    # Как в state.json: короткая лента панели уже выбросила запись старше 2 ч.
    short_feed = activity.merge_entries(
        [{"ts": int(old), "kind": "heal", "text": "перезапустил sing-box"}],
        [],
        now=moment,
    )
    assert short_feed == []

    report = history.report(activity=short_feed, hours=24, now=moment)
    assert report["history_summary"]["heals"] == 1
    assert history.summary(activity=short_feed, hours=24, now=moment)["heals"] == 1


def _write_guard_log(root, lines: list[str]) -> None:
    guard_dir = paths.state_dir(root).parent / "omavpn-guard"
    guard_dir.mkdir(parents=True, exist_ok=True)
    (guard_dir / "guard.log").write_text("\n".join(lines) + "\n", encoding="utf-8")


def test_report_uses_explicit_root_instead_of_env(sandbox):
    moment = time.time()
    root_a = sandbox / "root-a"
    _write_guard_log(
        root_a,
        [
            time.strftime(
                "%Y-%m-%d %H:%M:%S", time.localtime(moment - 3 * 3600)
            )
            + " перезапустил sing-box"
        ],
    )

    assert history.summary(root=root_a, hours=24, now=moment)["heals"] == 1
    report = history.report(root=root_a, hours=24, now=moment)
    assert report["history_summary"]["heals"] == 1

    # Песочница (OMAVPN_ROOT) пуста — чужое восстановление ей не приписывается.
    assert history.summary(hours=24, now=moment)["heals"] == 0
    assert history.report(hours=24, now=moment)["history_summary"]["heals"] == 0


def test_daily_summary_reads_past_four_hundred_newer_lines(sandbox):
    moment = time.time()
    old = moment - 3 * 3600
    lines = [
        time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(old))
        + " перезапустил sing-box"
    ]
    for index in range(400):
        stamp = time.strftime(
            "%Y-%m-%d %H:%M:%S", time.localtime(moment - 2 * 3600 + index)
        )
        lines.append(f"{stamp} обычная проверка {index}")
    _write_guard_log(sandbox, lines)

    report = history.report(hours=24, now=moment)

    assert report["history_summary"]["heals"] == 1


def test_daily_summary_keeps_heal_after_guard_log_rotation(sandbox):
    moment = time.time()
    old = moment - 3 * 3600
    snapshot = _snapshot()
    snapshot["activity"] = [
        {"ts": int(old), "kind": "heal", "text": "перезапустил sing-box"}
    ]
    history.append(snapshot, now=moment)

    # guard.log уже не содержит событие, а короткая лента панели его выбросила.
    report = history.report(activity=[], hours=24, now=moment)
    assert report["history_summary"]["heals"] == 1

    # Двое суток спустя запись честно выпадает из хранения.
    later = history.report(activity=[], hours=24, now=moment + 49 * 3600)
    assert later["history_summary"]["heals"] == 0


def test_append_saves_heal_that_panel_feed_already_dropped(sandbox):
    moment = time.time()
    old = moment - 3 * 3600
    lines = [
        time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(old))
        + " перезапустил sing-box"
    ]
    for index in range(60):
        stamp = time.strftime(
            "%Y-%m-%d %H:%M:%S", time.localtime(moment - 60 + index)
        )
        lines.append(f"{stamp} наблюдение {index}")
    _write_guard_log(sandbox, lines)

    journal = activity.ActivityJournal(clock=lambda: moment)
    panel = journal.collect()
    assert not any("перезапустил" in row["text"] for row in panel)

    snapshot = _snapshot()
    snapshot["activity"] = panel
    history.append(snapshot, now=moment, root=sandbox)

    # Ротация guard.log после снимка: остаётся только сохранённое событие.
    (paths.state_dir(sandbox).parent / "omavpn-guard" / "guard.log").unlink()
    report = history.report(activity=[], hours=24, now=moment)

    assert report["history_summary"]["heals"] == 1


def test_ordinary_observations_do_not_evict_stored_heal(sandbox):
    moment = time.time()
    old = moment - 3 * 3600
    snapshot = _snapshot()
    snapshot["activity"] = [
        {"ts": int(old), "kind": "heal", "text": "перезапустил sing-box"}
    ]
    history.append(snapshot, now=moment)

    observations = [
        {
            "ts": int(moment - 1000 + index),
            "kind": "guard",
            "text": f"обычная проверка {index}",
        }
        for index in range(1000)
    ]
    noisy = _snapshot()
    noisy["activity"] = observations
    history.append(noisy, now=moment)

    stored = json.loads(paths.history_path().read_text(encoding="utf-8"))
    assert len(stored["heals"]) == 1
    assert history.report(activity=[], hours=24, now=moment)["history_summary"]["heals"] == 1


def test_first_failure_after_long_stable_state_is_counted(sandbox):
    start = NOW - 49 * 3600
    history.append(_snapshot(checked=start, node=(1, "A")), now=start)
    # Свежая проверка за секунду до события: строка перехода не нужна.
    history.append(_snapshot(checked=NOW - 1, node=(1, "A")), now=NOW - 1)
    history.append(
        _snapshot(level="down", checked=NOW, node=(2, "B")),
        now=NOW,
    )

    summary = history.report(hours=24, now=NOW)["history_summary"]

    assert summary["bad"] == 1
    assert summary["failures"] == 1
    assert summary["switches"] == 1


def _write_guard_line(moment: float, text: str) -> None:
    guard = paths.state_dir().parent / "omavpn-guard"
    guard.mkdir(parents=True, exist_ok=True)
    stamp = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(moment))
    (guard / "guard.log").write_text(f"{stamp} {text}\n", encoding="utf-8")


def _write_saved_heals(entries: list[dict]) -> None:
    paths.history_path().parent.mkdir(parents=True, exist_ok=True)
    paths.history_path().write_text(
        json.dumps({"rows": [], "checks": [], "heals": entries}),
        encoding="utf-8",
    )


def test_deferred_heal_is_not_counted_even_from_saved_history(sandbox):
    moment = time.time()
    text = (
        "внутренний дедлайн прогона (420 с) — лечение откладываю "
        "(не работают: youtube)"
    )
    _write_guard_line(moment - 60, text)
    _write_saved_heals([{"ts": int(moment - 60), "kind": "heal", "text": text}])

    report = history.report(hours=24, now=moment)

    assert report["history_summary"]["heals"] == 0


def test_failed_vpn_raise_from_saved_history_is_not_a_heal(sandbox):
    """Сохранённый kind="heal" не спасает строку-отказ: это наблюдение."""
    moment = time.time()
    _write_saved_heals(
        [
            {"ts": int(moment - 60), "kind": "heal", "text": "VPN не поднялся"},
            {
                "ts": int(moment - 50),
                "kind": "heal",
                "text": (
                    "VPN-шаги запрещены (нет cap_net_admin/sing-box) — "
                    "поднять нечем"
                ),
            },
        ]
    )

    report = history.report(hours=24, now=moment)

    assert report["history_summary"]["heals"] == 0


def test_successful_heal_in_log_and_saved_history_counts_once(sandbox):
    moment = time.time()
    text = "omavpn heal выполнен: поднял xray"
    _write_guard_line(moment - 60, text)
    _write_saved_heals([{"ts": int(moment - 60), "kind": "heal", "text": text}])

    report = history.report(hours=24, now=moment)

    assert report["history_summary"]["heals"] == 1


def test_seed_row_survives_full_row_buffer(sandbox):
    """Опорная строка не теряется, когда свежий буфер заполнен до MAX_ROWS."""
    seed_at = NOW - 49 * 3600
    history.append(_snapshot(node=(0, "seed")), now=seed_at)
    for index in range(history.MAX_ROWS):
        history.append(
            _snapshot(node=(index + 1, f"node-{index}")),
            now=NOW - 2 * 3600 + index * 10,
        )

    stored = json.loads(paths.history_path().read_text(encoding="utf-8"))
    assert len(stored["rows"]) == history.MAX_ROWS + 1
    assert stored["rows"][0]["at"] == seed_at

    # Следующий тик не должен выбросить опорную строку при чтении.
    history.append(_snapshot(node=(999, "later")), now=NOW)

    stored = json.loads(paths.history_path().read_text(encoding="utf-8"))
    assert len(stored["rows"]) == history.MAX_ROWS + 1
    assert stored["rows"][0]["at"] == seed_at

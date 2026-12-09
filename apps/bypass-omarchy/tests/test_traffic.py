"""Сэмплер трафика: скорость, EWMA, ring buffer и защита от сброса счётчиков."""

from __future__ import annotations

import json

from omavpn_core.traffic import CAPACITY, TrafficSampler, read_netdev_counters


def test_two_samples_give_positive_rate_and_growing_series():
    sampler = TrafficSampler("omavpn0")
    first = sampler.sample((1000, 100), now=100.0)
    second = sampler.sample((3000, 500), now=101.0)

    assert first["rx"] == 0 and first["tx"] == 0
    assert first["rx_total"] == 1000 and first["tx_total"] == 100
    assert second["rx"] > 0
    assert second["tx"] > 0
    assert len(second["series"]) == 2
    assert second["series"][-1][0] == 101
    assert second["rx_total"] == 3000 and second["tx_total"] == 500
    assert second["iface"] == "omavpn0"


def test_ewma_smooths_instant_rate():
    sampler = TrafficSampler("omavpn0", alpha=0.5)
    sampler.sample((0, 0), now=100.0)
    second = sampler.sample((1000, 0), now=101.0)      # мгновенно 1000 Б/с
    third = sampler.sample((2000, 0), now=102.0)       # снова 1000 Б/с

    assert second["rx"] == 500                          # 0.5 · 1000
    assert third["rx"] == 750                           # 0.5 · 1000 + 0.5 · 500


def test_series_capped_at_capacity():
    sampler = TrafficSampler("omavpn0")
    for index in range(CAPACITY + 10):
        sampler.sample((index * 1000, index * 100), now=100.0 + index)

    snapshot = sampler.snapshot()
    assert len(snapshot["series"]) == CAPACITY
    # Хранится хвост: первая точка соответствует 10-му замеру.
    assert snapshot["series"][0][0] == 110
    assert snapshot["series"][-1][0] == 100 + CAPACITY + 9


def test_counter_reset_does_not_go_negative():
    sampler = TrafficSampler("omavpn0", alpha=1.0)
    sampler.sample((5000, 5000), now=100.0)
    after_down = sampler.sample((0, 0), now=101.0)      # TUN пересоздали
    after_up = sampler.sample((100, 100), now=102.0)

    assert after_down["rx"] == 0 and after_down["tx"] == 0
    assert after_up["rx"] == 100 and after_up["tx"] == 100
    assert all(point[1] >= 0 and point[2] >= 0 for point in after_up["series"])


def test_read_netdev_counters_parses_interface(tmp_path):
    proc = tmp_path / "net-dev"
    proc.write_text(
        "Inter-|   Receive                                                |  Transmit\n"
        " face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets\n"
        "    lo: 100 0 0 0 0 0 0 0 200 0 0 0 0 0 0 0\n"
        "omavpn0: 4096 10 0 0 0 0 0 0 1024 5 0 0 0 0 0 0\n",
        encoding="utf-8",
    )

    assert read_netdev_counters("omavpn0", str(proc)) == (4096, 1024)
    assert read_netdev_counters("missing", str(proc)) is None
    assert read_netdev_counters("omavpn0", str(tmp_path / "nope")) is None


def test_sample_without_reader_reports_zero_when_iface_absent(tmp_path):
    sampler = TrafficSampler("omavpn0", reader=lambda iface: None)
    point = sampler.sample(now=10.0)

    assert point["rx"] == 0 and point["tx"] == 0
    assert point["rx_total"] == 0
    assert point["series"] == [[10, 0, 0]]


# --- расход за сутки и за сеанс ---------------------------------------------

def test_day_counter_starts_from_first_sample_and_survives_restart(tmp_path):
    day_file = tmp_path / "traffic_day.json"
    day_of = lambda _moment: "2026-12-06"  # noqa: E731
    sampler = TrafficSampler("omavpn0", day_file=day_file, day_of=day_of)

    first = sampler.sample((10_000, 5_000), now=100.0)
    assert first["day_date"] == "2026-12-06"
    assert first["day_rx"] == 0 and first["day_tx"] == 0
    assert first["session_rx"] == 0 and first["session_tx"] == 0

    second = sampler.sample((12_000, 5_500), now=101.0)
    assert second["day_rx"] == 2_000 and second["day_tx"] == 500
    assert second["session_rx"] == 2_000 and second["session_tx"] == 500

    # Перезапуск агента: база дня читается с диска, сеанс начинается заново.
    restarted = TrafficSampler("omavpn0", day_file=day_file, day_of=day_of)
    point = restarted.sample((12_000, 5_500), now=200.0)
    assert point["day_rx"] == 2_000 and point["day_tx"] == 500
    assert point["session_rx"] == 0 and point["session_tx"] == 0


def test_day_base_resets_on_new_date(tmp_path):
    day_file = tmp_path / "traffic_day.json"
    today = {"value": "2026-12-06"}
    sampler = TrafficSampler(day_file=day_file, day_of=lambda _m: today["value"])

    sampler.sample((1_000, 100), now=1.0)
    sampler.sample((2_000, 200), now=2.0)
    assert sampler.snapshot()["day_rx"] == 1_000

    today["value"] = "2026-12-07"
    switched = sampler.sample((2_500, 250), now=3.0)
    assert switched["day_date"] == "2026-12-07"
    assert switched["day_rx"] == 0 and switched["day_tx"] == 0
    assert json.loads(day_file.read_text(encoding="utf-8"))["base_rx"] == 2_500
    # Сеанс — накопление с запуска, смена суток его не сбрасывает.
    assert switched["session_rx"] == 1_500 and switched["session_tx"] == 150


def test_day_counter_reset_does_not_go_negative(tmp_path):
    sampler = TrafficSampler(
        day_file=tmp_path / "traffic_day.json", day_of=lambda _m: "2026-12-06"
    )
    sampler.sample((5_000, 5_000), now=1.0)

    after_down = sampler.sample((0, 10), now=2.0)      # TUN пересоздали
    assert after_down["day_rx"] == 0 and after_down["day_tx"] == 0
    assert after_down["session_rx"] == 0

    grown = sampler.sample((300, 40), now=3.0)
    assert grown["day_rx"] == 300 and grown["day_tx"] == 30
    assert grown["session_rx"] == 300 and grown["session_tx"] == 30


def test_session_accumulates_across_reset_of_rates():
    sampler = TrafficSampler(day_of=lambda _m: "2026-12-06")
    sampler.sample((1_000, 1_000), now=1.0)
    sampler.reset()                                    # смена интерфейса
    point = sampler.sample((1_500, 1_200), now=2.0)
    assert point["session_rx"] == 500 and point["session_tx"] == 200


def test_day_counter_uses_patched_proc_reader(tmp_path, monkeypatch):
    """Счётчики приходят из подменённого чтения /proc/net/dev, не с диска."""
    counters = {"rx": 500, "tx": 50}
    monkeypatch.setattr(
        "omavpn_core.traffic.read_netdev_counters",
        lambda iface, proc_path="/proc/net/dev": (counters["rx"], counters["tx"]),
    )
    sampler = TrafficSampler(
        day_file=tmp_path / "traffic_day.json", day_of=lambda _m: "2026-12-06"
    )
    assert sampler.sample(now=100.0)["day_rx"] == 0

    counters["rx"], counters["tx"] = 1_500, 250
    point = sampler.sample(now=101.0)
    assert point["day_rx"] == 1_000 and point["day_tx"] == 200
    assert point["session_rx"] == 1_000 and point["session_tx"] == 200


def test_broken_day_file_is_ignored(tmp_path):
    day_file = tmp_path / "traffic_day.json"
    day_file.write_text("{не json", encoding="utf-8")
    sampler = TrafficSampler(day_file=day_file, day_of=lambda _m: "2026-12-06")

    point = sampler.sample((700, 70), now=1.0)
    assert point["day_date"] == "2026-12-06"
    assert point["day_rx"] == 0
    assert json.loads(day_file.read_text(encoding="utf-8"))["base_rx"] == 700


def test_missing_interface_does_not_inflate_totals(tmp_path):
    """Пропажа интерфейса — не трафик: счётчики не подменяются на (0,0)."""
    day_file = tmp_path / "traffic_day.json"
    sampler = TrafficSampler(
        "omavpn0",
        reader=lambda _iface: None,
        day_file=day_file,
        day_of=lambda _m: "2026-12-06",
    )
    sampler.sample((10_000, 1_000), now=1.0)

    gone = sampler.sample(now=2.0)           # VPN выключили — счётчиков нет
    assert gone["rx_total"] == 0
    assert gone["day_rx"] == 0 and gone["session_rx"] == 0

    # После отсутствия неизвестно, тот ли это интерфейс: новая база
    # и для сеанса, и для суток. Простой — не измеренный трафик.
    back = sampler.sample((10_500, 1_050), now=3.0)
    assert back["day_rx"] == 0
    assert back["session_rx"] == 0

    grown = sampler.sample((11_000, 1_100), now=4.0)
    assert grown["session_rx"] == 500
    assert grown["session_tx"] == 50
    assert grown["day_rx"] == 500


def test_day_accumulates_across_tun_recreation(tmp_path):
    sampler = TrafficSampler(
        day_file=tmp_path / "daily.json", day_of=lambda _: "2026-12-06",
        reader=lambda _: None,
    )
    sampler.sample((1000, 100), now=1)
    sampler.sample((3500, 600), now=2)
    missing = sampler.sample(now=3)
    for observed in (missing, sampler.snapshot()):
        assert (observed["rx_total"], observed["tx_total"]) == (0, 0)
        assert (observed["day_rx"], observed["day_tx"]) == (2500, 500)
    sampler.sample((20, 10), now=4)
    grown = sampler.sample((120, 35), now=5)
    assert (grown["day_rx"], grown["day_tx"]) == (2600, 525)


def test_day_retains_completed_segments_after_restart(tmp_path):
    path = tmp_path / "daily.json"
    day = lambda _: "2026-12-06"
    sampler = TrafficSampler(day_file=path, day_of=day)
    for instant, counters in enumerate([(1000, 100), (3500, 600), (20, 10), (120, 35)], 1):
        sampler.sample(counters, now=instant)
    restarted = TrafficSampler(day_file=path, day_of=day)
    grown = restarted.sample((220, 55), now=5)
    assert (grown["day_rx"], grown["day_tx"]) == (2700, 545)


def test_new_day_discards_completed_segments(tmp_path):
    sampler = TrafficSampler(
        day_file=tmp_path / "daily.json",
        day_of=lambda instant: "2026-12-06" if instant < 4 else "2026-12-07",
    )
    for instant, counters in enumerate([(1000, 100), (3500, 600), (20, 10), (120, 35)], 1):
        point = sampler.sample(counters, now=instant)
    assert (point["day_rx"], point["day_tx"]) == (0, 0)
    assert (point["session_rx"], point["session_tx"]) == (2600, 525)

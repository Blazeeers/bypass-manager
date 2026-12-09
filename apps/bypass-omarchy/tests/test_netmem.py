"""Память стратегии zapret по сети (Ф4b): только чтение, без системы."""

from __future__ import annotations

from omavpn_core import netmem


def test_strategy_missing_is_empty(tmp_path):
    assert netmem.strategy_for("wifi-aa", root=tmp_path) == ""
    snap = netmem.snapshot(root=tmp_path, key="wifi-aa", iface="wlan0", now=1000.0)
    assert snap["strategy"] == ""
    assert snap["source"] == "none"
    assert snap["key"] == "wifi-aa"


def test_strategy_present_is_read(tmp_path):
    folder = netmem.autotune_dir(tmp_path)
    folder.mkdir(parents=True, exist_ok=True)
    (folder / "wifi-aa.strategy").write_text("fake,split\nвторая строка\n", encoding="utf-8")

    assert netmem.strategy_for("wifi-aa", root=tmp_path) == "fake,split"
    snap = netmem.snapshot(root=tmp_path, key="wifi-aa", now=1000.0)
    assert snap["strategy"] == "fake,split"
    assert snap["source"] == "autotune"


def test_empty_key_does_not_raise(tmp_path):
    assert netmem.strategy_for("", root=tmp_path) == ""
    snap = netmem.snapshot(root=tmp_path, key="", iface="wlan0")
    assert snap["source"] == "none"

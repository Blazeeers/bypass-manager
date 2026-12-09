"""Валидация geosite-списков: синтетический protobuf (фаза 2, подшаг 2B).

Фикстуры стрятся руками по спецификации protobuf: GeoSiteList = repeated
GeoSite (поле 1, wire 2), внутри записи — категория (поле 1, wire 2) и
записи доменов (поле 2, wire 2). Сценарии повторяют Smoke-тесты tray
«обрезанный файл невалиден», «мусор с сигнатурой невалиден».
"""

from __future__ import annotations

import pytest

from bypass_manager.core.domain import blocked


def _varint(value: int) -> bytes:
    out = bytearray()
    while True:
        byte = value & 0x7F
        value >>= 7
        if value:
            out.append(byte | 0x80)
        else:
            out.append(byte)
            return bytes(out)


def _field_bytes(field: int, payload: bytes) -> bytes:
    """Length-delimited поле protobuf (wire 2)."""
    return _varint((field << 3) | 2) + _varint(len(payload)) + payload


def _str_field(field: int, text: str) -> bytes:
    return _field_bytes(field, text.encode("utf-8"))


def _site_blob(country: str, domains: int) -> bytes:
    blob = _str_field(1, country)
    for index in range(domains):
        blob += _str_field(2, f"d{index}.example.com")
    return blob


def _geosite(sites: list[tuple[str, int]]) -> bytes:
    out = b""
    for country, domains in sites:
        out += _field_bytes(1, _site_blob(country, domains))
    return out


VALID = _geosite([("REFILTER", 3)])


class TestPrimitives:
    def test_varint_roundtrip(self) -> None:
        data = _varint(300) + b"tail"
        value, pos = blocked.read_varint(data, 0)
        assert value == 300
        assert pos == len(_varint(300))
        assert data[pos:] == b"tail"

    def test_varint_out_of_range(self) -> None:
        with pytest.raises(ValueError, match="за пределами"):
            blocked.read_varint(b"\x01", 5)

    def test_varint_too_long(self) -> None:
        with pytest.raises(ValueError, match="длинный varint"):
            blocked.read_varint(b"\xff" * 12, 0)

    def test_take_past_end(self) -> None:
        with pytest.raises(ValueError, match="выходит за файл"):
            blocked.take(b"\x05\x01", 0)

    def test_unknown_wire_type(self) -> None:
        with pytest.raises(ValueError, match="wire-тип 3"):
            blocked.skip_field(b"", 0, 3)

    def test_parse_site(self) -> None:
        country, domains = blocked.parse_site(_site_blob("REFILTER", 4))
        assert country == "REFILTER"
        assert domains == 4


class TestParseBytes:
    def test_valid_single_site(self) -> None:
        parsed = blocked.parse_bytes(VALID)
        assert parsed == {"ok": True, "count": 3, "category": "REFILTER"}

    def test_counts_only_refilter(self) -> None:
        data = _geosite([("REFILTER", 2), ("other", 5), ("REFILTER", 1)])
        parsed = blocked.parse_bytes(data)
        assert parsed["ok"] and parsed["count"] == 3

    def test_empty_is_ok_zero(self) -> None:
        assert blocked.parse_bytes(b"") == {
            "ok": True, "count": 0, "category": ""}

    def test_truncated_file_invalid(self) -> None:
        # Сценарий smoke-теста tray: обрезанный хвост ломает длину поля.
        parsed = blocked.parse_bytes(VALID[:-1])
        assert not parsed["ok"] and parsed["count"] == 0

    def test_garbage_with_signature_invalid(self) -> None:
        # Сценарий smoke-теста: «сигнатура» в начале, дальше мусор.
        parsed = blocked.parse_bytes(b"REFILTER" + b"\x00" * 10)
        assert not parsed["ok"]

    def test_zero_field_invalid(self) -> None:
        parsed = blocked.parse_bytes(b"\x00" + VALID)
        assert not parsed["ok"]

    def test_unknown_wire_invalid(self) -> None:
        parsed = blocked.parse_bytes(b"\x0b" + VALID)  # field 1, wire 3
        assert not parsed["ok"]

    def test_trailing_incomplete_key(self) -> None:
        parsed = blocked.parse_bytes(VALID + b"\x0a")  # поле без длины
        assert not parsed["ok"]


class TestIsValid:
    def test_valid_passes(self) -> None:
        assert blocked.is_valid(VALID, min_size=4, min_count=2) is True

    def test_small_file_rejected(self) -> None:
        assert blocked.is_valid(VALID, min_size=len(VALID) + 1,
                                min_count=0) is False

    def test_count_threshold(self) -> None:
        assert blocked.is_valid(VALID, min_size=4, min_count=3) is False
        assert blocked.is_valid(VALID, min_size=4, min_count=2) is True

    def test_wrong_category_rejected(self) -> None:
        data = _geosite([("other", 50)])
        assert blocked.is_valid(data, min_size=4, min_count=2) is False

    def test_empty_rejected(self) -> None:
        assert blocked.is_valid(b"", min_size=0, min_count=0) is False

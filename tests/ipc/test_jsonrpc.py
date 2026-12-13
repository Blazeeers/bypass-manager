"""Тесты кадрового слоя IPC: разбор, сборка, лимиты (план §3.1)."""

from __future__ import annotations

import pytest

from bypass_manager.daemon import jsonrpc, protocol
from bypass_manager.daemon.errors import IpcError


class TestEncodeMessage:
    def test_compact_json_with_lf(self) -> None:
        raw = jsonrpc.encode_message({"jsonrpc": "2.0", "id": 1})
        assert raw.endswith(b"\n")
        assert raw == b'{"jsonrpc":"2.0","id":1}\n'

    def test_rejects_nan(self) -> None:
        with pytest.raises(ValueError):
            jsonrpc.encode_message({"x": float("nan")})

    def test_unicode_preserved(self) -> None:
        raw = jsonrpc.encode_message({"msg": "привет"})
        assert "привет".encode("utf-8") in raw


class TestParseMessage:
    def test_roundtrip(self) -> None:
        obj = {"jsonrpc": "2.0", "id": "r1", "method": "state.get",
               "params": {}}
        assert jsonrpc.parse_message(jsonrpc.encode_message(obj)[:-1]) == obj

    def test_rejects_non_utf8(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            jsonrpc.parse_message(b"\xff\xfe")
        assert exc_info.value.kind == "PARSE_ERROR"

    def test_rejects_duplicate_keys(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            jsonrpc.parse_message(b'{"id":1,"id":2}')
        assert exc_info.value.kind == "PARSE_ERROR"

    def test_rejects_nan_constant(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            jsonrpc.parse_message(b'{"x":NaN}')
        assert exc_info.value.kind == "PARSE_ERROR"

    def test_rejects_deep_nesting(self) -> None:
        deep = b"[" * (protocol.MAX_DEPTH + 1) + b"]" * (protocol.MAX_DEPTH + 1)
        with pytest.raises(IpcError) as exc_info:
            jsonrpc.parse_message(deep)
        assert exc_info.value.kind == "PARSE_ERROR"

    def test_rejects_non_object(self) -> None:
        with pytest.raises(IpcError):
            jsonrpc.parse_message(b"[1,2,3]")

    def test_rejects_empty(self) -> None:
        with pytest.raises(IpcError):
            jsonrpc.parse_message(b"   ")


class TestMessageReader:
    def test_fragments_and_batch(self) -> None:
        reader = jsonrpc.MessageReader()
        m1 = jsonrpc.encode_message({"id": 1})
        m2 = jsonrpc.encode_message({"id": 2})
        # Первый кадр без завершающего LF — полного сообщения ещё нет.
        assert reader.feed(m1[:-1]) == []
        # Досыпали хвост и сразу второй кадр — извлечены оба.
        messages = reader.feed(m1[-1:] + m2)
        assert len(messages) == 2

    def test_overflow_marks_reader(self) -> None:
        reader = jsonrpc.MessageReader(limit=32)
        huge = b"x" * 64 + b"\n"
        reader.feed(huge)
        assert reader.overflowed
        assert reader.feed(b'{"id":1}\n') == []

    def test_partial_buffer_over_limit(self) -> None:
        reader = jsonrpc.MessageReader(limit=16)
        reader.feed(b"x" * 20)  # ещё без LF, но уже не влезет
        assert reader.overflowed


class TestRequestEnvelope:
    def test_valid_request(self) -> None:
        jsonrpc.validate_request_envelope(
            {"jsonrpc": "2.0", "id": 1, "method": "state.get"})

    def test_missing_jsonrpc(self) -> None:
        with pytest.raises(IpcError) as exc_info:
            jsonrpc.validate_request_envelope({"id": 1, "method": "x"})
        assert exc_info.value.kind == "INVALID_REQUEST"

    def test_missing_method(self) -> None:
        with pytest.raises(IpcError):
            jsonrpc.validate_request_envelope({"jsonrpc": "2.0", "id": 1})

    def test_bad_id_type(self) -> None:
        with pytest.raises(IpcError):
            jsonrpc.validate_request_envelope(
                {"jsonrpc": "2.0", "id": True, "method": "x"})

    def test_params_must_be_object(self) -> None:
        with pytest.raises(IpcError):
            jsonrpc.validate_request_envelope(
                {"jsonrpc": "2.0", "id": 1, "method": "x", "params": []})

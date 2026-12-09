"""Фактический путь Telegram — по его активным соединениям (`ss -tnp`)."""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import subprocess
from pathlib import Path

import pytest

BIN = Path(__file__).resolve().parents[1] / "bin" / "omavpn"


def _load_omavpn():
    # У файла нет расширения .py, поэтому нужен явный SourceFileLoader.
    loader = importlib.machinery.SourceFileLoader("omavpn_cli", str(BIN))
    spec = importlib.util.spec_from_loader("omavpn_cli", loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.fixture()
def omavpn(tmp_path, monkeypatch):
    module = _load_omavpn()
    # Порт моста берётся из конфига; в тесте фиксируем 1443.
    cfg = tmp_path / "tgws.json"
    cfg.write_text('{"port": 1443}', encoding="utf-8")
    monkeypatch.setattr(module, "TGWS_CONFIG_FILE", str(cfg))
    return module


def _fake_ss(monkeypatch, output: str) -> None:
    def fake_run(cmd, **kwargs):
        assert cmd[:2] == ["ss", "-tnp"]
        return subprocess.CompletedProcess(cmd, 0, stdout=output, stderr="")

    monkeypatch.setattr(subprocess, "run", fake_run)


def test_telegram_via_socks5(omavpn, monkeypatch):
    _fake_ss(monkeypatch,
             'ESTAB 0 0 127.0.0.1:33326 127.0.0.1:10808 '
             'users:(("Telegram",pid=2186,fd=43))\n')

    assert omavpn.telegram_proxy_usage() == "socks5"


def test_telegram_via_tgws(omavpn, monkeypatch):
    _fake_ss(monkeypatch,
             'ESTAB 0 0 127.0.0.1:40122 127.0.0.1:1443 '
             'users:(("telegram-desktop",pid=2186,fd=51))\n')

    assert omavpn.telegram_proxy_usage() == "tgws"


def test_tgws_wins_when_both(omavpn, monkeypatch):
    _fake_ss(monkeypatch,
             'ESTAB 0 0 127.0.0.1:33326 127.0.0.1:10808 '
             'users:(("Telegram",pid=2186,fd=43))\n'
             'ESTAB 0 0 127.0.0.1:40122 127.0.0.1:1443 '
             'users:(("Telegram",pid=2186,fd=51))\n')

    assert omavpn.telegram_proxy_usage() == "tgws"


def test_no_telegram_connections(omavpn, monkeypatch):
    _fake_ss(monkeypatch,
             'ESTAB 0 0 127.0.0.1:50000 127.0.0.1:10808 '
             'users:(("firefox",pid=999,fd=7))\n')

    assert omavpn.telegram_proxy_usage() == ""


def test_ss_missing(omavpn, monkeypatch):
    def fake_run(cmd, **kwargs):
        raise FileNotFoundError("ss: not found")

    monkeypatch.setattr(subprocess, "run", fake_run)

    assert omavpn.telegram_proxy_usage() == ""


# --- telegram_path_field: usage/client без сети ----------------------------

TGWS_LINE = ('ESTAB 0 0 127.0.0.1:40122 127.0.0.1:1443 '
             'users:(("telegram-desktop",pid=2186,fd=51))\n')
SOCKS_LINE = ('ESTAB 0 0 127.0.0.1:33326 127.0.0.1:10808 '
              'users:(("Telegram",pid=2186,fd=43))\n')


def test_path_field_tgws_client(omavpn, monkeypatch):
    """Мост: фактический путь tgws, процессное правило — напрямую."""
    _fake_ss(monkeypatch, TGWS_LINE)

    field = omavpn.telegram_path_field()

    assert field["usage"] == "tgws"
    assert field["client"] == "tgws"
    assert field["now"] == "direct"
    assert field["source"] == "tgws"


def test_path_field_socks5_client(omavpn, monkeypatch):
    """Клиент на локальном SOCKS5: путь через туннель, не через мост."""
    _fake_ss(monkeypatch, SOCKS_LINE)

    field = omavpn.telegram_path_field()

    assert field["usage"] == "socks5"
    assert field["client"] == "socks5"
    assert field["now"] == "proxy"
    assert field["source"] == "socks5"


def test_path_field_unknown_client_without_rules(omavpn, monkeypatch):
    """Соединений не видно и правила нет — судить не по чему."""
    _fake_ss(monkeypatch, "")

    field = omavpn.telegram_path_field()

    assert field["usage"] == ""
    assert field["client"] == "unknown"
    assert field["source"] == "probe"


def test_path_field_direct_client_from_outbound(omavpn, monkeypatch):
    """Соединений не видно, но правило sing-box direct — клиент идёт прямо."""
    _fake_ss(monkeypatch, "")
    omavpn.SB_CFG.parent.mkdir(parents=True, exist_ok=True)
    omavpn.SB_CFG.write_text(
        json.dumps({"route": {"rules": [
            {"process_name": omavpn.TELEGRAM_PROCESSES, "outbound": "direct"},
        ]}}),
        encoding="utf-8",
    )

    field = omavpn.telegram_path_field()

    assert field["usage"] == ""
    assert field["now"] == "direct"
    assert field["client"] == "direct"


# --- telegram status: адрес Bot API и ссылки -------------------------------

def test_telegram_status_reports_api_proxy_and_links(omavpn, monkeypatch, capsys):
    """`telegram status --json`: вход Bot API, ссылки, маска вместо секрета."""
    secret = "0123456789abcdef0123456789abcdef"  # фиктивный, не боевой
    Path(omavpn.TGWS_CONFIG_FILE).write_text(
        json.dumps({"port": 1443, "secret": secret}), encoding="utf-8"
    )
    _fake_ss(monkeypatch, TGWS_LINE)
    # Проба DC — сеть: в тесте не нужна, подменяем результат.
    monkeypatch.setattr(omavpn, "telegram_probe",
                        lambda *a, **k: {"probed": False, "direct_ok": False,
                                         "reason": "тест", "ts": 0,
                                         "endpoints": {}})

    assert omavpn.main(["--json", "telegram", "status"]) == 0

    res = json.loads(capsys.readouterr().out)
    assert res["api_proxy"] == "http://127.0.0.1:10810"
    assert res["api_env"] == "HTTPS_PROXY=http://127.0.0.1:10810"
    assert res["client"] == "tgws"
    assert res["usage"] == "tgws"
    assert res["links"]["socks"] == "tg://socks?server=127.0.0.1&port=10808"
    assert res["links"]["mtproto"] == (
        "tg://proxy?server=127.0.0.1&port=1443&secret=dd01…"
    )
    # Полного секрета нет ни в ссылках, ни в остальных полях.
    assert secret not in json.dumps(res, ensure_ascii=False)


def test_telegram_status_text_mentions_api_proxy(omavpn, monkeypatch, capsys):
    """Человеческий вывод: фактический клиент и адрес для Bot API."""
    _fake_ss(monkeypatch, SOCKS_LINE)
    monkeypatch.setattr(omavpn, "telegram_probe",
                        lambda *a, **k: {"probed": False, "direct_ok": False,
                                         "reason": "тест", "ts": 0,
                                         "endpoints": {}})

    assert omavpn.main(["telegram", "status"]) == 0

    out = capsys.readouterr().out
    assert "клиент: socks5" in out
    assert "api.telegram.org → http://127.0.0.1:10810" in out

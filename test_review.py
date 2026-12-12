from unittest.mock import Mock

from bypass_manager.core.domain import secrets, wizard, xrayconfig
from bypass_manager.core.domain.links import parse_input
from bypass_manager.core.services.migrate import migrate_json_file
from bypass_manager.core.services.updatescheck import UpdatesChecker
from bypass_manager.platforms.common import LocalFs, SystemClock
from bypass_manager.platforms.setpublish import replace_set


def test_r01_unrelated_pool_cannot_mask_failure():
    cfg = {"outbounds": [{"tag": "a", "protocol": "vless"},
                         {"tag": "direct", "protocol": "freedom"}],
           "routing": {
               "rules": [{"network": "tcp", "balancerTag": "bad"}],
               "balancers": [
                   {"tag": "bad", "selector": ["gone"], "fallbackTag": "direct"},
                   {"tag": "unused", "selector": ["a"]}]}}
    out, _ = xrayconfig.transform_subscription_config(cfg, ["a"])
    rule = out["routing"]["rules"][-1]
    # Политика теста следует штатному откату к первой ноде.
    assert rule.get("outboundTag") == "a"


def test_r02_no_nodes_block_only():
    cfg = {"outbounds": [{"tag": "direct", "protocol": "freedom"}],
           "routing": {
               "rules": [{"network": "tcp", "balancerTag": "bad"}],
               "balancers": [{"tag": "bad", "selector": ["gone"],
                              "fallbackTag": "direct"}]}}
    out, _ = xrayconfig.transform_subscription_config(cfg, [])
    assert out["routing"]["rules"][0].get("outboundTag") == "telegram-api-block"


def test_i01_empty_link():
    assert not parse_input("vless://")["ok"]


def test_s01_password():
    assert "DEMO" not in secrets.redact_text("socks5://u:DEMO@node.test:123")


def test_s02_repeated_tuple():
    a = ({"password": "DEMO"},)
    assert "DEMO" not in str(secrets.redact_obj([a, a]))


def test_f01_read_failure(tmp_path):
    class Fs(LocalFs):
        def read_text(self, path):
            raise PermissionError("test")

    p = tmp_path / "cfg"
    before = b'{"saved":42}'
    p.write_bytes(before)
    try:
        migrate_json_file(Fs(), p, lambda data, notes: data,
                          default={}, stamp="test")
    except OSError:
        pass
    assert p.read_bytes() == before


def test_f02_foreign_backup(tmp_path):
    p = tmp_path / "cfg"
    p.write_text("new")
    (tmp_path / "cfg.bak-20261213").write_text("old")
    replace_set({"x": tmp_path / "missing"}, tmp_path, {"x": "x"})
    assert p.read_text() == "new"


def test_h05_version_changed(tmp_path):
    http = Mock()
    http.get.return_value = (200, b'{"tag_name":"v2.0"}')
    checker = UpdatesChecker(http=http, fs=LocalFs(),
                             clock=SystemClock(), cache_dir=tmp_path)
    assert checker.check("a/b", "1.0")["outdated"] is True
    assert checker.check("a/b", "2.0")["outdated"] is False


def test_h08_skip_then_complete():
    state = {}
    wizard.skip(state)
    wizard.back(state)
    result = wizard.next(state)
    assert set(result["done"]).isdisjoint(result["skipped"])


def test_h09_rejected_transition():
    state = {}
    wizard.later(state, seconds=60, now=100)
    try:
        wizard.next(state, step="stale")
    except wizard.WizardError:
        pass
    assert state["wizard"]["snooze_until"] == 160

"""Offline cross-component checks. Run with pytest on v4.0.6."""
import importlib.machinery
import importlib.util
import json
from pathlib import Path
import subprocess

import pytest
from omavpn_core import state
from omavpn_core.api import Api

BIN = Path(__file__).resolve().parents[1] / 'bin'


def load(name):
    loader = importlib.machinery.SourceFileLoader('audit_' + name, str(BIN / name))
    module = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
    loader.exec_module(module)
    return module


@pytest.fixture
def tools(sandbox, monkeypatch):
    monkeypatch.setenv('HOME', str(sandbox))
    cli, status = load('omavpn'), load('bypass-status')
    monkeypatch.setattr(cli, 'telegram_outbound', lambda: {'outbound': 'direct'})
    monkeypatch.setattr(cli, 'bootstrap_doh_ip', lambda: '')
    monkeypatch.setattr(cli, 'youtube_confirmed', lambda: False)
    return Api(sandbox), cli, status


def build(cli):
    return cli.build_singbox(0, cli.settings()['strict_route'], endpoints=([], []))


def test_audit_and_cli_agree_on_maximum(tools):
    api, cli, status = tools
    assert api.call('preset.apply', {'id': 'max'})['ok']
    cmd = [str(BIN / 'omavpn'), '--json', 'route', 'list']
    report = json.loads(subprocess.check_output(cmd, timeout=10))
    domain = 'deepseek.com'
    row = next(r for r in report['routes'] if r['domain'] == domain)
    assert row['path'] == build(cli)['route']['final'] == 'proxy'
    assert domain in report['suppressed_direct']
    assert not any(domain in domains for path, domains in report['domain_rules']
                   if path == 'direct')
    ctx = status.route_context('omavpn', str(BIN / 'omavpn'))
    audit_path = status._effective_path(status.route_path(domain, ctx['rules']))
    assert audit_path == row['path']


def test_suppressed_direct_only_when_rules_are_suppressed(tools):
    """normal: direct действует; all: он подавлен и виден только как пояснение."""
    api, cli, _ = tools
    domain = 'deepseek.com'
    cmd = [str(BIN / 'omavpn'), '--json', 'route', 'list']

    normal = json.loads(subprocess.check_output(cmd, timeout=10))
    row = next(r for r in normal['routes'] if r['domain'] == domain)
    assert row['path'] == build(cli)['route']['final'] == 'direct'
    assert normal['suppressed_direct'] == []
    assert any(domain in domains for path, domains in normal['domain_rules']
               if path == 'direct')

    assert api.call('preset.apply', {'id': 'max'})['ok']
    maximum = json.loads(subprocess.check_output(cmd, timeout=10))
    row = next(r for r in maximum['routes'] if r['domain'] == domain)
    assert row['path'] == build(cli)['route']['final'] == 'proxy'
    assert domain in maximum['suppressed_direct']
    assert not any(domain in domains for path, domains in maximum['domain_rules']
                   if path == 'direct')


def test_negative_zapret2_summary_is_not_viable(tools, monkeypatch):
    _, _, status = tools
    monkeypatch.setattr(status, 'wan_iface', lambda: 'eth0')
    monkeypatch.setattr(status, 'zapret_status', lambda _: {'service': 'active', 'mode': 'no-strategy'})
    viable, reason = status.bypass_viable()
    assert not viable, (viable, reason)


def test_invalid_routing_mode_is_not_reported_as_applied(tools):
    api, cli, _ = tools
    assert api.call('preset.apply', {'id':'max'})['ok']
    result = api.call('transfer.import', {'payload': {'version': 1, 'settings': {'routing_mode': 'al1'}}})
    final = build(cli)['route']['final']
    assert (result.get('applied', []), final) == ([], 'proxy')


def test_preset_distinguishes_saved_from_applied(tools, sandbox):
    api, cli, _ = tools
    assert api.call('preset.apply', {'id':'just'})['ok']
    snapshot = state.initial_state()
    snapshot['vpn'].update(state='on', mode='tun', sbox_alive=True, xray_alive=True)
    state.save_state(snapshot, sandbox)
    cli.save_json(cli.SB_CFG, build(cli))
    result = api.call('preset.apply', {'id':'max'})
    assert result['ok']
    assert build(cli)['route']['final'] == 'proxy'
    saved_config = json.loads(cli.SB_CFG.read_text())
    # The API can either apply it or say that application is pending; a saved
    # singbox.json isn't proof of live traffic, see the audit notes.
    assert saved_config['route']['final'] == 'proxy' or result.get('requires_restart') or result.get('pending_apply'), (saved_config['route']['final'],result)

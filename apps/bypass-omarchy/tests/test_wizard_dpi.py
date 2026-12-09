import hashlib
from pathlib import Path
from types import SimpleNamespace

import pytest

from omavpn_core import actions, updater
from omavpn_core.api import Api, RpcError


TAG = "v1.2.3"
DATA = b"fixture, not an installer"
DIGEST = hashlib.sha256(DATA).hexdigest()
ASSET = f"zapret2-{TAG}.tar.gz"
REPO = "https://github.com/bol-van/zapret2/releases"


def _release(tag=TAG, digest=DIGEST):
    name = f"zapret2-{tag}.tar.gz"
    return {"draft": False, "prerelease": False, "tag_name": tag, "assets": [{
        "state": "uploaded", "name": name,
        "browser_download_url": f"{REPO}/download/{tag}/{name}",
        "digest": f"sha256:{digest}",
    }]}


def _unit(load="not-found", active="inactive", enabled="unknown", fragment=""):
    return {"load": load, "active": active, "enabled": enabled, "fragment": fragment,
            "owner": "unknown", "version": ""}


@pytest.fixture
def inventory(monkeypatch):
    units = {actions.ZAPRET_UNIT: _unit(), actions.ZAPRET2_UNIT: _unit()}
    monkeypatch.setattr(actions, "zapret_inventory", lambda: units)
    monkeypatch.setattr("omavpn_core.api.os.path.lexists", lambda _: False)
    monkeypatch.setattr(actions, "zapret", lambda *args: pytest.fail("DPI mutation"))
    return units


def test_inventory_uses_only_read_commands(monkeypatch, tmp_path):
    fragment = tmp_path / "zapret2.service"
    fragment.touch()

    def run(argv, timeout):
        assert timeout == 3
        if argv[:3] == ["systemctl", "--system", "show"]:
            if argv[-1] == "zapret.service":
                return SimpleNamespace(
                    returncode=1, stdout="LoadState=not-found\nActiveState=inactive\n"
                )
            assert argv[-1] == "zapret2.service"
            return SimpleNamespace(
                returncode=0, stdout="LoadState=loaded\nActiveState=active\n"
                f"UnitFileState=enabled\nFragmentPath={fragment}\n"
            )
        if argv == ["pacman", "-Qoq", "--", str(fragment)]:
            return SimpleNamespace(returncode=0, stdout="zapret2-bin\n")
        assert argv == ["pacman", "-Q", "--", "zapret2-bin"]
        return SimpleNamespace(returncode=0, stdout="zapret2-bin 1.2.3-1\n")

    monkeypatch.setattr(actions, "_run_command", run)
    units = actions.zapret_inventory()
    assert units["zapret.service"] == _unit()
    new = units["zapret2.service"]
    assert (new["active"], new["enabled"], new["owner"], new["version"]) == (
        "active", "enabled", "zapret2-bin", "1.2.3-1",
    )


@pytest.mark.parametrize(("active", "enabled"), [
    ("active", "disabled"), ("inactive", "enabled"),
    ("inactive", "enabled-runtime"), ("activating", "disabled"), ("unknown", "unknown"),
])
def test_zapret1_blocks_any_download(inventory, monkeypatch, active, enabled):
    inventory["zapret.service"] = _unit("loaded", active, enabled)
    monkeypatch.setattr(updater, "zapret2_release", lambda: pytest.fail("unexpected fetch"))
    api = Api()
    assert api.call("wizard.dpi_plan")["status"] == "migration"
    assert not api.call("wizard.dpi_prepare", _consent())["ok"]


def test_existing_zapret2_is_left_alone(inventory, monkeypatch):
    inventory["zapret2.service"] = _unit("loaded", "active", "enabled")
    inventory["zapret.service"] = _unit("loaded", "inactive", "disabled")
    monkeypatch.setattr(updater, "_fetch_json", lambda _: _release())
    monkeypatch.setattr(updater, "_default_download", lambda *_: pytest.fail("unexpected download"))
    api = Api()
    assert api.call("wizard.dpi_plan")["status"] == "existing"
    assert not api.call("wizard.dpi_prepare", _consent())["ok"]


@pytest.mark.parametrize(("active", "enabled"), [("active", "disabled"), ("inactive", "enabled")])
def test_new_conflict_after_plan_blocks_preparation(inventory, monkeypatch, active, enabled):
    monkeypatch.setattr(updater, "_fetch_json", lambda _: _release())
    monkeypatch.setattr(updater, "_default_download", lambda *_: pytest.fail("unexpected download"))
    api = Api()
    assert api.call("wizard.dpi_plan")["status"] == "manual"
    inventory["zapret.service"] = _unit("loaded", active, enabled)
    result = api.call("wizard.dpi_prepare", _consent())
    assert not result["ok"] and result["plan"]["status"] == "migration"


def test_root_cannot_prepare_archive(monkeypatch):
    monkeypatch.setattr(updater.os, "geteuid", lambda: 0)
    monkeypatch.setattr(updater.tempfile, "mkdtemp", lambda **_: pytest.fail("unexpected tempdir"))
    with pytest.raises(updater.UpdateError, match="root"):
        updater.prepare_zapret2_archive({})


def _consent(**overrides):
    return {"confirm": True, "tag": TAG, "sha256": DIGEST, **overrides}


@pytest.mark.parametrize("confirm", [None, False, "true", 1])
def test_prepare_requires_boolean_consent(inventory, monkeypatch, confirm):
    monkeypatch.setattr(updater, "zapret2_release", lambda: pytest.fail("unexpected fetch"))
    with pytest.raises(RpcError):
        Api().call("wizard.dpi_prepare", _consent(confirm=confirm))


@pytest.mark.parametrize(("new_tag", "new_digest"), [("v1.2.4", DIGEST), (TAG, "0" * 64)])
def test_stale_consent_is_not_used(inventory, monkeypatch, new_tag, new_digest):
    releases = iter([_release(), _release(new_tag, new_digest)])
    monkeypatch.setattr(updater, "_fetch_json", lambda _: next(releases))
    monkeypatch.setattr(updater, "_default_download", lambda *_: pytest.fail("unexpected download"))
    api = Api()
    shown = api.call("wizard.dpi_plan")["release"]
    res = api.call("wizard.dpi_prepare", _consent(tag=shown["tag"], sha256=shown["sha256"]))
    assert not res["ok"]
    refreshed = res["plan"]["release"]
    assert (refreshed["tag"], refreshed["sha256"]) == (new_tag, new_digest)


@pytest.mark.parametrize("data", [DATA, b"tampered", None])
def test_fresh_download_and_checksum(inventory, monkeypatch, tmp_path, data):
    checked = []
    downloads = []

    def fetch(url):
        checked.append(url)
        return _release()

    def download(url, dest):
        assert len(checked) == 2  # проверить ещё раз после согласия
        assert url == f"{REPO}/download/{TAG}/{ASSET}"
        downloads.append(url)
        dest.write_bytes(data or b"partial")
        if data is None:
            raise OSError("network")

    def mkdtemp(prefix):
        directory = tmp_path / prefix
        directory.mkdir()
        return str(directory)

    monkeypatch.setattr(updater, "_fetch_json", fetch)
    monkeypatch.setattr(updater, "_default_download", download)
    monkeypatch.setattr(updater, "cached", lambda *_: pytest.fail("must not use cache"))
    monkeypatch.setattr(updater.tempfile, "mkdtemp", mkdtemp)
    monkeypatch.setattr(updater.os, "geteuid", lambda: 1000)
    api = Api()
    assert api.call("wizard.dpi_plan")["status"] == "manual"
    assert checked == ["https://api.github.com/repos/bol-van/zapret2/releases/latest"]
    assert downloads == [], "План не должен скачивать архив без согласия"
    result = api.call("wizard.dpi_prepare", _consent())
    assert downloads == [f"{REPO}/download/{TAG}/{ASSET}"], "Ожидается одна загрузка без fallback"
    assert result["ok"] == (data == DATA)
    if result["ok"]:
        assert Path(result["archive"]).read_bytes() == DATA
    else:
        assert not list(tmp_path.iterdir())


@pytest.mark.parametrize("problem", ["prerelease", "asset", "sha256", "url", "network"])
def test_release_error_does_not_fall_back(inventory, monkeypatch, problem):
    release = _release()
    if problem == "prerelease":
        release["prerelease"] = True
    if problem == "asset":
        release["assets"][0]["name"] = f"zapret2-{TAG}-openwrt-embedded.tar.gz"
    if problem == "sha256":
        release["assets"][0]["digest"] = "sha256:1"
    if problem == "url":
        release["assets"][0]["browser_download_url"] = "https://example.org/archive"

    def fetch(_):
        if problem == "network":
            raise OSError("offline")
        return release

    monkeypatch.setattr(updater, "_fetch_json", fetch)
    monkeypatch.setattr(updater, "cached", lambda *_: pytest.fail("must not use cache"))
    plan = Api().call("wizard.dpi_plan")
    assert plan["status"] == "blocked" and "release" not in plan

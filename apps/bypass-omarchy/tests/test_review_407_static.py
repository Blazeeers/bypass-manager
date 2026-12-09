"""4.0.7: статические проверки ревью — polkit, контракт, guard, zapret2, net-rebuild.

Тесты не запускают полкит, не ставят пакеты и не трогают службы: они читают
поставленные файлы и держат узкие места, которые легко расширить случайно
(wildcard в polkit-правиле, незамеченный метод в контракте, потерянный код
возврата в сетевом worker'е).
"""

from __future__ import annotations

import json
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]

POLKIT_FILES = (
    REPO / "system" / "49-omavpn.rules",
    REPO / "docs" / "polkit" / "49-omavpn-resolved.rules",
)
CONTRACT = REPO / "docs" / "support" / "contract.json"
GUARD = REPO / "bin" / "omavpn-guard"
ZAPRET2 = REPO / "zapret" / "zapret2-strategy.sh"
NET_REBUILD = REPO / "bin" / "omavpn-net-rebuild"


def _text(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def test_polkit_allows_exactly_four_resolve1_actions() -> None:
    for path in POLKIT_FILES:
        text = _text(path)
        assert 'indexOf("org.freedesktop.resolve1.' not in text, path
        assert text.count('"org.freedesktop.resolve1.') == 4, path
        for action in (
            "org.freedesktop.resolve1.set-dns-servers",
            "org.freedesktop.resolve1.set-domains",
            "org.freedesktop.resolve1.set-default-route",
            "org.freedesktop.resolve1.revert",
        ):
            assert f'"{action}"' in text, (path, action)


def test_polkit_is_scoped_to_user_interface_and_session() -> None:
    for path in POLKIT_FILES:
        text = _text(path)
        assert 'action.lookup("interface") !== "omavpn0"' in text, path
        assert "subject.local" in text, path
        assert "subject.active" in text, path
        assert "set-llmnr" not in text, path
        assert "set-mdns" not in text, path
        assert "set-dnssec" not in text, path


def test_contract_lists_new_wizard_and_tgws_methods() -> None:
    contract = json.loads(_text(CONTRACT))
    assert "wizard.dpi_plan" in contract["rpc"]["read"]
    assert {"wizard.dpi_prepare", "wizard.vpn_setup", "tgws.stop"} <= set(
        contract["rpc"]["mutate"]
    )


def test_contract_classifies_new_methods() -> None:
    contract = json.loads(_text(CONTRACT))
    classification = contract["actions"]["classification"]
    assert classification["wizard.dpi_plan"]["level"] == "read_only"
    for action in ("wizard.dpi_prepare", "wizard.vpn_setup", "tgws.stop"):
        row = classification[action]
        assert row["level"] == "needs_confirmation", action
        assert str(row.get("note", "")).strip(), action


def test_guard_honours_omavpn_root() -> None:
    text = _text(GUARD)
    assert 'HOME_DIR="${OMAVPN_ROOT:-${HOME:?}}"' in text


def test_zapret2_preflight_checks_ytdlp_before_scan() -> None:
    text = _text(ZAPRET2)
    assert "command -v yt-dlp" in text
    assert "sudo pacman -S yt-dlp" in text
    # Preflight стоит в run() до вызова подбора, а не только в verify_direct.
    assert text.index("sudo pacman -S yt-dlp") < text.index('scan_and_apply "$key"')


def test_net_rebuild_propagates_restart_failure() -> None:
    text = _text(NET_REBUILD)
    assert 'if [ "$rc" -ne 0 ]' in text
    assert 'exit "$rc"' in text

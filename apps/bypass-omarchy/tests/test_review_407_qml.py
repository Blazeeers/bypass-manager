"""Статические проверки QML по замечаниям ревью 4.0.7.

QML здесь не запускается (qmllint в системе нет): тесты читают поставляемые
файлы и требуют конкретных правок. Это страховка от откатов:

* ProfilesPage сообщает pending_apply/requires_restart после тумблера профиля;
* SettingsPage шлёт ``youtube.via_vpn`` параметр ``value`` (не ``via_vpn``);
* Backend сбрасывает ``job`` при разрыве, иначе VpnCard навсегда busy;
* VpnCard не теряет выбор региона, сделанный во время загрузки серверов;
* AppPanel подключает ``settingsRequested`` «Главной» к вкладке настроек;
* NetworkMap умеет «показать все» по строке-сводке;
* PanelV4 берёт id из manifest и реализует quietBar;
* в манифестах нет мёртвого переключателя autoconnect.
"""

from __future__ import annotations

import json
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
PLUGIN = REPO_ROOT / "shell-plugin" / "bypass-status"


def _text(rel: str) -> str:
    return (PLUGIN / rel).read_text(encoding="utf-8")


def _function_block(text: str, marker: str) -> str:
    """Тело функции от ``marker`` до первого закрытия на уровне отступа 2."""
    start = text.index(marker)
    return text[start:text.index("\n  }", start)]


def test_profiles_toggle_reports_pending_apply():
    block = _function_block(_text("pages/ProfilesPage.qml"), "function toggleProfile")
    assert "pending_apply" in block, "ProfilesPage: нет проверки pending_apply"
    assert "requires_restart" in block, "ProfilesPage: нет проверки requires_restart"
    assert "применится при перезапуске VPN" in block
    assert "включён" in block
    assert "выключен" in block


def test_settings_youtube_switch_sends_value_param():
    text = _text("pages/SettingsPage.qml")
    assert "params = { value: value === true }" in text
    assert "via_vpn: value" not in text, "youtube.via_vpn ждёт value, не via_vpn"


def test_backend_clears_job_on_disconnect():
    block = _function_block(_text("components/Backend.qml"), "function _clearDisconnectedState")
    assert "root.job = null" in block, "после разрыва job остаётся running"


def test_vpncard_queues_profile_selected_while_loading():
    text = _text("components/VpnCard.qml")
    assert "property int queuedProfile" in text
    block = _function_block(text, "function loadNodes")
    assert "root.queuedProfile = index" in block, "выбор региона во время загрузки теряется"
    assert "root.loadNodes(queued" in block, "отложенный регион не догружается"


def test_apppanel_wires_dashboard_settings_signal():
    text = _text("components/AppPanel.qml")
    start = text.index("dashboardPage: Component")
    block = text[start:text.index("\n  }", start)]
    assert "onSettingsRequested" in block, "клик «есть обновления» не ведёт в настройки"


def test_networkmap_show_all_expands_branch():
    text = _text("components/NetworkMap.qml")
    assert "property var showAll" in text
    assert "function toggleShowAll" in text
    assert "root.toggleShowAll" in text, "строка-сводка не раскрывает ветку"


def test_panelv4_uses_manifest_id_and_quiet_bar():
    text = _text("PanelV4.qml")
    assert 'moduleName: "io.github.blazeeers.omavpn"' in text
    assert "blazeers.omavpn.v4" not in text
    assert 'setting("quietBar"' in text


def test_manifests_have_only_quiet_bar_switch():
    paths = [REPO_ROOT / "manifest.json", PLUGIN / "manifest.json"]
    for path in paths:
        data = json.loads(path.read_text(encoding="utf-8"))
        widget = data["barWidget"]
        keys = [item["key"] for item in widget["schema"]]
        assert keys == ["quietBar"], f"{path.name}: schema={keys}"
        assert "autoconnect" not in widget.get("defaults", {}), path.name


def test_profiles_delete_reports_pending_apply():
    block = _function_block(_text("pages/ProfilesPage.qml"), "function confirmDelete")
    assert "pending_apply" in block
    assert "requires_restart" in block
    assert "при перезапуске VPN" in block


def test_settings_import_reports_pending_apply():
    block = _function_block(_text("pages/SettingsPage.qml"), "function importSettings")
    assert "pending_apply" in block
    assert "requires_restart" in block
    assert "при перезапуске VPN" in block


def test_settings_export_can_include_subscription_behind_toggle():
    text = _text("pages/SettingsPage.qml")
    block = _function_block(text, "function exportSettings")
    assert "include_secrets: root.transferSecrets" in block
    assert "warnings" in block
    assert 'title: "Включить адрес подписки"' in text
    assert "property bool transferSecrets" in text
    # Тумблер включён по умолчанию не должен быть: это ключ доступа.
    assert "property bool transferSecrets: false" in text

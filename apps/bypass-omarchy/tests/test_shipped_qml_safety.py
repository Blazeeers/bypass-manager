"""Поставляемый QML не скачивает и не запускает код сам.

Легаси `shell-plugin/bypass-status/Panel.qml` умел `bash -lc` + curl с
raw.githubusercontent.com и запускал скачанный omavpn-updater. Этот файл удалён;
тест сторожит, чтобы загрузка не вернулась в тот набор QML, который реально
копируется в ~/.config/omarchy/plugins (install.sh и update_widget).
"""

from __future__ import annotations

import json
import re
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
PLUGIN = REPO_ROOT / "shell-plugin" / "bypass-status"
INSTALL = REPO_ROOT / "install.sh"
TELEGRAM_CARD = PLUGIN / "components" / "TelegramCard.qml"
DEMO_SHELL = PLUGIN / "demo" / "shell.qml"
NETWORK_MAP = PLUGIN / "components" / "NetworkMap.qml"

# Исполняемая загрузка/запуск из сети, которых в поставляемом QML быть не должно.
FORBIDDEN_MARKERS = ("bash -lc", "raw.githubusercontent.com", "omavpn-updater")


def _shipped_qml() -> list[Path]:
    files = [PLUGIN / "PanelV4.qml"]
    for sub in ("components", "pages"):
        files.extend(sorted((PLUGIN / sub).glob("*.qml")))
    return files


def test_shipped_qml_has_no_runtime_download_or_shell_launch():
    assert _shipped_qml(), "не найдены поставляемые QML-файлы"
    offenders = []
    for path in _shipped_qml():
        text = path.read_text(encoding="utf-8")
        for marker in FORBIDDEN_MARKERS:
            if marker in text:
                offenders.append(f"{path.relative_to(REPO_ROOT)}: {marker}")
    assert not offenders, "в поставляемом QML осталась загрузка/запуск: " + ", ".join(offenders)


def test_legacy_panel_is_gone_and_install_sh_does_not_copy_it():
    assert not (PLUGIN / "Panel.qml").exists(), "легаси Panel.qml вернулся в дерево"
    text = INSTALL.read_text(encoding="utf-8")
    assert "PanelV4.qml" in text, "install.sh должен ставить PanelV4.qml"
    assert "Panel.qml" not in text, "install.sh не должен упоминать/копировать легаси Panel.qml"


def test_manifest_entry_point_exists_in_shipped_tree():
    manifest = json.loads((REPO_ROOT / "manifest.json").read_text(encoding="utf-8"))
    entry = manifest["entryPoints"]["barWidget"]
    assert entry == "PanelV4.qml"
    assert (PLUGIN / entry).is_file(), f"входа {entry} нет в shell-plugin/bypass-status"


def test_telegram_card_uses_current_ports_and_links():
    """Карточка и демо: SOCKS5 — 10808, Bot API — 10810, без старого 10818."""
    for path in (TELEGRAM_CARD, DEMO_SHELL):
        text = path.read_text(encoding="utf-8")
        rel = path.relative_to(REPO_ROOT)
        assert "10818" not in text, f"{rel}: остался старый порт 10818"
        for marker in ("10808", "10810", "HTTPS_PROXY", "tg://socks",
                       "auto_switch_hint"):
            assert marker in text, f"{rel}: нет {marker}"


def test_telegram_card_reads_new_fields_with_safe_fallbacks():
    """Старый агент без C3 не должен ломать карточку пустыми полями."""
    text = TELEGRAM_CARD.read_text(encoding="utf-8")
    for field in ("socks_url", "api_proxy", "api_env", "auto_switch_hint",
                  "client"):
        assert f"cfg.{field}" in text, f"TelegramCard.qml: не читает {field}"
    # Порт и вход Bot API имеют локальные значения по умолчанию.
    assert "10808" in text and "10810" in text


def test_telegram_card_keeps_secret_out_of_visible_note():
    """В copyNote нет значения секрета: только факт и литералы."""
    text = TELEGRAM_CARD.read_text(encoding="utf-8")
    # Конфиг секрет не несёт: только признак secret_configured.
    assert not re.search(r"cfg\.secret(?![_a-z])", text), "cfg.secret в карточке"
    for line in text.splitlines():
        if "copyNote =" not in line:
            continue
        assert not re.search(r"copyNote\s*=[^=]*\+\s*[^\"']*secret", line), line
        assert "String(secret" not in line and "root.secret +" not in line, line
    # Полный ключ приходит только отдельным методом по кнопке.
    assert 'Backend.invoke("telegram.secret"' in text
    assert 'Backend.invoke("telegram.config"' in text


def test_network_map_uses_additive_telegram_via_in_label():
    """Подпись Telegram уточняется фактическим путём, клики и ветки не меняются."""
    text = NETWORK_MAP.read_text(encoding="utf-8")
    assert "netmap.telegram_via" in text
    assert 'root.invoke("telegram.mode"' in text, "клик по Telegram изменился"
    assert "effectivePath(ti" in text


def test_both_preset_switches_report_pending_apply():
    """Главная и Настройки одинаково сообщают, что сценарий ждёт перезапуска.

    API отвечает ``pending_apply``/``requires_restart``, когда живой TUN ещё
    работает по прежней конфигурации. Оба обработчика обязаны показать это,
    а не подтверждать смену маршрута.
    """
    handlers = {
        "pages/SettingsPage.qml": "function applyPreset",
        "components/PresetChips.qml": "function apply",
    }
    for rel, marker in handlers.items():
        text = (PLUGIN / rel).read_text(encoding="utf-8")
        start = text.index(marker)
        block = text[start:text.index("\n  }", start)]
        assert "pending_apply" in block, f"{rel}: нет проверки pending_apply"
        assert "requires_restart" in block, f"{rel}: нет проверки requires_restart"
        assert "применится при перезапуске VPN" in block, rel
        assert "» применён" in block, rel

"""Панель мастера: «Позже» переживает перезапуск, подписка подставляется.

Проверяем поставляемый QML статически: без quickshell эти сценарии иначе
проверить нечем, а регресс ровно в этих местах и был — экран возвращался после
каждого рестарта оболочки.
"""

from __future__ import annotations

from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
PLUGIN = REPO / "shell-plugin" / "bypass-status"
APPPANEL = PLUGIN / "components" / "AppPanel.qml"
WIZARD = PLUGIN / "components" / "Wizard.qml"


def _text(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def test_apppanel_opens_wizard_only_when_agent_suggests():
    text = _text(APPPANEL)
    # Решение агента (с учётом настроенного профиля и отсрочки) — основной путь.
    assert "wizardState.suggested" in text
    assert "wizardSuggested" in text
    assert "opened: root.wizardOpen || (root.wizardSuggested" in text
    # Старый агент без suggested не должен ломать панель.
    assert "wizardState.needed === true" in text


def test_wizard_postpone_persists_snooze():
    text = _text(WIZARD)
    assert "Backend.invoke(\"wizard.later\"" in text
    assert "function postpone()" in text
    # Кнопка «Позже» идёт через postpone, а не просто закрывает экран.
    assert "onClicked: root.postpone()" in text


def test_wizard_prefills_saved_subscription():
    text = _text(WIZARD)
    assert "Backend.invoke(\"vpn.subscription.get\"" in text
    assert "function loadSubscription()" in text
    assert "root.loadSubscription()" in text

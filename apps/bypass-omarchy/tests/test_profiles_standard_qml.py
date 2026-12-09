"""Подвкладка «Стандартные» в «Профилях»: статическая страховка QML.

QML здесь не запускается: qmllint в системе нет, а PanelWindow в offscreen
падает. Тест читает поставляемые файлы и сторожит контракт:

* у «Профилей» две подвкладки, «Стандартные» открываются по умолчанию, а
  блоки «Мои» (карточки, форма, экспорт) не потеряны и скрыты через visible;
* «Стандартные» зовут ровно пять методов агента — youtube.via_vpn,
  discord.via, telegram.mode, refilter.on и refilter.off — и ни одного лишнего;
* значения по умолчанию совпадают с config.py: Telegram auto, YouTube через
  обход DPI, Discord через zapret, Re:filter включён;
* карточка Telegram API — только статус: без выключателя, с портом 10810;
* AppPanel и демо передают snapshot в ProfilesPage, components/qmldir знает
  новый тип.

Секретов в этих файлах быть не должно: ни чтения, ни печати.
"""

from __future__ import annotations

import re
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
PLUGIN = REPO_ROOT / "shell-plugin" / "bypass-status"
PAGE = PLUGIN / "pages" / "ProfilesPage.qml"
ROUTES = PLUGIN / "components" / "StandardRoutes.qml"
APPPANEL = PLUGIN / "components" / "AppPanel.qml"
DEMO = PLUGIN / "demo" / "shell.qml"
QMLDIR = PLUGIN / "components" / "qmldir"

#: Методы агента, которые «Стандартные» имеют право звать.
EXPECTED_METHODS = {
    "youtube.via_vpn",
    "discord.via",
    "telegram.mode",
    "refilter.on",
    "refilter.off",
}


def _text(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def _block(text: str, marker: str, closing: str = "\n  }") -> str:
    """Кусок от marker до первого закрытия на нужном отступе."""
    start = text.index(marker)
    return text[start:text.index(closing, start)]


# --- «Профили»: подвкладки и содержимое «Мои» -----------------------------

def test_profiles_page_defaults_to_standard_subtab():
    text = _text(PAGE)
    assert 'property string view: "standard"' in text, (
        "ProfilesPage: нет view со значением standard по умолчанию"
    )
    assert '{ value: "standard", label: "Стандартные" }' in text
    assert '{ value: "mine", label: "Мои" }' in text


def test_standard_routes_only_visible_on_standard_subtab():
    text = _text(PAGE)
    block = _block(text, "StandardRoutes {", "\n    }")
    assert "visible: root.view === \"standard\"" in block, (
        "StandardRoutes не привязан к подвкладке «Стандартные»"
    )
    assert "snapshot: root.snapshot" in block


def test_mine_blocks_are_kept_but_hidden():
    text = _text(PAGE)
    # Прежнее содержимое «Мои» не удалено: карточка, форма, экспорт, кнопки.
    assert "ProfileCard {" in text, "из «Мои» пропала карточка профиля"
    assert '"Экспорт/Импорт"' in text, "из «Мои» пропала кнопка экспорта"
    assert "root.formOpen" in text, "из «Мои» пропала форма профиля"
    assert "root.transferOpen" in text, "из «Мои» пропал экспорт/импорт"
    # И спрятано от «Стандартных»: минимум кнопки, шаблоны, форма, экспорт,
    # категории, пустое состояние и делегаты списка.
    assert text.count('root.view === "mine"') >= 8, (
        "блоки «Мои» не закрыты видимостью по подвкладке"
    )
    assert re.search(
        r'visible: root\.view === "mine" && root\.formOpen', text
    ), "форма профиля видна на «Стандартных»"
    assert re.search(
        r'visible: root\.view === "mine" && root\.transferOpen', text
    ), "экспорт виден на «Стандартных»"
    assert re.search(
        r'visible: root\.view === "mine"', text[text.index("delegate: ProfileCard"):]
    ), "карточки профилей видны на «Стандартных»"


# --- «Стандартные»: методы и значения по умолчанию ------------------------

def test_standard_routes_calls_exactly_five_agent_methods():
    text = _text(ROUTES)
    # Все вызовы идут через один run(), а он — через один Backend.invoke.
    assert text.count("Backend.invoke(") == 1, (
        "в StandardRoutes больше одного места вызова Backend"
    )
    calls = re.findall(r"root\.run\(([^,\n]+)", text)
    assert len(calls) == 4, calls
    methods = set(re.findall(r'"([a-z]+\.[a-z_]+)"', " ".join(calls)))
    assert methods == EXPECTED_METHODS, methods
    # Запасные маршруты/профили/сценарии этот слой не трогает.
    for forbidden in ("route.set", "route.unset", "profile.apply",
                      "preset.apply", "telegram.secret"):
        assert f'"{forbidden}"' not in text, f"лишний вызов {forbidden}"


def test_standard_routes_defaults_match_config():
    text = _text(ROUTES)
    # Telegram: настройка из telegram_path.setting, иначе auto.
    assert 'String(root.tgPath.setting || "auto")' in text
    # YouTube: намерение из snapshot; по умолчанию обход DPI (false).
    assert "root.intent.youtube_via_vpn === true" in text
    # Discord: намерение из snapshot, иначе zapret.
    assert 'String(root.intent.discord_via || "zapret")' in text
    # Re:filter: декларация intent, затем фактическое refilter.enabled, иначе вкл.
    assert "root.intent.blocked_list_enabled" in text
    assert "root.refilter.enabled" in text
    block = _block(text, "readonly property bool blockedOn")
    assert "return true" in block, "у Re:filter нет включённого значения по умолчанию"


def test_telegram_api_card_has_no_switch_and_names_port():
    text = _text(ROUTES)
    assert '"telegram_api"' in text, "статус Telegram API не читается из health"
    assert "10810" in text, "карточка Telegram API не называет порт 10810"
    assert "switchable: false" in text, "у Telegram API есть выключатель"
    assert 'badge: "всегда включён"' in text
    # Переключатель один на всех и скрыт у карточки без switchable.
    assert "visible: card.switchable" in text
    api = _block(text, 'title: "Telegram API"', "\n    }")
    assert "onPicked" not in api, "карточка Telegram API умеет переключаться"
    assert "model:" not in api, "у карточки Telegram API есть варианты режима"


# --- Подключение: панель, демо, qmldir ------------------------------------

def test_apppanel_and_demo_pass_snapshot_to_profiles():
    panel = _text(APPPANEL)
    block = _block(panel, "readonly property Component profilesPage")
    assert "ProfilesPage {" in block
    assert "snapshot: root.snapshot" in block, "AppPanel не передаёт snapshot"

    demo = _text(DEMO)
    block = _block(demo, "readonly property Component profilesPage")
    assert "snapshot: root.shown" in block, "демо не передаёт снимок"
    # Демо-снимок должен кормить карточки: intent, telegram_path, health.
    assert "intent:" in demo and "telegram_path:" in demo
    assert "telegram_api" in demo


def test_qmldir_knows_standard_routes():
    assert "StandardRoutes 1.0 StandardRoutes.qml" in _text(QMLDIR)


# --- Секреты --------------------------------------------------------------

def test_standard_routes_do_not_touch_secrets():
    for path in (PAGE, ROUTES):
        text = _text(path)
        assert "secret" not in text.lower(), (
            f"{path.relative_to(REPO_ROOT)}: упоминает секрет"
        )
        assert "telegram.secret" not in text

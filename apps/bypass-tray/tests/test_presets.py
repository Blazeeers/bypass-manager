"""Тесты сценариев настроек: чистые функции + flow чипов с фейковым self —
без Tk-окон и без файлов.

D-050 (решение владельца 10.12.2026): первый слой делегирован ядру
единого контракта «чистота + снимок» — apply возвращает план
``{ok, id, title, values, changed, settings}`` (переданный cfg не меняется;
неизвестный id — ``PresetError``); active — по снимку
``scenario_snapshot`` (``{id, active, changed, changed_keys, values}``).
Пины старого контракта (тот же объект при неизвестном id; matching-active)
переписаны под единый контракт. ChipFlowTests пиннит прикладной flow
(D-050): pending-снимок клика, подсветку по снимку, журнал.

Запуск: ``python -m unittest discover -s tests -p "test_*.py"``.
"""

from __future__ import annotations

import copy
import sys
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_tray import config, presets  # noqa: E402

#: Что каждый сценарий обязан дать на выходе. Записано здесь руками, а не
#: взято из PRESETS: иначе тест подтверждал бы сам себя.
EXPECTED = {
    "zapret": {"routing_mode": "blocked", "youtube_via_vpn": False,
               "blocked_list_enabled": True},
    "vpn": {"routing_mode": "all", "youtube_via_vpn": True,
            "blocked_list_enabled": False},
    "telegram": {"routing_mode": "blocked", "youtube_via_vpn": False,
                 "blocked_list_enabled": False},
    "max": {"routing_mode": "all", "youtube_via_vpn": True,
            "blocked_list_enabled": True},
}

SCENARIO_KEYS = {"routing_mode", "youtube_via_vpn", "blocked_list_enabled"}

#: Конфиг с «чужими» ключами: сценарий не должен их терять или менять.
USER_CFG = {
    "routing_mode": "blocked",
    "youtube_via_vpn": False,
    "blocked_list_enabled": True,
    "xray_routes": {"x.com": "proxy", "steam.com": "direct"},
    "xray_links": ["vless://user@host:443#server"],
    "networks": {"8.8.8.8": "server-1"},
    "xray_port": 10818,
}


class PresetShapeTests(unittest.TestCase):
    """Список сценариев: id, ключи, значения."""

    def test_ids_are_unique_and_cover_expected(self) -> None:
        ids = [preset["id"] for preset in presets.PRESETS]
        self.assertEqual(len(ids), len(set(ids)))
        self.assertEqual(set(ids), set(EXPECTED))

    def test_values_use_only_real_default_keys(self) -> None:
        known = set(config.DEFAULTS)
        for preset in presets.PRESETS:
            with self.subTest(preset=preset["id"]):
                self.assertEqual(set(preset["values"]) - known, set())
                self.assertTrue(preset["title"])
                self.assertTrue(preset["hint"])

    def test_every_preset_has_full_triple(self) -> None:
        # Полный набор — залог того, что active() не путает сценарии.
        for preset in presets.PRESETS:
            with self.subTest(preset=preset["id"]):
                self.assertEqual(set(preset["values"]), SCENARIO_KEYS)


class ApplyTests(unittest.TestCase):
    """``apply`` — чистая (D-050): план со «settings», чужие ключи как есть."""

    def test_each_preset_applies_expected_values(self) -> None:
        for preset_id, expected in EXPECTED.items():
            with self.subTest(preset=preset_id):
                plan = presets.apply(dict(config.DEFAULTS), preset_id)
                for key, value in expected.items():
                    self.assertEqual(plan["settings"][key], value)

    def test_apply_returns_new_dict_without_mutating_input(self) -> None:
        source = {key: value for key, value in USER_CFG.items()}
        before = copy.deepcopy(source)
        plan = presets.apply(source, "vpn")
        self.assertIsNot(plan["settings"], source)
        self.assertEqual(source, before)

    def test_apply_keeps_routes_links_and_networks(self) -> None:
        plan = presets.apply(dict(USER_CFG), "telegram")
        merged = plan["settings"]
        self.assertEqual(merged["xray_routes"], USER_CFG["xray_routes"])
        self.assertEqual(merged["xray_links"], USER_CFG["xray_links"])
        self.assertEqual(merged["networks"], USER_CFG["networks"])
        self.assertEqual(merged["xray_port"], USER_CFG["xray_port"])

    def test_unknown_id_raises_preset_error(self) -> None:
        # D-050: раньше — тот же объект cfg («не применено»); теперь —
        # PresetError, cfg не тронут.
        source = dict(USER_CFG)
        before = copy.deepcopy(source)
        for preset_id in ("", None, "no-such", "нет"):
            with self.subTest(preset_id=preset_id):
                with self.assertRaises(presets.PresetError):
                    presets.apply(source, preset_id)
        self.assertEqual(source, before)

    def test_id_is_stripped(self) -> None:
        plan = presets.apply(dict(USER_CFG), "  vpn ")
        self.assertEqual(plan["settings"]["routing_mode"], "all")

    def test_apply_does_not_write_files(self) -> None:
        # Запись остаётся за кнопкой «Сохранить»: сценарий её не вызывает.
        with mock.patch.object(config, "save_config",
                               side_effect=AssertionError("нельзя писать")):
            presets.apply(dict(USER_CFG), "max")

    def test_plan_shape_and_snapshot(self) -> None:
        plan = presets.apply(dict(USER_CFG), "max")
        self.assertEqual(set(plan), {"ok", "id", "title", "values",
                                     "changed", "settings"})
        self.assertTrue(plan["ok"])
        self.assertEqual(plan["id"], "max")
        self.assertEqual(plan["title"], "Максимум обхода")
        self.assertEqual(plan["values"], EXPECTED["max"])
        self.assertEqual(plan["settings"]["scenario_snapshot"],
                         EXPECTED["max"])

    def test_apply_purity_is_literal(self) -> None:
        # Чистота буквально: ни одного изменения во входном cfg.
        source = dict(USER_CFG)
        before = copy.deepcopy(source)
        presets.apply(source, "zapret")
        presets.apply(source, "max")
        self.assertEqual(source, before)


class ActiveTests(unittest.TestCase):
    """``active`` (D-050): по снимку ``scenario_snapshot``."""

    def test_active_after_apply(self) -> None:
        for preset_id in EXPECTED:
            with self.subTest(preset=preset_id):
                plan = presets.apply(dict(config.DEFAULTS), preset_id)
                self.assertEqual(presets.active(plan["settings"])["id"],
                                 preset_id)

    def test_active_without_snapshot_is_empty(self) -> None:
        # Сам по себе совпадающий набор значений — НЕ «применённый
        # сценарий» (в отличие от старого matching-active).
        self.assertEqual(presets.active(dict(config.DEFAULTS))["id"], "")
        self.assertEqual(presets.active({})["id"], "")
        self.assertFalse(presets.active(dict(config.DEFAULTS))["active"])

    def test_active_changed_keys_after_manual_edit(self) -> None:
        # Снимок есть, значение поменяно руками: сценарий не слетает,
        # «изменено вручную» — честно.
        plan = presets.apply(dict(config.DEFAULTS), "vpn")
        cfg = plan["settings"]
        cfg["routing_mode"] = "blocked"
        found = presets.active(cfg)
        self.assertEqual(found["id"], "vpn")
        self.assertTrue(found["changed"])
        self.assertEqual(found["changed_keys"], ["routing_mode"])

    def test_active_tolerates_bad_values(self) -> None:
        for cfg in (None, [], "blocked", 42):
            with self.subTest(cfg=cfg):
                self.assertEqual(presets.active(cfg)["id"], "")
        # Битый снимок — «сценария нет», ничего не бросает.
        self.assertEqual(presets.active({"scenario_snapshot": "мусор"})["id"],
                         "")

    def test_active_normalises_snapshot_mode(self) -> None:
        # Нормализация живёт в сравнении снимка с каталогом.
        cfg = {"scenario_snapshot": {"routing_mode": "  ALL ",
                                     "youtube_via_vpn": True,
                                     "blocked_list_enabled": False}}
        self.assertEqual(presets.active(cfg)["id"], "vpn")

    def test_title_for_known_and_unknown(self) -> None:
        self.assertEqual(presets.title("vpn"), "Всё через VPN")
        self.assertEqual(presets.title("no-such"), "")


class ChipFlowTests(unittest.TestCase):
    """Flow кликов по чипам settings_ui (D-050: pending-снимок, подсветка
    по снимку). Tk-окно не создаётся: методы вызываются с фейковым self
    (``SettingsPage.__new__`` — ``__init__`` обходится)."""

    class _Segment:
        def __init__(self, value: str) -> None:
            self.value = value

        def get(self) -> str:
            return self.value

        def set(self, value: str) -> None:
            self.value = value

    class _Toggle:
        def __init__(self, value: bool) -> None:
            self.value = value

        def get(self) -> bool:
            return self.value

        def set(self, value: bool) -> None:
            self.value = value

    class _Button:
        def __init__(self) -> None:
            self.kinds: list[str] = []

        def set_kind(self, kind: str) -> None:
            self.kinds.append(kind)

    class _Status:
        def __init__(self) -> None:
            self.text: str | None = None

        def configure(self, text=None, **kwargs) -> None:  # noqa: ANN001
            if text is not None:
                self.text = text

    def _ui(self, cfg: dict | None = None, pending: dict | None = None,
            form: tuple = ("blocked", False, True)):
        from bypass_tray.settings_ui import SettingsPage

        routing, youtube, blocked = form
        ui = SettingsPage.__new__(SettingsPage)
        ui.controller = mock.Mock(cfg=cfg if cfg is not None else {})
        ui.routing_segment = self._Segment(routing)
        ui.toggles = {"youtube": self._Toggle(youtube)}
        ui.blocked_toggle = self._Toggle(blocked)
        ui.preset_buttons = {pid: self._Button() for pid in EXPECTED}
        ui.preset_status = self._Status()
        ui.theme = mock.Mock(text_faint="#0", text_dim="#1")
        ui._preset_pending_snapshot = pending
        return ui

    def test_pending_snapshot_wins_over_saved(self) -> None:
        ui = self._ui(
            cfg={"scenario_snapshot": dict(EXPECTED["zapret"])},
            pending=dict(EXPECTED["vpn"]))
        state = ui._preset_state()
        self.assertEqual(state["scenario_snapshot"], EXPECTED["vpn"])

    def test_saved_snapshot_used_without_pending(self) -> None:
        ui = self._ui(cfg={"scenario_snapshot": dict(EXPECTED["max"])})
        state = ui._preset_state()
        self.assertEqual(state["scenario_snapshot"], EXPECTED["max"])

    def test_chip_highlight_from_pending(self) -> None:
        ui = self._ui(pending=dict(EXPECTED["vpn"]))
        ui._refresh_preset_chips()
        self.assertEqual(ui.preset_buttons["vpn"].kinds[-1], "primary")
        self.assertEqual(ui.preset_buttons["zapret"].kinds[-1], "secondary")

    def test_apply_chip_sets_pending_and_updates_form(self) -> None:
        from bypass_tray import activity

        ui = self._ui(form=("blocked", False, True))  # форма == «zapret»
        with mock.patch.object(activity, "log") as log_mock:
            ui._apply_preset("vpn")
        log_mock.assert_called_once()
        self.assertEqual(ui._preset_pending_snapshot, EXPECTED["vpn"])
        self.assertEqual(ui.routing_segment.get(), "all")
        self.assertTrue(ui.toggles["youtube"].get())
        self.assertFalse(ui.blocked_toggle.get())
        self.assertEqual(ui.preset_buttons["vpn"].kinds[-1], "primary")

    def test_apply_same_values_skips_journal_keeps_pending(self) -> None:
        from bypass_tray import activity

        ui = self._ui(form=("blocked", False, True))  # форма == «zapret»
        with mock.patch.object(activity, "log") as log_mock:
            ui._apply_preset("zapret")
        # Тот же набор в форме — в журнал не пишем; но клик был:
        # pending живёт, чип подсвечен.
        log_mock.assert_not_called()
        self.assertEqual(ui._preset_pending_snapshot, EXPECTED["zapret"])
        self.assertEqual(ui.preset_buttons["zapret"].kinds[-1], "primary")

    def test_apply_unknown_id_does_not_crash(self) -> None:
        ui = self._ui()
        ui._apply_preset("no-such")  # PresetError — глотаем, форму не роняем
        self.assertIsNone(ui._preset_pending_snapshot)

    # ---- «Сохранить»: pending-снимок → cfg (D-050) -------------------------

    class _Var:
        def __init__(self, value) -> None:
            self.value = value

        def get(self):
            return self.value

    def _save_ui(self, cfg: dict | None = None, pending: dict | None = None,
                 form: tuple = ("blocked", False, True)):
        from bypass_tray.settings_ui import SettingsPage

        routing, youtube, blocked = form
        ui = SettingsPage.__new__(SettingsPage)
        ui.controller = mock.Mock(
            cfg=dict(config.DEFAULTS) if cfg is None else dict(cfg))
        ui.controller.restart_proxy = None
        ui.controller.apply_theme = None
        ui.controller.proxy = None
        ui.routing_segment = self._Segment(routing)
        ui.theme_segment = self._Segment("dark")
        ui.toggles = {"youtube": self._Toggle(youtube)}
        ui.blocked_toggle = self._Toggle(blocked)
        ui.vars = {
            "xray_subscription": self._Var(""),
            "xray_port": self._Var(""),
            "xray_system_proxy": self._Var(True),
            "xray_stream_fallback": self._Var(True),
            "zapret_dir": self._Var(""),
            "tgws_exe": self._Var(""),
        }
        ui.entries = {}
        ui.links_text = mock.Mock()
        ui.links_text.get.return_value = ""
        ui.rules = {}
        ui.rule_servers = {}
        ui._saved_rules = None
        ui._saved_rule_servers = None
        ui.health_items = []
        ui.preset_buttons = {pid: self._Button() for pid in EXPECTED}
        ui.preset_status = self._Status()
        ui.progress_label = mock.Mock()
        ui.theme = mock.Mock(ok="#2", warn="#3", text_faint="#0",
                             text_dim="#1")
        ui._preset_pending_snapshot = pending
        ui.reload = mock.Mock()
        return ui

    @staticmethod
    def _scenario_logs(log_mock) -> list[str]:
        return [call.args[0] for call in log_mock.call_args_list
                if str(call.args[0]).startswith("сценарий:")]

    def test_save_writes_pending_snapshot_to_cfg(self) -> None:
        from bypass_tray import activity

        ui = self._save_ui(pending=dict(EXPECTED["vpn"]),
                           form=("all", True, False))
        with mock.patch.object(config, "save_config",
                               return_value=True) as save_mock, \
                mock.patch.object(activity, "log") as log_mock:
            ok = ui._save()
        self.assertTrue(ok)
        saved = save_mock.call_args[0][0]
        # Снимок клика попал в cfg; pending очищен.
        self.assertEqual(saved["scenario_snapshot"], EXPECTED["vpn"])
        self.assertIsNone(ui._preset_pending_snapshot)
        # Тост: сценарий сменился (было «» — стало «vpn»).
        self.assertEqual(self._scenario_logs(log_mock),
                         ["сценарий: Всё через VPN — сохранён"])

    def test_save_keeps_existing_snapshot_without_pending(self) -> None:
        from bypass_tray import activity

        cfg = dict(config.DEFAULTS)
        cfg["scenario_snapshot"] = dict(EXPECTED["max"])
        ui = self._save_ui(cfg=cfg, pending=None, form=("all", True, True))
        with mock.patch.object(config, "save_config",
                               return_value=True) as save_mock, \
                mock.patch.object(activity, "log") as log_mock:
            ui._save()
        saved = save_mock.call_args[0][0]
        # Снимок в cfg был, клика не было — снимок сохраняется, тоста нет.
        self.assertEqual(saved["scenario_snapshot"], EXPECTED["max"])
        self.assertEqual(self._scenario_logs(log_mock), [])


if __name__ == "__main__":
    unittest.main()

"""Делегирование мастера и сценариев в ядро (4J/4K, подшаг 5F).

Пиннится: (1) дрейф констант приложения и ядра — ``STEPS``/``SKIPPABLE``/
``SCHEMA`` и ``SCENARIOS``/предупреждение: побайтовые копии, разъезд
недопустим; (2) шов ``DEFAULTS``: список ``changed`` для пустого конфига
посчитан руками по ``DEFAULTS`` (при потере шва — ``None`` вместо
``DEFAULTS`` — список менялся бы); (3) проводка: прикладные функции равны
ядерным атомам на одинаковом входе.
"""

from __future__ import annotations

import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_tray import config, presets, wizard  # noqa: E402

from bypass_manager.core.domain import presets as core_presets  # noqa: E402
from bypass_manager.core.domain import wizard as core_wizard  # noqa: E402


class ConstantsDriftTests(unittest.TestCase):
    """Константы приложения и ядра не должны разъезжаться."""

    def test_wizard_constants_match_core(self) -> None:
        self.assertEqual(wizard.STEPS, core_wizard.STEPS)
        self.assertEqual(wizard.SKIPPABLE, core_wizard.SKIPPABLE)
        self.assertEqual(wizard.SCHEMA, core_wizard.TRAY_SCHEMA)

    def test_scenario_constants_match_core(self) -> None:
        self.assertEqual(presets.SCENARIOS, core_presets.TRAY_SCENARIOS)
        self.assertEqual(presets.ZAPRET_MISSING_WARNING,
                         core_presets.TRAY_ZAPRET_MISSING_WARNING)

    def test_first_layer_catalog_matches_core(self) -> None:
        # Первый слой (5G.3/D-050): каталог приложения == ядерный TRAY_PRESETS.
        self.assertEqual(presets.PRESETS, core_presets.TRAY_PRESETS)


class DefaultsSeamTests(unittest.TestCase):
    """Список ``changed`` для пустого конфига считается из ``DEFAULTS``."""

    def test_empty_cfg_max_changed(self) -> None:
        # DEFAULTS: routing_mode=blocked, youtube_via_vpn=False,
        # tun_enabled=False, blocked_list_enabled=True (совпадает с «max» —
        # не меняется); «max» требует all/True/True.
        result = presets.apply_scenario({}, "max")
        self.assertEqual(result["changed"],
                         ["routing_mode", "tun_enabled", "youtube_via_vpn"])

    def test_empty_cfg_games_changed(self) -> None:
        # «games» отличается от DEFAULTS только игровым фильтром.
        result = presets.apply_scenario({}, "games")
        self.assertEqual(result["changed"],
                         ["game_filter_mode", "game_filter_tcp",
                          "game_filter_udp"])

    def test_empty_cfg_just_changed_empty(self) -> None:
        # «just» полностью совпадает с DEFAULTS.
        result = presets.apply_scenario({}, "just")
        self.assertEqual(result["changed"], [])

    def test_first_layer_changed_empty_cfg(self) -> None:
        # Первый слой (5G.3/D-050): пустой cfg — недостающие ключи берёт
        # DEFAULTS. DEFAULTS (blocked/False/True) против «vpn» (all/True/
        # False) — изменены ВСЕ три ключа (порядок — канонический, по
        # values каталога; сортировка — только сценарный слой 4K). Без
        # шва (None) blocked_list_enabled не попал бы в changed
        # (bool(None)=False == False).
        result = presets.apply({}, "vpn")
        self.assertEqual(result["changed"],
                         ["routing_mode", "youtube_via_vpn",
                          "blocked_list_enabled"])

    def test_scenario_state_snapshot_missing_keys(self) -> None:
        # Ключи снимка отсутствуют в конфиге: их берёт DEFAULTS
        # (blocked_list_enabled=True/tun_enabled=False — совпадают со
        # снимком «just», ручных изменений нет). При потере шва (None
        # вместо DEFAULTS) ``blocked_list_enabled`` попал бы в manual.
        cfg = {"scenario_id": "just",
               "scenario_snapshot": {"blocked_list_enabled": True,
                                     "tun_enabled": False}}
        self.assertEqual(presets.scenario_state(cfg),
                         {"id": "just", "manual": []})


class WiringTests(unittest.TestCase):
    """Прикладная функция равна ядерному атому на том же входе."""

    def test_apply_scenario_matches_core(self) -> None:
        cfg = dict(config.DEFAULTS, routing_mode="all")
        for sid in ("just", "games", "streams", "max", "нет"):
            with self.subTest(sid=sid):
                self.assertEqual(
                    presets.apply_scenario(cfg, sid),
                    core_presets.tray_apply_scenario(cfg, sid,
                                                     config.DEFAULTS))

    def test_scenario_state_matches_core(self) -> None:
        cfg = presets.apply_scenario(dict(config.DEFAULTS), "games")["cfg"]
        cfg["tun_enabled"] = True
        self.assertEqual(
            presets.scenario_state(cfg),
            core_presets.tray_scenario_state(cfg, config.DEFAULTS))

    def test_get_scenario_matches_core(self) -> None:
        for sid in ("just", "нет", None, ""):
            with self.subTest(sid=sid):
                self.assertEqual(presets.get_scenario(sid),
                                 core_presets.tray_get_scenario(sid))

    def test_first_layer_apply_matches_core(self) -> None:
        # Проводка первого слоя (5G.3/D-050): каталог PRESETS + шов DEFAULTS.
        cfg = dict(config.DEFAULTS, routing_mode="all")
        for sid in ("zapret", "vpn", "telegram", "max", "нет"):
            with self.subTest(sid=sid):
                try:
                    app_out = {"result": presets.apply(cfg, sid)}
                except Exception as exc:  # noqa: BLE001
                    app_out = {"error": (type(exc).__name__, str(exc))}
                try:
                    core_out = {"result": core_presets.apply(
                        cfg, sid, catalog=presets.PRESETS,
                        defaults=config.DEFAULTS)}
                except Exception as exc:  # noqa: BLE001
                    core_out = {"error": (type(exc).__name__, str(exc))}
                self.assertEqual(app_out, core_out)

    def test_first_layer_active_matches_core(self) -> None:
        cfg = presets.apply(dict(config.DEFAULTS), "vpn")["settings"]
        self.assertEqual(
            presets.active(cfg),
            core_presets.active(cfg, catalog=presets.PRESETS,
                                defaults=config.DEFAULTS))

    def test_preset_error_is_core_class(self) -> None:
        # Идентичность класса (PEP 562 __getattr__ в обёртке): вызывающий
        # ловит presets.PresetError — тот же класс, что поднимает ядро.
        self.assertIs(presets.PresetError, core_presets.PresetError)

    def test_wizard_advances_via_core(self) -> None:
        # Переход не последний: done_at не трогается — сравнение детерминировано.
        state = {"wizard": {"step": "vpn"}}
        handle = wizard.Wizard.load(state)
        self.assertEqual(handle.advance(), "telegram")
        reference = core_wizard.tray_load(state)
        self.assertEqual(core_wizard.tray_advance(reference), "telegram")
        self.assertEqual(handle.data, reference)


if __name__ == "__main__":
    unittest.main()

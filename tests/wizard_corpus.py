"""Корпуса входов golden-тестов wizard (фаза 4, подшаг 4H).

Не ``test_*.py`` — pytest не собирает; импортируется ``test_wizard_core.py``
и ``tools/capture_goldens_wizard.py`` (единый источник входов теста и
захвата — паттерн 3C/4B/…/4G).

FSM-операции мутируют состояние и ставят ``done_at``/``snooze_until`` по
времени — кейсы несут ``now`` (шов Clock ядра; vendored время мокируется в
захвате). Ошибочные переходы (back с первого шага, skip стратегии, next с
чужим шагом) сверяются по типу и тексту ``WizardError``.

Сторона (D-037): канонический omarchy-FSM (состояние ``needed/step/done/
skipped/done_at/snooze_until``) + чистые tray-хелперы (модель tray иная —
``schema/results/notes``).
"""

from __future__ import annotations

NOW = 1000.0  # детерминированное время для всех кейсов с done_at/snooze

#: Входы ``normalise``: сырое состояние.
NORMALISE_CASES: list[object] = [
    ({},),                                        # пусто → blank
    ({"step": "vpn"},),                            # только шаг
    ({"step": "done"},),                           # завершённый
    ({"step": "мусор"},),                          # неизвестный шаг → blank
    ({"step": "vpn", "done": ["transfer", "transfer", "components"],
      "skipped": ["telegram", "telegram", "strategy"], "needed": False,
      "done_at": 5, "snooze_until": "10"},),       # дубликаты + мусор
    ({"step": "vpn", "done": "не список"},),       # done не-список
    ("не словарь",),
    (None,),
    ({"needed": "не bool"},),                      # needed не-bool
]

#: FSM-переходы: (name, op, state, kwargs). op ∈ {status, next, back, skip,
#: finish, later, reset}. ``now`` — для операций с временем.
TRANSITION_CASES: list[tuple[str, str, dict, dict]] = [
    ("status_initial", "status", {}, {}),
    ("status_after_next", "status", {"wizard": {"step": "vpn"}}, {}),
    ("status_done", "status", {"wizard": {"step": "done", "needed": False}}, {}),
    ("next_from_first", "next", {}, {"now": NOW}),
    ("next_from_vpn", "next", {"wizard": {"step": "vpn"}}, {"now": NOW}),
    ("next_last_to_done", "next", {"wizard": {"step": "autostart"}},
     {"now": NOW}),
    ("next_on_done_noop", "next", {"wizard": {"step": "done", "needed": False}},
     {"now": NOW}),
    ("next_wrong_step_error", "next", {"wizard": {"step": "vpn"}},
     {"step": "telegram", "now": NOW}),
    ("next_unknown_step_reset", "next", {"wizard": {"step": "мусор"}},
     {"now": NOW}),
    ("back_from_vpn", "back", {"wizard": {"step": "vpn"}}, {}),
    ("back_from_first_error", "back", {}, {}),
    ("back_from_done_error", "back", {"wizard": {"step": "done"}}, {}),
    ("back_wrong_step_error", "back", {"wizard": {"step": "vpn"}},
     {"step": "telegram"}),
    ("skip_telegram", "skip", {"wizard": {"step": "telegram"}}, {"now": NOW}),
    ("skip_strategy_error", "skip", {"wizard": {"step": "strategy"}},
     {"now": NOW}),
    ("skip_wrong_step_error", "skip", {"wizard": {"step": "vpn"}},
     {"step": "telegram", "now": NOW}),
    ("skip_last_to_done", "skip", {"wizard": {"step": "autostart"}},
     {"now": NOW}),
    ("finish_from_mid", "finish", {"wizard": {"step": "vpn"}}, {"now": NOW}),
    ("later_default", "later", {}, {"now": NOW}),
    ("later_custom", "later", {}, {"seconds": 3600, "now": NOW}),
    ("later_below_min", "later", {}, {"seconds": 1, "now": NOW}),
    ("later_above_max", "later", {}, {"seconds": 10 ** 9, "now": NOW}),
    ("reset", "reset", {}, {}),
    ("status_after_finish", "status", {"wizard": {"step": "done",
                                                  "needed": False}}, {}),
]

#: Входы ``needs_run``: (name, settings, state, now).
NEEDS_RUN_CASES: list[tuple[str, object, object, float]] = [
    ("no_wizard_state", {}, {}, NOW),
    ("no_state_at_all", None, {}, NOW),
    ("snoozed", {}, {"wizard": {"step": "transfer",
                                "snooze_until": NOW + 100}}, NOW),
    ("snooze_expired", {}, {"wizard": {"step": "transfer",
                                       "snooze_until": NOW - 100}}, NOW),
    ("done_not_needed_empty_settings", None,
     {"wizard": {"step": "done", "needed": False}}, NOW),
    ("done_not_needed_with_settings", {"profiles": [{"enabled": True}]},
     {"wizard": {"step": "done", "needed": False}}, NOW),
    # configured читает profiles из SETTINGS, vpn — из STATE
    ("configured_profile_enabled", {"profiles": [{"enabled": True}]},
     {"wizard": {"step": "transfer"}}, NOW),
    ("configured_vpn_on", {},
     {"vpn": {"state": "on"}, "wizard": {"step": "transfer"}}, NOW),
    ("configured_vpn_profile_name", {},
     {"vpn": {"profile_name": "my"}, "wizard": {"step": "transfer"}}, NOW),
    ("not_configured", {}, {"wizard": {"step": "transfer"}}, NOW),
    ("empty_settings_dict", {}, {"wizard": {"step": "vpn"}}, NOW),
]

#: Входы ``configured``: (name, state, settings).
CONFIGURED_CASES: list[tuple[str, object, object]] = [
    ("profile_enabled", {}, {"profiles": [{"enabled": True}]}),
    ("profile_disabled", {}, {"profiles": [{"enabled": False}]}),
    ("vpn_state_on", {"vpn": {"state": "on"}}, {}),
    ("vpn_profile_name", {"vpn": {"profile_name": "x"}}, {}),
    ("vpn_state_off", {"vpn": {"state": "off"}}, {}),
    ("nothing", {}, {}),
    ("settings_not_dict", {}, "мусор"),
    ("state_not_dict", "мусор", {}),
]

#: Входы tray-хелпера ``is_done``: (name, state). Tray-переходы
#: (current_step/can_back/can_next) требуют tray-нормализации — отложение
#: D-037 (фаза 5+), здесь только чистый ``is_done``.
TRAY_HELPER_CASES: list[tuple[str, object]] = [
    ("done", {"wizard": {"step": "done"}}),
    ("mid", {"wizard": {"step": "vpn"}}),
    ("failed_step", {"wizard": {"step": "failed:components"}}),
    ("no_wizard", {}),
    ("not_dict", "мусор"),
    ("none", None),
]

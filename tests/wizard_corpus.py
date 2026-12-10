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

#: Входы tray-хелпера ``is_done``: (name, state).
TRAY_HELPER_CASES: list[tuple[str, object]] = [
    ("done", {"wizard": {"step": "done"}}),
    ("mid", {"wizard": {"step": "vpn"}}),
    ("failed_step", {"wizard": {"step": "failed:components"}}),
    ("no_wizard", {}),
    ("not_dict", "мусор"),
    ("none", None),
]

#: tray-нормализация (schema 1→2, ``failed:<step>``): (name, raw). Сырой
#: срез мастера (без обёртки ``wizard``) — сверяется ``Wizard._normalise``
#: против ``tray_normalise`` (подшаг 4J, хвост D-037).
TRAY_NORMALISE_CASES: list[tuple[str, object]] = [
    ("empty", {}),
    ("schema1_legacy", {"schema": 1, "step": "strategy", "done_at": 123.0,
                        "skipped": ["verify"],
                        "results": {"components": {"ok": True},
                                    "strategy": "выбрана"},
                        "notes": {"verify": "старая заметка"}}),
    ("failed_known", {"step": "failed:components"}),
    ("failed_unknown", {"step": "failed:мусор"}),
    ("done", {"step": "done"}),
    ("junk_step", {"step": "мусор"}),
    ("done_at_str", {"step": "vpn", "done_at": "12"}),
    ("broken_types", {"step": "мусор", "done_at": "abc", "results": [],
                      "skipped": "x", "notes": []}),
    ("skipped_filters", {"step": "vpn",
                         "skipped": ["telegram", "strategy", "мусор"]}),
    ("notes_filters", {"step": "vpn",
                       "notes": {"vpn": "ок", "мусор": "нет"}, }),
    ("not_dict", "мусор"),
    ("none", None),
]

#: tray-переходы: (name, op, state, kwargs). op ∈ {current_step, can_back,
#: can_next, advance, next, back, fail, clear_failure, skip, set_result,
#: note, reset, to_state}. Старт — ``Wizard.load``/``tray_load`` (вырезка
#: ``wizard`` + нормализация). ``now`` в kwargs НЕ несётся: vendored время
#: мокируется в захвате, core получает ``now=NOW`` (как omarchy-сторона).
#: Ошибки зеркалятся по типу (``ValueError``) и тексту.
TRAY_WIZARD_CASES: list[tuple[str, str, object, dict]] = [
    # readers
    ("current_first", "current_step", {}, {}),
    ("current_mid", "current_step", {"wizard": {"step": "vpn"}}, {}),
    ("current_failed", "current_step",
     {"wizard": {"step": "failed:verify"}}, {}),
    ("can_back_first", "can_back", {}, {}),
    ("can_back_middle", "can_back", {"wizard": {"step": "vpn"}}, {}),
    ("can_back_done", "can_back", {"wizard": {"step": "done"}}, {}),
    ("can_next_middle", "can_next", {"wizard": {"step": "vpn"}}, {}),
    ("can_next_last", "can_next", {"wizard": {"step": "autostart"}}, {}),
    ("can_next_failed", "can_next",
     {"wizard": {"step": "failed:verify"}}, {}),
    # advance
    ("advance_first_with_result", "advance", {}, {"result": {"ok": 1}}),
    ("advance_no_result", "advance", {"wizard": {"step": "vpn"}}, {}),
    ("advance_from_failed_clears", "advance",
     {"wizard": {"step": "failed:components"}}, {"result": {"ok": True}}),
    ("advance_last_to_done", "advance",
     {"wizard": {"step": "autostart"}}, {}),
    ("advance_on_done_noop", "advance", {"wizard": {"step": "done"}}, {}),
    # next
    ("next_first", "next", {}, {}),
    ("next_last_to_done", "next", {"wizard": {"step": "autostart"}}, {}),
    ("next_from_done_error", "next", {"wizard": {"step": "done"}}, {}),
    # back
    ("back_middle", "back", {"wizard": {"step": "vpn"}}, {}),
    ("back_first_error", "back", {}, {}),
    ("back_done_error", "back", {"wizard": {"step": "done"}}, {}),
    ("back_clears_failed", "back",
     {"wizard": {"step": "failed:verify"}}, {}),
    # fail / clear_failure
    ("fail_components", "fail", {},
     {"step": "components", "error": "нет сети"}),
    ("fail_unknown_error", "fail", {}, {"step": "мусор", "error": "x"}),
    ("clear_failure", "clear_failure",
     {"wizard": {"step": "failed:verify"}}, {}),
    ("clear_failure_not_failed", "clear_failure",
     {"wizard": {"step": "vpn"}}, {}),
    # skip
    ("skip_verify", "skip", {"wizard": {"step": "verify"}}, {}),
    ("skip_autostart_to_done", "skip",
     {"wizard": {"step": "autostart"}}, {}),
    ("skip_strategy_error", "skip", {"wizard": {"step": "strategy"}}, {}),
    ("skip_not_current_error", "skip", {}, {"step": "verify"}),
    ("skip_unknown_error", "skip", {}, {"step": "мусор"}),
    # set_result / note
    ("set_result_vpn", "set_result", {"wizard": {"step": "vpn"}},
     {"step": "vpn", "payload": {"links_count": 2}}),
    ("set_result_unknown_error", "set_result",
     {"wizard": {"step": "vpn"}}, {"step": "мусор", "payload": 1}),
    ("note_vpn", "note", {"wizard": {"step": "vpn"}},
     {"step": "vpn", "text": "2 сервера"}),
    ("note_unknown_error", "note", {"wizard": {"step": "vpn"}},
     {"step": "мусор", "text": "x"}),
    # reset / to_state
    ("reset_clears", "reset", {"wizard": {"step": "verify",
                                          "skipped": ["telegram"],
                                          "results": {"vpn": 1},
                                          "notes": {"vpn": "ок"}}}, {}),
    ("to_state_fresh", "to_state", {}, {}),
    ("to_state_mid", "to_state", {"wizard": {"step": "vpn"}}, {}),
]

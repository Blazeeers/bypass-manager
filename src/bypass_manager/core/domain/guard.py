"""Чистая политика guard/эскалации (PLAN.md фаза 4, подшаг 4D, D-033).

База — чистые функции bypass-tray v2.0.3.1 (``guard.py``): политика
эскалации VPN (бэкоффы 15/30/60 мин, лимит серверов, опознание серверов,
сломанные сервисы, срез состояния). Состояние эскалации в tray — модульные
глобалы (``_VPN_ATTEMPTS``/``_VPN_FAILED``/``_VPN_NETWORK``/``_VPN_OVERRIDE``/
``_VPN_SWITCH_AT``); ядро — чистые функции от состояния, приложение
управляет глобалами и передаёт их (порт-шов, как ``servers`` в 3B).

Шов Clock: ``overdue`` в tray вызывает ``time.time()``; ядро принимает
``now`` параметром (порт Clock — приложение передаёт время).

Что НЕ перенесено и почему (фаза 5): ``_heal_*`` (перезапуск сервисов —
I/O), ``_escalate_override`` (``routes.enable_service_proxy`` — запись
файла + журнал + мутация глобалов), ``_sync_network`` (``networks.current``
— I/O), управление глобалами эскалации (прикладное). «Оверрайды переживают
аудит» — сохранение ``_VPN_OVERRIDE`` между аудитами — прикладное
состояние; ядро даёт чистый срез ``escalation_snapshot``.
"""

from __future__ import annotations

#: Максимум серверов, перебираемых эскалацией (PLAN: «до 5 серверов»).
VPN_MAX_SERVERS = 5
#: Бэкоффы переключения: 15/30/60 минут (PLAN: «15/30/60»).
VPN_BACKOFFS = (15 * 60, 30 * 60, 60 * 60)
#: Сообщение об отложенном переключении (VPN не отвечает).
VPN_HEAL_DELAY = "VPN не отвечает — переключение сервера отложено"


def vpn_backoff(attempts: int) -> float:
    """Пауза перед следующей попыткой по числу уже перепробованных серверов.

    Копия tray ``_vpn_backoff``: индекс ``min(max(attempts-1, 0),
    len(BACKOFFS)-1)``; после последнего бэкоффа — он же (верхний индекс).
    """
    index = min(max(int(attempts) - 1, 0), len(VPN_BACKOFFS) - 1)
    return float(VPN_BACKOFFS[index])


def overdue(last_ts, minutes: int, now: float) -> bool:
    """Пора ли повторять проверку: метки нет или она старше ``minutes``.

    Копия tray ``overdue`` с швом Clock: tray вызывает ``time.time()``
    сам, ядро принимает ``now`` параметром (порт Clock).
    """
    if not last_ts:
        return True
    try:
        last = float(last_ts)
    except (TypeError, ValueError):
        return True
    return now - last >= max(0, int(minutes)) * 60


def server_ids(row: dict | None) -> set[str]:
    """Опознание сервера для исключения: и ``host``, и ``name``.

    Копия tray ``_server_ids``: ``xray._switch_server`` раньше фильтровал
    только по ``host``, поэтому список имён в guard не работал. Держим оба
    поля и там, и там.
    """
    row = row or {}
    return {str(row.get(key) or "").strip()
            for key in ("host", "name")} - {""}


def broken_services(health: dict | None) -> list[str]:
    """Сломанные сервисы из отчёта: их и уводим через VPN после эскалации.

    Копия tray ``_broken_services``.
    """
    states = {}
    for item in (health or {}).get("items") or []:
        if isinstance(item, dict):
            states[str(item.get("id") or "")] = str(item.get("state") or "")
    return [name for name in ("youtube", "discord", "telegram")
            if states.get(name) == "bad"]


def escalation_snapshot(attempts: int, failed: list[str], network: str,
                        overridden: set[str], switch_at: float) -> dict:
    """Срез эскалации — для панели и тестов (чистый от состояния).

    Копия tray ``escalation_state`` (та ключи: attempts/max/backoff/
    next_at/failed/network/overridden), но от параметров, а не глобалов:
    приложение передаёт своё состояние эскалации.
    """
    backoff = vpn_backoff(attempts)
    return {
        "attempts": int(attempts),
        "max": VPN_MAX_SERVERS,
        "backoff": int(backoff),
        "next_at": switch_at + backoff,
        "failed": list(failed),
        "network": network,
        "overridden": sorted(overridden),
    }

"""Конфиг Xray из подписки: трансформация (фаза 3, подшаг 3A).

Чистая часть ``build_xray`` из ``bin/omavpn`` (bypass-omarchy 4.1.2):
нормализация inbounds, отдельный вход Bot API (telegram-api) с правилами
ДО глобальных, выбор ноды с починкой балансировщика, blackhole-тег для
fail-closed. Край приложения (чтение профиля/нод, ``warn``) вынесены:
функция принимает готовый конфиг и список тегов нод, предупреждения
возвращает списком.

Происхождение (PLAN.md §4, D-024): копирование без переписывания;
отличия от монолита — только (1) константы портов/тегов параметрами,
(2) ``warn(...)`` → список ``warnings``, (3) путь логов параметром
``xray_log`` (в монолите — ``STATE / "xray.log"``, прикладной путь),
(4) проверка границ профиля осталась в приложении (она про ``get_configs``).
Golden-сверка с монолитом — ``tests/test_xrayconfig.py``.
"""

from __future__ import annotations

import copy
import fnmatch

# Значения по умолчанию — из констант bin/omavpn (09.12.2026).
SOCKS_PORT = 10808
HTTP_PORT = 10809
TELEGRAM_API_PORT = 10810
TELEGRAM_API_TAG = "telegram-api"
TELEGRAM_API_DOMAIN = "api.telegram.org"
TELEGRAM_API_BLOCK_TAG = "telegram-api-block"


def safe_int(value, default: int = 0,
             low: int | None = None, high: int | None = None) -> int:
    """Безопасное целое из JSON/настроек — мусор не роняет расчёт.

    ``bool`` отбрасываем — True это не индекс, а случайное значение.
    """
    try:
        if isinstance(value, bool):
            raise TypeError
        num = int(float(value))
    except (TypeError, ValueError, OverflowError):
        return default
    if low is not None and num < low:
        return low
    if high is not None and num > high:
        return high
    return num


def as_selectors(value) -> list[str]:
    """selector/subjectSelector как список строк: в подписках бывает и строка."""
    if isinstance(value, str):
        value = [value]
    if not isinstance(value, (list, tuple)):
        return []
    return [str(v) for v in value if isinstance(v, (str, int)) and str(v).strip()]


def selector_matches(tag: str, selector: str) -> bool:
    """Попадает ли тег outbound под selector балансировщика/observatory.

    Xray сопоставляет selector с тегами по префиксу; точное совпадение —
    частный случай префикса. `*` xray не понимает, но генераторы подписок
    иногда его пишут — на этот случай проверяем fnmatch.
    """
    if not selector:
        return False
    if tag.startswith(selector):
        return True
    return any(ch in selector for ch in "*?[") and fnmatch.fnmatchcase(tag, selector)


def balancer_selects_nodes(bal: dict, node_tags: list[str]) -> bool:
    """Покрывает ли selector ЭТОГО балансировщика хотя бы одну реальную ноду."""
    if not node_tags or not isinstance(bal, dict):
        return False
    selectors = as_selectors(bal.get("selector"))
    if not selectors:
        return False        # без селектора ничего не утверждаем — не трогаем
    return any(selector_matches(tag, sel) for sel in selectors for tag in node_tags)


def strip_balancers(cfg: dict) -> None:
    """Убирает `balancers`/`observatory` из конфига Xray.

    balancerTag без самих balancers — невалидная ссылка: xray ругается
    и правила игнорирует.
    """
    cfg.pop("observatory", None)
    cfg.pop("burstObservatory", None)
    routing = cfg.get("routing")
    if isinstance(routing, dict):
        routing.pop("balancers", None)
        routing.pop("observatoryTag", None)


def fix_balancer_fallback(cfg: dict, node_tags: list[str]) -> list:
    """Заменяет `fallbackTag`, который указывает НЕ на ноду (например `direct`).

    Пока observatory не прогрет, набор нод пуст, и xray гонит ВЕСЬ трафик
    напрямую, а статус показывает «VPN подключён». Подставляем первую ноду.

    Правим только балансировщики, чей selector покрывает реальные ноды.
    Отсутствующий или пустой `fallbackTag` НЕ трогаем: у балансировщиков
    без observatory любой непустой `fallbackTag` ломает конфиг
    (`xray -test`: «not all dependencies are resolved»).
    """
    if not node_tags:
        return []
    first = node_tags[0]
    fixed: list[str] = []
    routing = cfg.get("routing") if isinstance(cfg.get("routing"), dict) else {}
    for bal in routing.get("balancers") or []:
        if not balancer_selects_nodes(bal, node_tags):
            continue
        current = bal.get("fallbackTag")
        if not current or current in node_tags:
            continue
        bal["fallbackTag"] = first
        fixed.append(str(current))
    return fixed


def balancer_covers_nodes(cfg: dict, node_tags: list[str]) -> bool:
    """Попадает ли хотя бы одна нода под selector балансировщика/observatory.

    Если ни одна не попадает, xray считает набор пустым и уводит ВЕСЬ
    трафик в `fallbackTag`. Селектора нет вовсе — судить не берёмся.
    """
    if not node_tags:
        return True
    routing = cfg.get("routing") if isinstance(cfg.get("routing"), dict) else {}
    selectors: list[str] = []
    for bal in routing.get("balancers") or []:
        if isinstance(bal, dict):
            selectors += as_selectors(bal.get("selector"))
    for key in ("observatory", "burstObservatory"):
        obs = cfg.get(key)
        if isinstance(obs, dict):
            selectors += as_selectors(obs.get("subjectSelector"))
    if not selectors:
        return True
    return any(selector_matches(tag, sel) for sel in selectors for tag in node_tags)


def transform_subscription_config(
        cfg: dict,
        node_tags: list[str],
        *,
        node_index: int = -1,
        socks_port: int = SOCKS_PORT,
        http_port: int = HTTP_PORT,
        telegram_api_port: int = TELEGRAM_API_PORT,
        telegram_api_tag: str = TELEGRAM_API_TAG,
        telegram_api_domain: str = TELEGRAM_API_DOMAIN,
        telegram_api_block_tag: str = TELEGRAM_API_BLOCK_TAG,
        xray_log: str = "") -> tuple[dict, list[str]]:
    """Применить системную обвязку к конфигу подписки; ``(cfg, warnings)``.

    ``cfg`` копируется внутри — экземпляр вызывающего остаётся нетронутым.
    ``node_tags`` — теги нод подписки в порядке подписки; ``node_index=-1`` —
    «Авто» (балансировщик с выбором по задержке). Предупреждения (починка
    fallbackTag, несовпадение селектора) возвращаются списком — в монолите
    их печатает ``warn``.
    """
    warnings: list[str] = []
    cfg = copy.deepcopy(cfg)

    for inb in cfg.get("inbounds") or []:
        if not isinstance(inb, dict):
            continue
        inb["listen"] = "127.0.0.1"
        if inb.get("protocol") == "socks":
            inb["port"] = socks_port
        elif inb.get("protocol") == "http":
            inb["port"] = http_port

    # Отдельный вход Bot API. Подписка теоретически может принести свой inbound
    # с тем же тегом или занятым портом — такой убираем, иначе xray не поднимется
    # на занятом 10810 или «склеит» два входа с одним тегом.
    inbounds = [inb for inb in (cfg.get("inbounds") or [])
                if not (isinstance(inb, dict)
                        and (inb.get("tag") == telegram_api_tag
                             or safe_int(inb.get("port"), 0) == telegram_api_port))]
    inbounds.append({"tag": telegram_api_tag, "listen": "127.0.0.1",
                     "port": telegram_api_port, "protocol": "http"})
    cfg["inbounds"] = inbounds

    # Выбор ноды. Индекс зажимаем: он приходит из settings, а после `update`
    # нод может стать меньше — IndexError здесь ломал бы каждый следующий запуск.
    nd = list(node_tags or [])
    node_index = safe_int(node_index, -1)
    if not (0 <= node_index < len(nd)):
        node_index = -1
    routing = cfg.get("routing")
    routing = routing if isinstance(routing, dict) else {}
    balancer_rules = [rule for rule in (routing.get("rules") or [])
                      if isinstance(rule, dict) and "balancerTag" in rule]
    has_balancers = bool(routing.get("balancers"))
    target = nd[node_index] if node_index >= 0 else ""
    if not target and balancer_rules and not has_balancers:
        # Правило ссылается на балансировщик, которого в подписке нет: xray такой
        # конфиг не примет, поэтому остаётся только первая нода.
        target = nd[0] if nd else ""
    if not target and has_balancers and balancer_rules and \
            not balancer_covers_nodes(cfg, nd):
        # «Авто», но selector балансировщика не совпал ни с одной нодой: xray
        # посчитает набор пустым и уведёт ВЕСЬ трафик в fallbackTag (`direct`),
        # а статус при этом показывал бы running=true — VPN «включён», трафик
        # идёт напрямую. Падаем на первую ноду тем же путём.
        warnings.append("селектор балансировщика не совпал ни с одной нодой — "
                        "режим «Авто» переключаю на первую ноду")
        target = nd[0] if nd else ""
    if target:
        # Явный выбор ноды (или сломанный балансировщик): правило с balancerTag
        # переписываем на outboundTag, а сам балансировщик с observatory убираем —
        # без этого xray ругается на balancerTag без balancers.
        for rule in balancer_rules:
            rule.pop("balancerTag", None)
            rule["outboundTag"] = target
        strip_balancers(cfg)
    elif has_balancers and balancer_rules:
        # «Авто»: балансировщик остаётся (выбор по задержке через observatory),
        # но fallbackTag обязан указывать на ноду. В подписках там `direct`:
        # пока observatory не прогрет, набор нод пуст, и xray молча пускал ВЕСЬ
        # трафик напрямую — виджет при этом показывал «VPN подключён».
        fixed = fix_balancer_fallback(cfg, nd)
        if fixed:
            warnings.append("fallbackTag балансировщика указывал не на ноду ("
                            + ", ".join(fixed) + ") — заменяю на первую ноду «"
                            + nd[0] + "», иначе при пустом наборе трафик шёл бы "
                            "мимо туннеля")
    # `node_index == -1` — «Авто»: конфиг подписки остаётся как есть, с
    # `balancers` + `observatory` и выбором лучшей ноды по задержке.

    # Bot API (api.telegram.org) — свой вход в этом же Xray. Куда его вести,
    # решает уже выбранный выход: явный тег ноды или балансировщик «Авто».
    # Хардкодить "proxy" нельзя — теги приходят из подписки. Нет ни ноды, ни
    # балансировщика — вход всё равно ставим, но только с block: пусть лучше
    # порт закрыт, чем ходит напрямую мимо туннеля.
    api_exit: dict = {}
    if target:
        api_exit = {"outboundTag": target}
    else:
        for rule in balancer_rules:
            if isinstance(rule, dict) and rule.get("balancerTag"):
                api_exit = {"balancerTag": str(rule["balancerTag"])}
                break
        if not api_exit and nd:
            # «Авто», а балансировщика в подписке нет (или он не в правилах):
            # balancerTag взять неоткуда. Без выхода правило API не создаётся,
            # и вход закрыт в block — Bot API молча не работает на живом
            # туннеле. Ведём его на первую ноду; глобальные правила подписки
            # при этом не переписываются, это фолбэк только для API.
            api_exit = {"outboundTag": nd[0]}

    outbounds = cfg.get("outbounds")
    outbounds = outbounds if isinstance(outbounds, list) else []
    block_tag = ""
    for outbound in outbounds:
        if (isinstance(outbound, dict) and outbound.get("protocol") == "blackhole"
                and outbound.get("tag")):
            block_tag = str(outbound["tag"])
            break
    if not block_tag:
        block_tag = telegram_api_block_tag
        outbounds.append({"tag": block_tag, "protocol": "blackhole"})
    cfg["outbounds"] = outbounds

    # Порядок важен: сначала «этот вход + этот домен» → VPN, потом «всё
    # остальное из этого входа» → block (иначе через вход пойдёт любой сайт), и
    # только затем глобальное правило домена для остальных входов Xray.
    api_rules: list[dict] = []
    if api_exit:
        api_rules.append({"inboundTag": [telegram_api_tag],
                          "domain": [telegram_api_domain], **api_exit})
    api_rules.append({"inboundTag": [telegram_api_tag], "outboundTag": block_tag})
    if api_exit:
        api_rules.append({"domain": [telegram_api_domain], **api_exit})
    existing_rules = routing.get("rules")
    routing["rules"] = api_rules + (
        existing_rules if isinstance(existing_rules, list) else [])
    cfg["routing"] = routing

    cfg["log"] = {"loglevel": "warning", "error": str(xray_log), "access": "none"}
    return cfg, warnings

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

#: Ключи правила, которые НЕ являются адресным исключением: правило выбора
#: узла с условиями только из этих полей следует выбору ноды (аудит c2dbaa8,
#: R02). Адресные исключения — domain/ip/port и прочие неизвестные ключи.
_SELECTION_RULE_KEYS = frozenset({"type", "network", "protocol",
                                  "inboundTag", "outboundTag", "balancerTag"})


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

    ВНИМАНИЕ (аудит c2dbaa8, R01): fnmatch — только концептуальная оценка
    «покрыл ли селектор ноду». Сам Xray шаблон не понимает и оставляет
    исходную строку: группа с ``selector=["b*"]`` даёт ему пустой набор, и
    трафик уходит в fallbackTag. Поэтому перед генерации шаблоны ОБЯЗАНЫ
    быть раскрыты в явные теги — см. ``resolve_glob_selectors``.
    """
    if not selector:
        return False
    if tag.startswith(selector):
        return True
    return any(ch in selector for ch in "*?[") and fnmatch.fnmatchcase(tag, selector)


#: Символы шаблона, которых Xray не понимает в selector.
_GLOB_CHARS = "*?["


def has_glob_pattern(selector: str) -> bool:
    """Содержит ли selector символы шаблона (``*``/``?``/``[...]``)."""
    return any(ch in selector for ch in _GLOB_CHARS)


def resolve_glob_selectors(cfg: dict, node_tags: list[str]) -> list[str]:
    """Раскрыть шаблоны селекторов в явные теги нод ДО генерации (R01).

    Xray сопоставляет selector строго по префиксу и не понимает ``*``/``?``/
    ``[...]``. Подписка может принести ``selector=["b*"]``: ядро раньше
    принимало совпадение через fnmatch и оставляло строку движку — Xray видел
    пустой набор и уводил ВЕСЬ трафик в fallbackTag (прямой выход), хотя
    проверка конфигурации проходила без предупреждений.

    Шаблон раскрывается по реальным нодам и заменяется списком совпавших
    тегов. Шаблон без совпадений снимается — группа считается непокрытой, и
    существующая логика переводит её маршрут на первую ноду или block.
    Возвращает список предупреждений.
    """
    warnings: list[str] = []

    def _resolve(selectors: list[str], where: str) -> list[str]:
        resolved: list[str] = []
        for sel in selectors:
            if not has_glob_pattern(sel):
                resolved.append(sel)
                continue
            matched = [tag for tag in node_tags
                       if fnmatch.fnmatchcase(tag, sel)]
            if matched:
                warnings.append(
                    f"{where}: шаблон «{sel}» Xray не понимает — раскрыт "
                    "в теги нод: " + ", ".join(matched))
                resolved.extend(matched)
            else:
                warnings.append(
                    f"{where}: шаблон «{sel}» Xray не понимает и не совпал "
                    "ни с одной нодой — снят, группа считается непокрытой")
        seen: set[str] = set()
        unique: list[str] = []
        for sel in resolved:
            if sel not in seen:
                seen.add(sel)
                unique.append(sel)
        return unique

    routing = cfg.get("routing")
    if isinstance(routing, dict):
        for bal in routing.get("balancers") or []:
            if not isinstance(bal, dict):
                continue
            selectors = as_selectors(bal.get("selector"))
            if any(has_glob_pattern(sel) for sel in selectors):
                bal["selector"] = _resolve(
                    selectors, f"балансировщик «{bal.get('tag', '?')}»")
    for key in ("observatory", "burstObservatory"):
        obs = cfg.get(key)
        if not isinstance(obs, dict):
            continue
        selectors = as_selectors(obs.get("subjectSelector"))
        if any(has_glob_pattern(sel) for sel in selectors):
            obs["subjectSelector"] = _resolve(
                selectors, f"наблюдатель «{key}»")
    return warnings


def resolve_prefix_collisions(cfg: dict,
                              node_tags: list[str]) -> tuple[list[str], list[str]]:
    """Убрать прямое соединение через ноду-префикс служебного выхода (R01).

    Xray сопоставляет ``selector`` балансировщика/наблюдателя по ПРЕФИКСУ
    среди ВСЕХ выходов. После раскрытия шаблонов селектор равен тегу ноды, и
    если у подписки есть служебный выход (freedom/direct/block), чей тег
    начинается с тега ноды (``b1`` и ``b1-direct``), Xray затягивает прямой
    выход в группу — часть трафика уходит мимо туннеля, хотя ``xray -test``
    конфиг принимает. Для каждой такой ноды назначаем внутренний тег, который
    не является префиксом ни одного служебного выхода, и обновляем все ссылки
    (outboundTag правил, selector/fallbackTag балансировщиков, subjectSelector
    наблюдателей). Возвращает ``(node_tags, warnings)``.
    """
    warnings: list[str] = []
    outbounds = cfg.get("outbounds")
    outbounds = outbounds if isinstance(outbounds, list) else []
    all_tags = [str(o["tag"]) for o in outbounds
                if isinstance(o, dict) and o.get("tag")]
    node_set = set(node_tags)
    service_tags = [t for t in all_tags if t not in node_set]

    routing = cfg.get("routing")
    routing = routing if isinstance(routing, dict) else {}
    selector_entries: set[str] = set()
    for bal in routing.get("balancers") or []:
        if isinstance(bal, dict):
            selector_entries.update(as_selectors(bal.get("selector")))
    for key in ("observatory", "burstObservatory"):
        obs = cfg.get(key)
        if isinstance(obs, dict):
            selector_entries.update(as_selectors(obs.get("subjectSelector")))

    def _prefix_captures(entry: str, tag: str) -> bool:
        return bool(entry) and tag.startswith(entry)

    # Аудит 57cf174, R01: запись селектора «опасно» захватывает служебный
    # выход по префиксу И совпадает с реальной нодой — Xray затягивает
    # сервис в группу (трафик уходит напрямую). Запись, которая сама явля-
    # ется тегом ноды/сервиса, — явная ссылка, а не захват префиксом.
    def _is_risky(entry: str) -> bool:
        if entry in node_set or entry in service_tags:
            return False
        return (any(_prefix_captures(entry, st) for st in service_tags)
                and any(_prefix_captures(entry, t) for t in node_tags))

    risky = {s for s in selector_entries if _is_risky(s)}

    # Нода конфликтует, если запись селектора совпадает с ней по ПРЕФИКСУ и
    # та же запись совпадает со служебным выходом. Шире прежнего точного
    # ``t in selector_entries``: короткий селектор «b» захватывает ноду
    # «b1» и сервис «b1-direct» (аудит 57cf174, R01).
    service_colliding = [t for t in node_tags
                         if any(_prefix_captures(s, t)
                                and any(_prefix_captures(s, st)
                                        for st in service_tags)
                                for s in selector_entries)]
    # Аудит 2f60ff8, N09: запись селектора, ТОЧНО совпадающая с нодой,
    # затягивает по префиксу и другие ноды (Xray сопоставляет selector по
    # ПРЕФИКСУ среди всех выходов): группа «b1» включает «b10» — лишний
    # адресат. Такая нода получает внутренний тег, который НЕ захватывается
    # префиксом ни одной записи селектора (и не захватывает служебные
    # выходы) — «b10-internal» всё ещё начинается с «b1», поэтому кандидат
    # с префиксом «n-».
    node_captured = {t for t in node_tags
                     if any(s != t and t.startswith(s) and s in node_set
                            for s in selector_entries)}
    colliding = list(dict.fromkeys(service_colliding + sorted(node_captured)))
    if not colliding and not risky:
        return list(node_tags), warnings

    used = set(all_tags)
    renames: dict[str, str] = {}

    def _free(candidate: str) -> bool:
        return candidate not in used and \
            not any(s.startswith(candidate) for s in service_tags) and \
            not any(candidate.startswith(s) for s in selector_entries)

    for t in colliding:
        candidate = f"{t}-internal"
        if not _free(candidate):
            candidate = f"n-{t}"
        suffix = 2
        while not _free(candidate):
            candidate = f"n-{t}-{suffix}"
            suffix += 1
        used.add(candidate)
        renames[t] = candidate
        if t in node_captured and t not in service_colliding:
            reason = ("запись селектора затягивает ноду по префиксу: Xray "
                      "включил бы её в группу помимо намеченной ноды")
        else:
            reason = ("префикс служебного выхода: Xray затянул бы её в "
                      "группу и пустил бы трафик напрямую")
        warnings.append(
            f"нода «{t}» — {reason}. Присвоен внутренний тег "
            f"«{candidate}»")

    def _rename(value):
        return renames.get(value, value)

    def _resolve_selector_entry(entry: str) -> list[str]:
        """Одна запись селектора -> список тегов выходов.

        Точное переименование ноды — один тег; «опасный» префикс (захват
        сервиса) заменяется явными тегами совпавших нод (после переимено-
        вания) — группа сохраняет назначение, но не затягивает служебный
        выход (аудит 57cf174, R01).
        """
        if entry in renames:
            return [renames[entry]]
        if entry in risky:
            matched = [renames.get(t, t) for t in node_tags
                       if _prefix_captures(entry, t)]
            if matched:
                return matched
        return [entry]

    for o in outbounds:
        if isinstance(o, dict) and o.get("tag") in renames:
            o["tag"] = renames[o["tag"]]
    for rule in routing.get("rules") or []:
        if isinstance(rule, dict) and rule.get("outboundTag") in renames:
            rule["outboundTag"] = renames[rule["outboundTag"]]
    for bal in routing.get("balancers") or []:
        if not isinstance(bal, dict):
            continue
        if isinstance(bal.get("selector"), list):
            resolved: list[str] = []
            for s in bal["selector"]:
                resolved.extend(_resolve_selector_entry(str(s)))
            bal["selector"] = resolved
        if bal.get("fallbackTag") in renames:
            bal["fallbackTag"] = renames[bal["fallbackTag"]]
    for key in ("observatory", "burstObservatory"):
        obs = cfg.get(key)
        if isinstance(obs, dict) and isinstance(obs.get("subjectSelector"), list):
            resolved_obs: list[str] = []
            for s in obs["subjectSelector"]:
                resolved_obs.extend(_resolve_selector_entry(str(s)))
            obs["subjectSelector"] = resolved_obs

    return [renames.get(t, t) for t in node_tags], warnings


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


def _balancer_refs_cover_nodes(cfg: dict, balancer_rules: list,
                               node_tags: list[str]) -> bool:
    """Покрывает ли каждая ССЫЛКА ``balancerTag`` правила хотя бы одну ноду.

    В отличие от ``balancer_covers_nodes`` (объединяет селекторы всех групп и
    наблюдателей), проверяем именно те группы, на которые ссылается правило:
    посторонняя группа не должна маскировать пустой набор у активной — иначе
    xray уводит трафик этой группы в её ``fallbackTag`` (``direct``), а статус
    покажет «VPN подключён» (issue #3 ревью, R01). Пустой набор нод — не
    приговор: судить не о чем, считаем покрытым.
    """
    if not node_tags:
        return True
    routing = cfg.get("routing") if isinstance(cfg.get("routing"), dict) else {}
    by_tag = {str(b.get("tag")): b
              for b in (routing.get("balancers") or []) if isinstance(b, dict)}
    for rule in balancer_rules:
        tag = rule.get("balancerTag") if isinstance(rule, dict) else None
        if not tag:
            continue
        bal = by_tag.get(str(tag))
        if bal is None or not balancer_selects_nodes(bal, node_tags):
            return False
    return True


def _balancer_ref_broken(rule: dict, by_tag: dict,
                         node_tags: list[str]) -> bool:
    """Сломана ли ССЫЛКА ``balancerTag`` этого правила (аудит c2dbaa8, R03).

    Ссылка проверяется в контексте ЕЁ группы: сломанная группа не должна
    менять маршрут исправной. Сосланная на несуществующую группу ссылка сюда
    не входит — её обрабатывает отдельный блок висячих ссылок.
    """
    ref = rule.get("balancerTag")
    if not ref:
        return False
    bal = by_tag.get(str(ref))
    if bal is None:
        return False
    return not balancer_selects_nodes(bal, node_tags)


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

    # issue #3 ревью, R01 (аудит c2dbaa8): шаблоны селекторов раскрываем в
    # явные теги нод ДО всей логики выбора маршрута — Xray шаблон понимает
    # только как префикс, и ``selector=["b*"]`` дал бы ему пустой набор.
    warnings += resolve_glob_selectors(cfg, list(node_tags or []))

    # Отдельный вход Bot API. Подписка теоретически может принести свой inbound
    # с тем же тегом или занятым портом — такой убираем, иначе xray не поднимется
    # на занятом 10810 или «склеит» два входа с одним тегом. Фильтр идёт ДО
    # присвоения портов: иначе заведомо удаляемый вход занял бы порт другому.
    inbounds = [inb for inb in (cfg.get("inbounds") or [])
                if not (isinstance(inb, dict)
                        and (inb.get("tag") == telegram_api_tag
                             or safe_int(inb.get("port"), 0) == telegram_api_port))]

    # issue #3 ревью, R06 (аудит c2dbaa8): два SOCKS-входа подписки раньше
    # получали ОДИН порт по умолчанию — xray не стартовал на занятом порту.
    # Порты назначаются уникально: база socks/http, конфликт снимается
    # инкрементом; служебный порт Bot API занят заранее.
    api_port = safe_int(telegram_api_port, 0)
    used_ports: set[int] = {api_port}

    def _assign_port(inb: dict, base: int | None) -> None:
        if base is not None:
            port = safe_int(base, 1, low=1, high=65535)
        else:
            port = safe_int(inb.get("port"), 0)
        if port <= 0:
            return  # порт не задан и не выводится из базы — не трогаем
        if port in used_ports:
            # Аудит d5d0ed4, R06: поиск свободного порта во всём разрешённом
            # диапазоне. Инкремент до потолка оставлял дубликат (два SOCKS при
            # 65535 получали один и тот же порт).
            while port in used_ports and port < 65535:
                port += 1
            if port in used_ports:
                port = 1
                while port in used_ports and port <= 65535:
                    port += 1
        used_ports.add(port)
        inb["port"] = port

    for inb in inbounds:
        if not isinstance(inb, dict):
            continue
        inb["listen"] = "127.0.0.1"
        protocol_name = inb.get("protocol")
        if protocol_name == "socks":
            _assign_port(inb, socks_port)
        elif protocol_name == "http":
            _assign_port(inb, http_port)
        else:
            _assign_port(inb, None)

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

    # Block-выход (blackhole) определяем ДО маршрутов: на него ссылаются и
    # правило Bot API, и гашение висячих balancerTag (issue #3 ревью, R05).
    outbounds = cfg.get("outbounds")
    outbounds = outbounds if isinstance(outbounds, list) else []
    block_tag = ""
    for outbound in outbounds:
        if (isinstance(outbound, dict) and outbound.get("protocol") == "blackhole"
                and outbound.get("tag")):
            block_tag = str(outbound["tag"])
            break
    if not block_tag:
        # issue #3 ревью, R05: имя служебного block обязано быть свободным —
        # если подписка принесла ЛЮБОЙ outbound с тегом telegram-api-block
        # (например, freedom), дубль тега отверг бы весь конфиг («existing tag
        # found»). Резервируем свободное имя.
        block_tag = telegram_api_block_tag
        used = {str(o.get("tag")) for o in outbounds if isinstance(o, dict)}
        suffix = 1
        while block_tag in used:
            block_tag = f"{telegram_api_block_tag}-{suffix}"
            suffix += 1
        outbounds.append({"tag": block_tag, "protocol": "blackhole"})
    cfg["outbounds"] = outbounds

    # R01 (аудит d5d0ed4): до публикации конфигурации снимаем коллизию
    # префиксов — нода, чей тег совпадает с началом служебного выхода,
    # получает внутренний тег. Делается после добавления block-выхода: он
    # тоже служебный и должен участвовать в проверке. nd перепривязывается —
    # вся логика выбора ниже работает уже с новыми тегами.
    nd, collision_warnings = resolve_prefix_collisions(cfg, nd)
    warnings += collision_warnings

    target = nd[node_index] if node_index >= 0 else ""
    if not target and balancer_rules and not has_balancers:
        # Правило ссылается на балансировщик, которого в подписке нет: xray такой
        # конфиг не примет, поэтому остаётся только первая нода.
        target = nd[0] if nd else ""
    if not target and has_balancers and balancer_rules:
        by_tag = {str(b.get("tag")): b
                  for b in (routing.get("balancers") or [])
                  if isinstance(b, dict)}
        if not nd:
            # Аудит c2dbaa8, R04: нод нет вовсе — туннель не поднимается.
            # Балансировщик с пустым набором уводит трафик в fallbackTag
            # (в подписках `direct`), а статус показал бы «подключено».
            # Fail-closed: маршруты, зависящие от группы, ведём в block.
            # Явные прямые правила (outboundTag) не трогаем — это явные
            # исключения профиля.
            for rule in balancer_rules:
                rule.pop("balancerTag", None)
                rule["outboundTag"] = block_tag
            warnings.append("нет ни одной ноды — туннель не поднимается, "
                            "маршруты, зависящие от балансировщика, "
                            "переключены на block")
        else:
            # Аудит c2dbaa8, R03: каждая ССЫЛКА balancerTag проверяется в
            # контексте СВОЕЙ группы — сломанная группа не меняет маршрут
            # исправной. Сломанные ссылки переписываются на первую ноду,
            # живые остаются на своих балансировщиках.
            broken = [rule for rule in balancer_rules
                      if _balancer_ref_broken(rule, by_tag, nd)]
            if broken and len(broken) == len(balancer_rules):
                # Сломаны все группы: прежний путь — весь режим «Авто»
                # переключается на первую ноду (issue #3 ревью, R01).
                warnings.append("селектор балансировщика не совпал ни с одной "
                                "нодой — режим «Авто» переключаю на первую "
                                "ноду")
                target = nd[0] if nd else ""
            elif broken:
                warnings.append("селектор балансировщика не совпал ни с одной "
                                "нодой — маршруты сломанных групп переключены "
                                "на первую ноду, исправные не тронуты")
                for rule in broken:
                    rule.pop("balancerTag", None)
                    rule["outboundTag"] = nd[0]
    if target:
        # Явный выбор ноды (или сломанный балансировщик): правило с balancerTag
        # переписываем на outboundTag, а сам балансировщик с observatory убираем —
        # без этого xray ругается на balancerTag без balancers.
        for rule in balancer_rules:
            rule.pop("balancerTag", None)
            rule["outboundTag"] = target
        strip_balancers(cfg)
        # issue #3 ревью, R03: явный выбор ноды обязан менять и ОБЫЧНЫЙ маршрут,
        # а не только правила с balancerTag. Xray шлёт трафик без совпавшего
        # правила в ПЕРВЫЙ outbound, а общие правила выбора узла (outboundTag =
        # тег ноды без условий) жёстко привязаны к своей ноде — оба ведут бы на
        # прежнюю ноду, и выбор B оставался бы фиктивным. Поэтому: выбранную ноду
        # ставим стандартным выходом (в начало списка), а общие правила выбора
        # узла переводим на неё. Специальные маршруты (с условиями domain/ip/
        # port/inboundTag/...) и block не трогаем.
        outbounds_list = cfg.get("outbounds")
        if isinstance(outbounds_list, list):
            for pos, ob in enumerate(outbounds_list):
                if isinstance(ob, dict) and ob.get("tag") == target \
                        and pos > 0:
                    outbounds_list.insert(0, outbounds_list.pop(pos))
                    break
        # Аудит c2dbaa8, R02: «общее» правило выбора узла — не только словарь
        # с единственным ключом outboundTag. Правило, условия которого состоят
        # лишь из неадресных полей (type/network/protocol/inboundTag),
        # следует выбору ноды; правила с адресными исключениями (domain/ip/
        # port) остаются на своём выходе — маршрут зафиксирован профилем.
        for rule in routing.get("rules") or []:
            if not isinstance(rule, dict):
                continue
            if rule.get("outboundTag") in nd and \
                    not (set(rule.keys()) - _SELECTION_RULE_KEYS):
                rule["outboundTag"] = target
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

    # issue #3 ревью, R05: balancerTag, ссылающийся на необъявленную группу, —
    # висячая ссылка. Пока есть чем заменить (target или первая нода), правило
    # переписано выше; когда нод нет и группы не объявлена, xray отверг бы ВЕСЬ
    # конфиг («balancer ghost not found») и туннель не поднялся бы вовсе. Гасим
    # висячую ссылку в block-выход — закрытый маршрут лучше нерабочего туннеля.
    if not target:
        declared = {str(b.get("tag"))
                    for b in (routing.get("balancers") or [])
                    if isinstance(b, dict)}
        for rule in balancer_rules:
            if not isinstance(rule, dict):
                continue
            ref = rule.get("balancerTag")
            if ref and str(ref) not in declared:
                rule.pop("balancerTag", None)
                rule["outboundTag"] = block_tag
                warnings.append(
                    f"правило ссылается на балансировщик «{ref}», которого нет "
                    "в подписке — переключаю маршрут на block")

    # Bot API (api.telegram.org) — свой вход в этом же Xray. Куда его вести,
    # решает уже выбранный выход: явный тег ноды или балансировщик «Авто».
    # Хардкодить "proxy" нельзя — теги приходят из подписки. Нет ни ноды, ни
    # балансировщика — вход всё равно ставим, но только с block: пусть лучше
    # порт закрыт, чем ходит напрямую мимо туннеля.
    api_exit: dict = {}
    if target:
        api_exit = {"outboundTag": target}
    elif nd:
        # Есть ноды: балансировщик, покрывающий ноды, либо первая нода.
        # Аудит c2dbaa8, R01/R03: первый balancerTag в правилах не обязан
        # быть живым — берём группу, селектор которой реально покрывает
        # ноды, иначе API-вход ушёл бы в пустой набор (т.е. напрямую).
        by_tag_api = {str(b.get("tag")): b
                      for b in ((routing.get("balancers") or [])
                                if isinstance(routing, dict) else [])
                      if isinstance(b, dict)}
        for rule in balancer_rules:
            if isinstance(rule, dict) and rule.get("balancerTag"):
                bal = by_tag_api.get(str(rule["balancerTag"]))
                if bal is not None and balancer_selects_nodes(bal, nd):
                    api_exit = {"balancerTag": str(rule["balancerTag"])}
                    break
        if not api_exit:
            # «Авто», а балансировщика в подписке нет (или он не в правилах):
            # balancerTag взять неоткуда. Без выхода правило API не создаётся,
            # и вход закрыт в block — Bot API молча не работает на живом
            # туннеле. Ведём его на первую ноду; глобальные правила подписки
            # при этом не переписываются, это фолбэк только для API.
            api_exit = {"outboundTag": nd[0]}
    # issue #3 ревью, R02: нод нет вовсе — выхода нет, и вход Bot API остаётся
    # только в block. Раньше здесь брался balancerTag правила, а его группа с
    # пустым выбором и fallbackTag=direct пускала трафик напрямую мимо туннеля.

    # Порядок важен: сначала «этот вход + этот домен» → VPN, потом «всё
    # остальное из этого входа» → block (иначе через вход пойдёт любой сайт), и
    # только затем глобальное правило домена для остальных входов Xray.
    # issue #3 ревью, R04: `api.telegram.org` без префикса Xray сопоставляет
    # свободно — запросы вида `api.telegram.org.example.test` тоже попадали под
    # правило и шли через прокси. Для точного имени используем `full:` — он
    # совпадает только с самим доменом, а не с подстрокой/чужим доменом.
    api_domain = "full:" + telegram_api_domain
    api_rules: list[dict] = []
    if api_exit:
        api_rules.append({"inboundTag": [telegram_api_tag],
                          "domain": [api_domain], **api_exit})
    api_rules.append({"inboundTag": [telegram_api_tag], "outboundTag": block_tag})
    if api_exit:
        api_rules.append({"domain": [api_domain], **api_exit})
    existing_rules = routing.get("rules")
    routing["rules"] = api_rules + (
        existing_rules if isinstance(existing_rules, list) else [])
    cfg["routing"] = routing

    cfg["log"] = {"loglevel": "warning", "error": str(xray_log), "access": "none"}
    return cfg, warnings

#!/usr/bin/env python3
"""Каркас таблицы CONTRACT (фаза 6, подшаг 6B, PLAN §8).

Источники (монорепо — рабочие копии apps/):
* tray ``apps/bypass-tray/src/bypass_tray/api.py`` — ``ACTIONS``
  (белый список), ``Api._handlers`` (имя → метод ``_a_*``), методы-
  обработчики (AST: докстринг, ключи ``params``, I/O-маркеры, флаг
  ``JOB_ACTIONS``);
* omarchy ``apps/bypass-omarchy/lib/omavpn_core/api.py`` — имена
  методов из ветвей ``if method ==``/``in``, ключи ``params`` внутри
  ветви, вызовы (побочные эффекты), ``jobs.submit`` (фоновость).

Вывод — каркас (markdown в stdout): имена + подсказки (докстринги/ключи/
вызовы/I-O). Таблица CONTRACT.md доводится ВРУЧНУЮ по каркасу и исходникам
(ответ/побочные эффекты — смысл, не grep); тулза гарантирует покрытие
имён и дрейф-пин (``tests/test_contract_table.py`` сверяет таблицу с
источниками).

Запуск: ``python tools/contract_table.py [--out FILE]``.
"""

from __future__ import annotations

import argparse
import ast
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TRAY_API = ROOT / "apps" / "bypass-tray" / "src" / "bypass_tray" / "api.py"
OMARCHY_API = ROOT / "apps" / "bypass-omarchy" / "lib" / "omavpn_core" / "api.py"

#: Корни вызовов-подсказок побочных эффектов (модули обработчика tray).
_CALL_ROOTS = ("config", "xray", "actions", "state", "paths", "history",
               "traffic", "blocked", "theme", "wizard", "vpn", "profiles",
               "links", "zapret", "networks", "routes")

#: I/O-маркеры тела обработчика (категории инвентаря side-effects.md).
IO_MARKERS = {
    "subprocess": ("subprocess.run", "subprocess.Popen", "actions."),
    "winreg": ("winreg",),
    "urllib": ("urllib.request", "urlopen", "http_get", "_http_get"),
    "socket": ("socket.", "create_connection"),
    "psutil": ("psutil",),
    "threading": ("threading.",),
    "shutil": ("shutil.",),
    "fs-write": ("write_text", "atomic_write", "save_config",
                 "save_settings", "json.dump", "save_json"),
    "fs-remove": ("unlink", "os.remove", "rmtree"),
    "system": ("systemctl", "sc.exe", "taskkill", "netsh", "runas",
               "ShellExecute"),
}


def _tray_extract() -> dict:
    """Имена + обработчики tray: имя → (докстринг, ключи params, I/O, job)."""
    tree = ast.parse(TRAY_API.read_text(encoding="utf-8"))
    actions: tuple = ()
    job_actions: tuple = ()
    handlers: dict[str, str] = {}
    methods: dict[str, ast.FunctionDef] = {}
    for node in ast.walk(tree):
        if isinstance(node, ast.Assign):
            for target in node.targets:
                if not isinstance(target, ast.Name):
                    continue
                if target.id == "ACTIONS":
                    actions = tuple(
                        elt.value for elt in node.value.elts
                        if isinstance(elt, ast.Constant))
                elif target.id == "JOB_ACTIONS":
                    job_actions = tuple(
                        elt.value for elt in node.value.elts
                        if isinstance(elt, ast.Constant))
        if isinstance(node, ast.ClassDef) and node.name == "Api":
            for item in node.body:
                if isinstance(item, ast.FunctionDef):
                    methods[item.name] = item
            # _handlers присваивается внутри __init__ (вложенный уровень) —
            # ищем рекурсивно.
            for sub in ast.walk(node):
                if (isinstance(sub, ast.Assign)
                        and any((isinstance(t, ast.Name)
                                 and t.id == "_handlers")
                                or (isinstance(t, ast.Attribute)
                                    and t.attr == "_handlers")
                                for t in sub.targets)
                        and isinstance(sub.value, ast.Dict)):
                    for key, value in zip(sub.value.keys, sub.value.values,
                                          strict=True):
                        if (isinstance(key, ast.Constant)
                                and isinstance(value, ast.Attribute)):
                            handlers[str(key.value)] = value.attr
    out = {}
    for name, method_name in handlers.items():
        method = methods.get(method_name)
        info = {"doc": "", "params": [], "calls": [], "io": [],
                "job": name in job_actions}
        if method is not None:
            doc_lines = (ast.get_docstring(method) or "").splitlines()
            info["doc"] = doc_lines[0] if doc_lines else ""
            for sub in ast.walk(method):
                if isinstance(sub, ast.Call):
                    func = sub.func
                    if not isinstance(func, ast.Attribute):
                        continue
                    # Ключи ЗАПРОСА: только receiver args/params (не
                    # outcome.get/plan.get — это ключи ответа).
                    receiver = (isinstance(func.value, ast.Name)
                                and func.value.id in ("args", "params"))
                    if (func.attr == "get" and receiver and sub.args
                            and isinstance(sub.args[0], ast.Constant)
                            and isinstance(sub.args[0].value, str)):
                        info["params"].append(sub.args[0].value)
                    elif (func.attr == "_optional_index"
                          and len(sub.args) >= 2
                          and isinstance(sub.args[1], ast.Constant)):
                        info["params"].append(sub.args[1].value)
                    full = _dotted(func)
                    for category, marks in IO_MARKERS.items():
                        if any(mark in full for mark in marks):
                            if category not in info["io"]:
                                info["io"].append(category)
                    # Вызовы-подсказки побочных эффектов: корень из белого
                    # списка (app/jobs/config/xray/actions/...).
                    root = func.value
                    if (isinstance(root, ast.Attribute)
                            and root.attr == "app"
                            and isinstance(root.value, ast.Name)
                            and root.value.id == "self"):
                        info["calls"].append("app." + func.attr)
                    elif isinstance(root, ast.Name) and root.id in _CALL_ROOTS:
                        info["calls"].append(f"{root.id}.{func.attr}")
                elif isinstance(sub, ast.Subscript):
                    # args["k"] — ключ запроса.
                    value = sub.value
                    if (isinstance(value, ast.Name)
                            and value.id in ("args", "params")
                            and isinstance(sub.slice, ast.Constant)
                            and isinstance(sub.slice.value, str)):
                        info["params"].append(sub.slice.value)
        info["params"] = sorted(set(info["params"]))
        info["calls"] = sorted(set(info["calls"]))
        out[name] = info
    return {"actions": actions, "job_actions": job_actions,
            "unhandled": sorted(set(actions) - set(handlers)), "methods": out}


def _dotted(node: ast.expr) -> str:
    parts = []
    while isinstance(node, ast.Attribute):
        parts.append(node.attr)
        node = node.value
    if isinstance(node, ast.Name):
        parts.append(node.id)
    return ".".join(reversed(parts))


_METHOD_IF = re.compile(r'if method == "([^"]+)"')
_METHOD_IN = re.compile(r'if method in \(([^)]+)\)')
_QUOTED = re.compile(r'"([^"]+)"')
_PARAMS_GET = re.compile(r'params\.get\("([^"]+)"')
_PARAMS_KEY = re.compile(r'params\["([^"]+)"\]')
_OPTIONAL_INDEX = re.compile(r'_optional_index\(params, "([^"]+)"\)')
_JOBS_SUBMIT = re.compile(r'jobs\.submit\(')

#: Групповые множества диспетча: имена живут в frozenset/dict, а не в
#: if-строках (``if method in SERVICE_METHODS`` и т.п.).
_GROUP_SETS = ("SERVICE_METHODS", "PRESET_METHODS", "TRANSFER_METHODS",
               "WIZARD_METHODS")


def _omarchy_extract() -> dict:
    """Имена методов omarchy + ключи params/вызовы по ветвям диспетча."""
    text = OMARCHY_API.read_text(encoding="utf-8")
    lines = text.splitlines()
    branches: list[tuple[int, list[str]]] = []
    for index, line in enumerate(lines):
        match = _METHOD_IF.search(line)
        if match:
            branches.append((index, [match.group(1)]))
            continue
        match = _METHOD_IN.search(line)
        if match:
            names = _QUOTED.findall(match.group(1))
            branches.append((index, names))
    out: dict[str, dict] = {}
    for start, names in branches:
        # Тело ветви — до следующей строки того же/меньшего отступа
        # (иначе срез течёт за границы диспетча: хвосты JsonRpcServer и т.п.).
        indent = len(lines[start]) - len(lines[start].lstrip())
        end = len(lines)
        for follower in range(start + 1, len(lines)):
            line = lines[follower]
            if not line.strip():
                continue
            if len(line) - len(line.lstrip()) <= indent:
                end = follower
                break
        body = "\n".join(lines[start:end])
        params = sorted(set(_PARAMS_GET.findall(body))
                        | set(_PARAMS_KEY.findall(body))
                        | set(_OPTIONAL_INDEX.findall(body)))
        calls = sorted(set(re.findall(r"\b([a-z_]+\.[a-z_]+)\(", body)))
        info = {"params": params, "calls": calls,
                "job": bool(_JOBS_SUBMIT.search(body))}
        for name in names:
            out[name] = info
    # Динамические ветви диспетча (``method.startswith``): хвосты закреплены
    # в actions.py — refilter.on|off|update (``actions.refilter``),
    # tgws.start|stop|restart (``actions.tgws``).
    for name in ("refilter.on", "refilter.off", "refilter.update",
                 "tgws.start", "tgws.stop", "tgws.restart"):
        out.setdefault(name, {"params": [], "calls": [], "job": False})
    # Групповые множества/словари диспетча (имена не в if-строках):
    # SERVICE/PRESET/TRANSFER/WIZARD_METHODS + BOOL_SETTINGS (Api).
    tree = ast.parse(text)
    for node in ast.walk(tree):
        if not isinstance(node, (ast.Assign, ast.AnnAssign)):
            continue
        targets = node.targets if isinstance(node, ast.Assign) \
            else [node.target]
        names = {t.id for t in targets if isinstance(t, ast.Name)}
        if not (names & set(_GROUP_SETS)) and "BOOL_SETTINGS" not in names:
            continue
        value = node.value
        elements = ()
        if isinstance(value, ast.Dict):
            elements = tuple(key.value for key in value.keys
                             if isinstance(key, ast.Constant))
        elif (isinstance(value, ast.Call)
                and isinstance(value.func, ast.Name)
                and value.func.id == "frozenset" and value.args
                and isinstance(value.args[0], (ast.Set, ast.Tuple,
                                                ast.List))):
            elements = tuple(elt.value for elt in value.args[0].elts
                             if isinstance(elt, ast.Constant))
        for name in elements:
            out.setdefault(str(name), {"params": [], "calls": [],
                                       "job": False})
    return {"methods": out}


def _family(name: str) -> str:
    """Семья действия по префиксу (для группировки каркаса)."""
    head = name.replace(".", "_").split("_")[0]
    known = {"proxy", "vpn", "zapret", "tun", "droute", "telegram", "youtube",
             "discord", "scenario", "preset", "profile", "wizard", "health",
             "check", "components", "update", "install", "set", "sweep",
             "select", "pick", "route", "theme", "quiet", "transfer",
             "config", "jobs", "job", "status", "events", "diagnose",
             "guard", "autoheal", "local", "panic", "disable", "game",
             "system", "export", "import", "strategy", "refilter",
             "app", "checks"}
    if head in known:
        return head
    return name.split(".")[0].split("_")[0]


def _tray_markdown(data: dict) -> list[str]:
    lines = ["### tray — действия (источник: `api.py` ACTIONS/_handlers)",
             "",
             "| действие | семья | job | докстринг | ключи args | вызовы | I/O |",
             "|---|---|---|---|---|---|---|"]
    for name in data["actions"]:
        info = data["methods"].get(name, {})
        lines.append(
            f"| `{name}` | {_family(name)} | "
            f"{'да' if info.get('job') else ''} | "
            f"{info.get('doc', '')[:80]} | "
            f"{', '.join(info.get('params', []))} | "
            f"{', '.join(info.get('calls', [])[:6])} | "
            f"{', '.join(info.get('io', []))} |")
    if data["unhandled"]:
        lines.append("")
        lines.append(f"Внимание: в ACTIONS нет обработчика: "
                     f"{', '.join(data['unhandled'])}")
    return lines


def _omarchy_markdown(data: dict) -> list[str]:
    lines = ["### omarchy — методы (источник: `api.py` ветви диспетча)",
             "",
             "| метод | семья | job | ключи params | вызовы |",
             "|---|---|---|---|---|"]
    for name in sorted(data["methods"]):
        info = data["methods"][name]
        lines.append(
            f"| `{name}` | {_family(name)} | "
            f"{'да' if info.get('job') else ''} | "
            f"{', '.join(info.get('params', []))} | "
            f"{', '.join(info.get('calls', [])[:6])} |")
    return lines


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, default=None,
                        help="файл вывода (по умолчанию — stdout)")
    args = parser.parse_args()

    tray = _tray_extract()
    omarchy = _omarchy_extract()
    lines = ["<!-- Каркас CONTRACT (фаза 6B) — тулза tools/contract_table.py."
             " Таблица доводится вручную по исходникам; дрейф-пин:"
             " tests/test_contract_table.py. -->", ""]
    lines += _tray_markdown(tray)
    lines.append("")
    lines += _omarchy_markdown(omarchy)
    text = "\n".join(lines) + "\n"

    if args.out is not None:
        args.out.write_text(text, encoding="utf-8")
        print(f"записано: {args.out} "
              f"(tray {len(tray['actions'])} + omarchy "
              f"{len(omarchy['methods'])} имён)")
    else:
        sys.stdout.write(text)
    return 0


if __name__ == "__main__":
    sys.exit(main())

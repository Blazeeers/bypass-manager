"""Ревью кнопок «Главной» после 9d6b3eb (ветка fix/dashboard-buttons).

Проверяется поведение, а не реализация:

* ``NetworkMap.cycleTarget``/``cycleDomainRow`` выбирают следующее состояние по
  сохранённому намерению потока (``intended``), а не по фактическому резервному
  ``path``: при выключенном zapret/VPN клик иначе повторял бы то же значение;
* ``route.set`` получает только ``proxy|direct`` и никогда ``dpi|vpn``;
* цель без домена не отправляет подпись («Сервис») как домен;
* отказ агента объясняет, что нужно сделать (остановить/запустить zapret);
* ответ без подтверждения (null, строка, ``ok:false`` без reason) — это
  «не выполнено», а не успех;
* ``changed:false`` не обещает применение при перезапуске VPN;
* Re:filter листается от фактического состояния, а не повторяет включение;
* тумблеры веток шлют обратную команду и честно говорят про следующий снапшот;
* при недоступном агенте сообщение не затирается текстом успеха;
* ``TrafficPage`` различает настоящие ``session_*``/``day_*`` и ``null``.

QML запускается по-настоящему: offscreen Quickshell, настоящие
NetworkMap.qml/TrafficPage.qml из репозитория и фейковый агентский сокет,
который пишет method+params и отвечает JSON-RPC. Ничего живого не трогаем:
сокет свой, ``OMAVPN_CTL=/bin/false``, привилегированные методы не вызываются.

Готовность агента определяется явным ``test.ping`` и ожиданием его ответа, а не
пустой заметкой и фиксированными паузами: фейковый сервер отвечает на ping во
всех режимах, харнесс ждёт подтверждения перед каждым шагом.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import shutil
import socketserver
import subprocess
import tempfile
import threading

import pytest

from omavpn_core.netmap import build_map

REPO_ROOT = Path(__file__).resolve().parents[1]
PLUGIN = REPO_ROOT / "shell-plugin" / "bypass-status"

# Временные артефакты прогона: по умолчанию в разрешённом каталоге,
# переопределяется переменной, чтобы файл оставался переносимым.
TMP_BASE = Path(os.environ.get("OMAVPN_QML_TEST_DIR", "/tmp/opencode/bypass-409-tests"))

QML_IMPORT_PATH = os.environ.get("QML_IMPORT_PATH", "/tmp/opencode/qmlmods")

# Методы, которые нас интересуют в записях фейкового агента, в порядке вызовов.
# Список — контракт: шаг без вызова просто отсутствует.
INTERESTING = (
    "youtube.via_vpn", "discord.via", "telegram.mode", "route.set",
    "zapret.stop", "zapret.start", "refilter.on", "refilter.off",
    "vpn.on", "vpn.off", "tgws.start", "tgws.stop",
)

# Шаг -> (метод, params) основного прогона. Шаги без вызова
# (service.nodomain/row.nodomain) проверяются отдельно: их вызовов быть не должно.
EXPECTED_CALLS = (
    ("youtube.vpn", "youtube.via_vpn", {"value": False}),
    ("youtube.dpi", "youtube.via_vpn", {"value": True}),
    ("discord.dpi", "discord.via", {"value": "vpn"}),
    ("discord.vpn", "discord.via", {"value": "zapret"}),
    ("telegram.direct", "telegram.mode", {"mode": "proxy"}),
    ("telegram.vpn", "telegram.mode", {"mode": "direct"}),
    ("service.direct", "route.set", {"domain": "api.example.com", "path": "proxy"}),
    ("service.vpn", "route.set", {"domain": "api.example.com", "path": "direct"}),
    ("blocked.off", "refilter.on", {}),
    ("blocked.on", "refilter.off", {}),
    ("confirm.null", "route.set", {"domain": "null.example.com", "path": "direct"}),
    ("confirm.string", "route.set", {"domain": "boom.example.com", "path": "direct"}),
    ("confirm.false", "route.set", {"domain": "nofalse.example.com", "path": "direct"}),
    ("zapret.stop", "zapret.stop", {}),
    ("zapret.start", "zapret.start", {}),
    ("row.youtube", "youtube.via_vpn", {"value": False}),
    ("row.vpn", "route.set", {"domain": "example.org", "path": "direct"}),
    ("row.direct", "route.set", {"domain": "case.example.net", "path": "proxy"}),
)

# Ответы фейкового агента, которые не являются подтверждением действия.
# Ключ — домен в route.set: так политика ответа привязана к шагу, а не к порядку
# вызовов.
UNCONFIRMED = {
    "null.example.com": None,                       # result=null
    "boom.example.com": "boom",                     # result — строка
    "nofalse.example.com": {"ok": False},           # ok:false без reason
}

SHELL_QML = r"""
import QtQuick
import Quickshell
// components/pages — симлинки на плагин (как в demo/): Quickshell не резолвит
// импорт вне корня конфига. Так харнесс видит живые QML и Backend-синглтон.
import "components"

Item {
  id: shell
  width: 700
  height: 900

  property string mode: "__MODE__"
  property var map: null
  property var steps: []
  property int idx: 0
  property var current: null
  // Цель со смешанными намерениями доменов приходит из python-теста: карту
  // собирает netmap.build_map, харнесс не повторяет её сборку.
  property var mixedTarget: null
  // Фазы: ping (ждём ответ на явный test.ping) -> step -> wait (ответ шага).
  property string phase: "ping"
  property bool pong: false
  property int barrierTicks: 0
  property string rpcError: ""
  property real deadline: 0
  property real nextPing: 0
  property bool finished: false

  Component.onCompleted: {
    if (shell.mode === "mixed")
      shell.mixedTarget = JSON.parse(Quickshell.env("OMAVPN_TEST_MIXED_TARGET") || "null")
    if (shell.mode === "full")
      shell.checkTraffic()
    shell.steps = shell.scenario(shell.mode)
    shell.bootMap()
  }

  function url(rel) { return Qt.resolvedUrl(rel) }

  function obs(key, value) {
    console.log("OBS " + JSON.stringify({ key: String(key), value: value }))
  }

  function finish() {
    if (shell.finished)
      return
    shell.finished = true
    console.log("DONE " + shell.mode)
    Qt.exit(0)
  }

  // --- TrafficPage: null против настоящих чисел -------------------------
  function checkTraffic() {
    var comp = Qt.createComponent(shell.url("pages/TrafficPage.qml"))
    if (comp.status === Component.Error) {
      shell.obs("traffic.error", String(comp.errorString()))
      return
    }
    var missing = { traffic: { rx: 1, tx: 2, rx_total: 1111, tx_total: 2222,
        session_rx: null, session_tx: null, day_rx: null, day_tx: null,
        iface: "omavpn0", updated: 0, series: [] } }
    var a = comp.createObject(shell, { width: 640, snapshot: missing })
    if (a === null) {
      shell.obs("traffic.error", "createObject null (missing)")
    } else {
      shell.obs("traffic.missing", {
        caption: String(a.sessionCaption),
        hasSession: a.hasSession === true,
        hasDay: a.hasDay === true,
        sessionRx: Number(a.sessionRx),
        sessionTx: Number(a.sessionTx)
      })
      a.destroy()
    }
    var numbers = { traffic: { rx: 5, tx: 6, rx_total: 0, tx_total: 0,
        session_rx: 1024, session_tx: 2048, day_rx: 4096, day_tx: 8192,
        iface: "omavpn0", updated: 0, series: [] } }
    var b = comp.createObject(shell, { width: 640, snapshot: numbers })
    if (b === null) {
      shell.obs("traffic.error", "createObject null (numbers)")
    } else {
      shell.obs("traffic.numbers", {
        caption: String(b.sessionCaption),
        hasSession: b.hasSession === true,
        hasDay: b.hasDay === true,
        sessionRx: Number(b.sessionRx),
        dayRx: Number(b.dayRx)
      })
      b.destroy()
    }
  }

  // --- NetworkMap -------------------------------------------------------
  function bootMap() {
    var comp = Qt.createComponent(shell.url("components/NetworkMap.qml"))
    if (comp.status === Component.Error) {
      shell.obs("map.error", String(comp.errorString()))
      shell.finish()
      return
    }
    shell.map = comp.createObject(shell, { width: 640, height: 420,
                                           netmap: { targets: [] } })
    if (shell.map === null) {
      shell.obs("map.error", "createObject null")
      shell.finish()
      return
    }
    shell.deadline = Date.now() + 8000
    shell.nextPing = 0
    shell.phase = "ping"
  }

  function scenario(m) {
    if (m === "offline")
      return [
        { key: "offline",
          target: { id: "youtube", label: "YouTube", path: "direct",
                    intended: "vpn", domains: ["youtube.com"] } }
      ]
    if (m === "toggles")
      return [
        { key: "toggle.zapret.on", toggle: "toggleZapret", zapret: true },
        { key: "toggle.zapret.off", toggle: "toggleZapret", zapret: false },
        { key: "toggle.vpn.on", toggle: "toggleVpn", vpn: true },
        { key: "toggle.vpn.off", toggle: "toggleVpn", vpn: false },
        { key: "toggle.tgws.on", toggle: "toggleTgws", tgws: true },
        { key: "toggle.tgws.off", toggle: "toggleTgws", tgws: false }
      ]
    if (m === "mixed")
      return [
        { key: "mixed.first", mixed: 0 },
        { key: "mixed.second", mixed: 1 }
      ]
    if (m === "nochange")
      return [
        { key: "nochange.telegram",
          target: { id: "telegram", label: "Telegram", path: "vpn",
                    intended: "direct", domains: ["telegram.org"] } },
        { key: "nochange.route",
          target: { id: "svc:nc", label: "nochange.example.com", path: "direct",
                    intended: "vpn", domains: ["nochange.example.com"] } }
      ]
    return [
      { key: "youtube.vpn",
        target: { id: "youtube", label: "YouTube", path: "direct", intended: "vpn",
                  domains: ["youtube.com"] } },
      { key: "youtube.dpi",
        target: { id: "youtube", label: "YouTube", path: "vpn", intended: "dpi",
                  domains: ["youtube.com"] } },
      // Старый код считал по path: path=vpn -> повторно "zapret".
      { key: "discord.dpi",
        target: { id: "discord", label: "Discord", path: "vpn", intended: "dpi",
                  domains: ["discord.com"] } },
      // Старый код по path=direct -> повторно "vpn".
      { key: "discord.vpn",
        target: { id: "discord", label: "Discord", path: "direct", intended: "vpn",
                  domains: ["discord.com"] } },
      // Старый код по path=vpn -> повторно "direct".
      { key: "telegram.direct",
        target: { id: "telegram", label: "Telegram", path: "vpn", intended: "direct",
                  domains: ["telegram.org"] } },
      // Старый код по path=direct -> повторно "proxy".
      { key: "telegram.vpn",
        target: { id: "telegram", label: "Telegram", path: "direct", intended: "vpn",
                  domains: ["telegram.org"] } },
      { key: "service.direct",
        target: { id: "svc:api", label: "api.example.com", path: "vpn", intended: "direct",
                  domains: ["api.example.com"] } },
      { key: "service.vpn",
        target: { id: "svc:api", label: "api.example.com", path: "direct", intended: "vpn",
                  domains: ["api.example.com"] } },
      { key: "service.nodomain",
        target: { id: "svc:x", label: "Сервис", path: "direct", domains: [] } },
      // Re:filter листается от фактического состояния снапшота.
      { key: "blocked.off", blocked: true, refilter: false },
      { key: "blocked.on", blocked: true, refilter: true },
      // Ответы без подтверждения: должны стать «не выполнено», а не успехом.
      { key: "confirm.null",
        target: { id: "svc:null", label: "null.example.com", path: "direct",
                  intended: "vpn", domains: ["null.example.com"] } },
      { key: "confirm.string",
        target: { id: "svc:boom", label: "boom.example.com", path: "direct",
                  intended: "vpn", domains: ["boom.example.com"] } },
      { key: "confirm.false",
        target: { id: "svc:nofalse", label: "nofalse.example.com", path: "direct",
                  intended: "vpn", domains: ["nofalse.example.com"] } },
      { key: "zapret.stop", zapret: true },
      { key: "zapret.start", zapret: false },
      { key: "row.youtube",
        row: { label: "youtube.com", path: "direct",
               targetRef: { id: "youtube", label: "YouTube", path: "direct",
                            intended: "vpn", domains: ["youtube.com"] } } },
      // Строка домена: старый код считал по row.path=dpi -> повторно "proxy".
      { key: "row.vpn", row: { label: "example.org", path: "dpi", intended: "vpn" } },
      { key: "row.direct", row: { label: "case.example.net", path: "dpi",
                                  intended: "direct" } },
      { key: "row.nodomain", row: { label: "Сервис", path: "direct" } }
    ]
  }

  // Строки доменов — из настоящего destItems ветки: раскрытая категория сама
  // вставляет их в карту, и именно эти объекты получает MouseArea при клике.
  function domainRows(pathName) {
    var columns = shell.map.children
    for (var i = 0; i < columns.length; i++) {
      var kids = columns[i].children
      if (!kids)
        continue
      for (var k = 0; k < kids.length; k++) {
        var lane = kids[k]
        if (!lane || lane.pathName === undefined || String(lane.pathName) !== pathName)
          continue
        var out = []
        for (var d = 0; d < lane.destItems.length; d++)
          if (lane.destItems[d].isDomainRow === true)
            out.push(lane.destItems[d])
        return out
      }
    }
    return []
  }

  function applyStep(step) {
    shell.map.note = ""
    if (step.target !== undefined) {
      shell.map.refilterEnabled = step.refilter === true
      shell.map.cycleTarget(step.target)
      return
    }
    if (step.blocked !== undefined) {
      shell.map.refilterEnabled = step.refilter === true
      shell.map.cycleTarget({ id: "blocked", label: "Заблокированные",
                              path: "direct", domains: [] })
      return
    }
    if (step.row !== undefined) {
      shell.map.cycleDomainRow(step.row)
      return
    }
    if (step.mixed !== undefined) {
      // Цель уже собрана netmap.build_map: кладём её в карту как есть и берём
      // строки доменов из настоящего destItems ветки, а не собираем вручную.
      shell.map.netmap = { targets: [shell.mixedTarget], profiles: [] }
      // Ключ раскрытия — "cat:" + id адресата (netmap даёт "svc:steam").
      var key = "cat:" + String(shell.mixedTarget.id)
      if (!shell.map.isExpanded("direct", key))
        shell.map.toggleExpanded("direct", key)
      var rows = shell.domainRows("direct")
      if (step.mixed >= rows.length) {
        shell.map.note = "нет строки домена #" + step.mixed + " (строк: " + rows.length + ")"
        return
      }
      shell.map.cycleDomainRow(rows[step.mixed])
      return
    }
    if (step.zapret !== undefined) {
      shell.map.netmap = { targets: [], profiles: [],
                           zapret_active: step.zapret === true }
      shell.map.toggleZapret()
      return
    }
    if (step.toggle !== undefined) {
      shell.map.netmap = { targets: [], profiles: [],
                           zapret_active: step.zapret === true,
                           vpn_on: step.vpn === true,
                           tgws_on: step.tgws === true }
      shell.map[step.toggle]()
      return
    }
  }

  // Явный ping через Backend: готовность — это ответ на конкретный запрос, а не
  // пустая заметка NetworkMap. Заметка шага остаётся нетронутой.
  function ping() {
    shell.pong = false
    shell.rpcError = ""
    Backend.invoke("test.ping", {}, function (r, e) {
      if (e) {
        shell.rpcError = String(e)
        return
      }
      shell.pong = true
    })
    shell.nextPing = Date.now() + 300
  }

  function resetPing() {
    shell.phase = "ping"
    shell.pong = false
    shell.rpcError = ""
    shell.deadline = Date.now() + 8000
    shell.nextPing = 0
  }

  function tick() {
    if (shell.finished)
      return
    var now = Date.now()
    if (shell.phase === "ping") {
      if (shell.pong) {
        shell.phase = "step"
        shell.tick()
        return
      }
      // Без агента invoke отвечает синхронно ошибкой — это и есть готовность
      // к проверке «агент недоступен».
      if (shell.mode === "offline" && shell.rpcError !== "") {
        shell.phase = "step"
        shell.tick()
        return
      }
      if (now > shell.deadline) {
        shell.obs("map.error", "нет ответа на test.ping за 8 с: " + shell.rpcError)
        shell.finish()
        return
      }
      if (now >= shell.nextPing)
        shell.ping()
      return
    }
    if (shell.phase === "step") {
      if (shell.idx >= shell.steps.length) {
        shell.finish()
        return
      }
      shell.current = shell.steps[shell.idx]
      shell.applyStep(shell.current)
      // Барьер: шаг уже записан в тот же RPC-сокет, ставим за ним ping. Ответ
      // на ping доказывает, что ответ шага разобран и заметка окончательна.
      shell.pong = false
      shell.rpcError = ""
      shell.barrierTicks = 0
      Backend.invoke("test.ping", {}, function (r, e) {
        if (e) {
          shell.rpcError = String(e)
          return
        }
        shell.pong = true
      })
      shell.deadline = Date.now() + 8000
      shell.phase = "barrier"
      return
    }
    if (shell.phase === "barrier") {
      if (shell.pong || (shell.mode === "offline" && shell.rpcError !== "")) {
        // Пара тиков на случай, если ответ шага и ответ ping пришли разными
        // соединениями: заметку читаем только после этого.
        shell.barrierTicks += 1
        if (shell.barrierTicks >= 2) {
          shell.phase = "collect"
          shell.tick()
        }
        return
      }
      if (now > shell.deadline) {
        shell.obs("step." + shell.current.key, "<нет ответа на ping>")
        shell.idx += 1
        shell.resetPing()
      }
      return
    }
    // collect: заметка шага уже не изменится.
    shell.obs("step." + shell.current.key, String(shell.map.note))
    shell.idx += 1
    shell.resetPing()
  }

  Timer { interval: 20; repeat: true; running: true; onTriggered: shell.tick() }

  Timer {
    interval: 20000
    running: true
    onTriggered: {
      shell.obs("map.error", "харнесс не уложился в 20 с")
      shell.finish()
    }
  }
}
"""


class _Agent(socketserver.ThreadingUnixStreamServer):
    """Фейковый агент: пишет method+params, отвечает result для каждого id.

    policy:
      * ``dashboard`` — ok:true, но zapret.* отказывает по polkit, а домены из
        UNCONFIRMED получают не-подтверждающий ответ;
      * ``ok`` — ok:true на всё (тумблеры веток);
      * ``changed`` — ok:true + changed:false на всё, кроме test.ping.
    """

    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, path: str, policy: str = "dashboard") -> None:
        super().__init__(path, _Handler)
        self.records: list[dict] = []
        self.policy = policy


class _Handler(socketserver.StreamRequestHandler):
    def send(self, payload: dict) -> None:
        self.wfile.write(json.dumps(payload).encode() + b"\n")
        self.wfile.flush()

    def handle(self) -> None:
        server: _Agent = self.server  # type: ignore[assignment]
        for line in self.rfile:
            try:
                request = json.loads(line)
            except ValueError:
                continue
            method = request.get("method")
            params = request.get("params", {})
            server.records.append({"method": method, "params": params})
            if method == "events.watch":
                # Подписка живёт отдельным соединением; ответ безвреден.
                self.send({"jsonrpc": "2.0", "id": request.get("id"),
                           "result": {"ok": True}})
                continue
            result = self._result(server, method, params)
            self.send({"jsonrpc": "2.0", "id": request.get("id"), "result": result})

    @staticmethod
    def _result(server: _Agent, method: str, params: dict):
        if method == "test.ping":
            return {"ok": True}
        if server.policy == "changed":
            return {"ok": True, "changed": False}
        if server.policy == "dashboard":
            if method in ("zapret.stop", "zapret.start"):
                # Ровно как отдаёт polkit-отказ на живой машине.
                return {"ok": False, "error": "needs_privileges",
                        "reason": "Interactive authentication required"}
            if method == "route.set" and params.get("domain") in UNCONFIRMED:
                return UNCONFIRMED[params["domain"]]
        return {"ok": True}


class Run:
    def __init__(self, directory: Path, stdout: str, returncode: int,
                 records: list[dict]) -> None:
        self.dir = directory
        self.stdout = stdout
        self.returncode = returncode
        self.records = records
        self.observations: dict[str, object] = {}
        for line in stdout.splitlines():
            match = re.search(r"OBS (\{.*\})$", line)
            if not match:
                continue
            try:
                payload = json.loads(match.group(1))
            except ValueError:
                continue
            self.observations[str(payload["key"])] = payload["value"]

    def note(self, key: str) -> str:
        value = self.observations.get("step." + key)
        assert value is not None, (
            f"шаг {key} не дал наблюдения; stdout:\n{self.stdout}"
        )
        return str(value)

    def calls(self, method: str) -> list[dict]:
        return [item["params"] for item in self.records if item["method"] == method]


def _quickshell() -> str:
    for name in ("qs", "quickshell"):
        path = shutil.which(name)
        if path:
            return path
    pytest.skip("Quickshell не установлен")


def _new_dir(prefix: str) -> Path:
    TMP_BASE.mkdir(parents=True, exist_ok=True)
    return Path(tempfile.mkdtemp(prefix=prefix, dir=TMP_BASE))


# Системная копия Omarchy: из неё можно собрать qs.Commons, если в окружении
# нет готового QML_IMPORT_PATH. Путь к /tmp/opencode/qmlmods — не требование.
SYSTEM_SHELL = Path("/usr/share/omarchy/shell")


def _qml_import_path() -> str:
    """QML_IMPORT_PATH с qs.Commons; иначе — временный модуль из системного Omarchy."""
    given = Path(QML_IMPORT_PATH)
    if (given / "qs" / "Commons").is_dir():
        return str(given)
    if (SYSTEM_SHELL / "Commons").is_dir():
        fallback = TMP_BASE / "qmlmods"
        fallback.mkdir(parents=True, exist_ok=True)
        link = fallback / "qs"
        if not link.is_symlink() and not link.exists():
            link.symlink_to(SYSTEM_SHELL)
        if (link / "Commons").is_dir():
            return str(fallback)
    pytest.skip(
        "нет qs.Commons: QML_IMPORT_PATH=" + str(given)
        + " и " + str(SYSTEM_SHELL) + " недоступен"
    )


def _run_qml(directory: Path, socket_path: Path, mode: str,
             extra_env: dict[str, str] | None = None) -> Run:
    import_path = _qml_import_path()
    work = directory
    # Quickshell не резолвит импорт вне корня конфига, поэтому внутрь конфига
    # кладутся симлинки на плагин — ровно как в demo/ (не копии, не устаревшие
    # дубликаты: харнесс и демо читают живые файлы).
    for name in ("components", "pages"):
        link = work / name
        if not link.is_symlink() and not link.exists():
            link.symlink_to(PLUGIN / name)
    qml = SHELL_QML.replace("__MODE__", mode)
    config = work / "shell.qml"
    config.write_text(qml, encoding="utf-8")
    runtime = work / "runtime"
    runtime.mkdir(mode=0o700, exist_ok=True)
    home = work / "home"
    home.mkdir(exist_ok=True)
    env = {
        "HOME": str(home),
        "PATH": os.defpath,
        "XDG_RUNTIME_DIR": str(runtime),
        "QT_QPA_PLATFORM": "offscreen",
        "QML_IMPORT_PATH": import_path,
        "OMAVPN_SOCKET": str(socket_path),
        # Фолбэк `omavpnctl watch` должен падать сразу и ничего не менять.
        "OMAVPN_CTL": "/bin/false",
    }
    env.update(extra_env or {})
    result = subprocess.run(
        [_quickshell(), "-p", str(config)],
        env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        text=True, timeout=40,
    )
    return Run(work, result.stdout, result.returncode, [])


def _serve(directory: Path, mode: str, policy: str = "dashboard",
           extra_env: dict[str, str] | None = None) -> Run:
    socket_path = directory / "agent.sock"
    if not hasattr(socketserver, "ThreadingUnixStreamServer"):
        pytest.skip("нужен ThreadingUnixStreamServer")
    with _Agent(str(socket_path), policy) as server:
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        run = _run_qml(directory, socket_path, mode, extra_env)
        run.records = list(server.records)
        server.shutdown()
        worker.join(timeout=5)
    return run


@pytest.fixture(scope="module")
def dashboard() -> Run:
    return _serve(_new_dir("full-"), "full", "dashboard")


@pytest.fixture(scope="module")
def offline() -> Run:
    directory = _new_dir("offline-")
    return _run_qml(directory, directory / "no-such-agent.sock", "offline")


@pytest.fixture(scope="module")
def toggles() -> Run:
    return _serve(_new_dir("toggles-"), "toggles", "ok")


@pytest.fixture(scope="module")
def nochange() -> Run:
    return _serve(_new_dir("nochange-"), "nochange", "changed")


def _mixed_target() -> dict:
    """Настоящая цель сетевой карты: у доменов одного сервиса разное намерение.

    VPN и zapret выключены, поэтому proxy и direct дают одинаковый фактический
    путь direct и попадают в одну строку. Карту собирает netmap.build_map —
    харнесс её не повторяет.
    """
    state = {
        "vpn": {"state": "off"},
        "zapret": {"active": False},
        "tgwsproxy": {"running": False},
        "refilter": {"enabled": True, "loaded": True},
        "routes": {
            "entries": [
                {"domain": "steamcommunity.com", "path": "proxy", "reason": "маршрут"},
                {"domain": "steampowered.com", "path": "direct", "reason": "маршрут"},
            ],
            "overrides": [],
        },
    }
    result = build_map(state, {})
    return next(
        t for t in result["targets"] if "steamcommunity.com" in t["domains"]
    )


@pytest.fixture(scope="module")
def mixed() -> Run:
    target = _mixed_target()
    return _serve(
        _new_dir("mixed-"), "mixed", "ok",
        {"OMAVPN_TEST_MIXED_TARGET": json.dumps(target, ensure_ascii=False)},
    )


# --- A. Клики NetworkMap --------------------------------------------------

def test_youtube_click_uses_intended_vpn_not_fallback_path(dashboard):
    """intended=vpn при фактическом path=direct → youtube.via_vpn false.

    Старый код смотрел на path: path=direct отправлял true повторно.
    """
    calls = dashboard.calls("youtube.via_vpn")
    assert calls, "youtube.via_vpn не отправлен\n" + dashboard.stdout
    assert calls[0] == {"value": False}, calls[0]


def test_youtube_click_uses_intended_dpi(dashboard):
    """intended=dpi при фактическом path=vpn → youtube.via_vpn true.

    Старый код смотрел на path=vpn и отправлял false повторно.
    """
    calls = dashboard.calls("youtube.via_vpn")
    assert len(calls) >= 2, calls
    assert calls[1] == {"value": True}, calls[1]


def test_discord_click_uses_intended(dashboard):
    """intended=dpi/path=vpn → "vpn"; intended=vpn/path=direct → "zapret".

    Старый код повторял "zapret" и "vpn" соответственно.
    """
    calls = dashboard.calls("discord.via")
    assert [c["value"] for c in calls] == ["vpn", "zapret"], calls


def test_telegram_click_uses_intended(dashboard):
    """intended=direct/path=vpn → proxy; intended=vpn/path=direct → direct."""
    calls = dashboard.calls("telegram.mode")
    assert [c["mode"] for c in calls] == ["proxy", "direct"], calls


def test_route_set_switches_by_intended_and_only_proxy_or_direct(dashboard):
    calls = dashboard.calls("route.set")
    expected = [
        {"domain": "api.example.com", "path": "proxy"},
        {"domain": "api.example.com", "path": "direct"},
        {"domain": "null.example.com", "path": "direct"},
        {"domain": "boom.example.com", "path": "direct"},
        {"domain": "nofalse.example.com", "path": "direct"},
        {"domain": "example.org", "path": "direct"},
        {"domain": "case.example.net", "path": "proxy"},
    ]
    assert calls == expected, calls
    assert {c["path"] for c in calls} <= {"proxy", "direct"}, calls


def test_target_without_domain_is_not_sent_as_route(dashboard):
    """Подпись «Сервис» — не домен: agent не получает route.set."""
    domains = {c["domain"] for c in dashboard.calls("route.set")}
    assert "Сервис" not in domains, domains
    assert domains == {
        "api.example.com", "null.example.com", "boom.example.com",
        "nofalse.example.com", "example.org", "case.example.net",
    }, domains
    note = dashboard.note("service.nodomain")
    assert "у потока нет домена" in note, note


def test_domain_row_click_routes_real_domain(dashboard):
    note = dashboard.note("row.nodomain")
    assert "не домен" in note, note


def test_domain_row_with_target_delegates_to_target(dashboard):
    """Строка домена YouTube идёт тем же путём, что и цель (intended=vpn)."""
    calls = dashboard.calls("youtube.via_vpn")
    assert len(calls) == 3, calls
    assert calls[2] == {"value": False}, calls[2]


def test_domain_row_intended_vpn_overrides_fallback_path(dashboard):
    """intended=vpn при row.path=dpi → route.set path="direct".

    Старый код считал по row.path=dpi и отправлял "proxy" повторно.
    """
    calls = [c for c in dashboard.calls("route.set") if c["domain"] == "example.org"]
    assert calls == [{"domain": "example.org", "path": "direct"}], calls


def test_domain_row_explicit_direct_sends_proxy(dashboard):
    """intended=direct при row.path=dpi → route.set path="proxy"."""
    calls = [c for c in dashboard.calls("route.set")
             if c["domain"] == "case.example.net"]
    assert calls == [{"domain": "case.example.net", "path": "proxy"}], calls


def test_mixed_intent_group_clicks_each_domain_by_its_own_intent(mixed):
    """Steam proxy+direct при VPN/zapret off: одна строка, но два намерения.

    Строки доменов берутся из настоящего destItems (как их получает MouseArea).
    Клик по steamcommunity.com (intended=vpn) шлёт path=direct, по
    steampowered.com (intended=direct) — path=proxy. Без domain_intents обе
    строки унаследовали бы intended цели "vpn" и второй клик повторил бы direct.
    """
    calls = mixed.calls("route.set")
    assert calls == [
        {"domain": "steamcommunity.com", "path": "direct"},
        {"domain": "steampowered.com", "path": "proxy"},
    ], calls
    first = mixed.note("mixed.first")
    second = mixed.note("mixed.second")
    assert "steamcommunity.com" in first, first
    assert "steampowered.com" in second, second


def test_call_sequence_matches_steps(dashboard):
    """Порядок вызовов агента совпадает со сценарием кликов."""
    sent = [(item["method"], item["params"]) for item in dashboard.records
            if item["method"] in INTERESTING]
    expected = [(method, params) for _, method, params in EXPECTED_CALLS]
    assert sent == expected, f"agent получил {sent}\nожидалось {expected}"


def test_agent_denial_reports_privileges(dashboard):
    for key in ("zapret.stop", "zapret.start"):
        note = dashboard.note(key)
        assert "нужны права" in note, note
        assert "Interactive authentication required" in note, note


def test_agent_denial_names_the_action(dashboard):
    """Совет по методу идёт первым, reason службы — рядом, а не вместо него."""
    stop = dashboard.note("zapret.stop")
    start = dashboard.note("zapret.start")
    assert "остановите" in stop, stop
    assert "запустите" in start, start
    for note in (stop, start):
        assert "Interactive authentication required" in note, note


@pytest.mark.parametrize(("key", "fragment"), [
    ("confirm.null", "не подтвердил"),
    ("confirm.string", "boom"),
    ("confirm.false", "не подтвердил"),
])
def test_reply_without_confirmation_is_not_success(dashboard, key, fragment):
    """result=null / строка / ok:false без reason — «не выполнено», не успех.

    Старый invoke считал успехом любой ответ, кроме r.ok === false, а затем
    caller затирал заметку текстом «клик: …».
    """
    note = dashboard.note(key)
    assert note.startswith("не выполнено"), note
    assert fragment in note, note
    assert "клик:" not in note, note


def test_refilter_disabled_click_sends_on(dashboard):
    assert dashboard.calls("refilter.on") == [{}], dashboard.calls("refilter.on")
    note = dashboard.note("blocked.off")
    assert "включён" in note, note


def test_refilter_enabled_click_sends_off(dashboard):
    """refilterEnabled=true → клик выключает, а не повторяет refilter.on."""
    assert dashboard.calls("refilter.off") == [{}], dashboard.calls("refilter.off")
    note = dashboard.note("blocked.on")
    assert "выключен" in note, note


def test_unavailable_agent_note_is_not_replaced_by_success(offline):
    note = str(offline.observations.get("step.offline", ""))
    assert note, "cycleTarget не оставил сообщения\n" + offline.stdout
    assert "агент недоступен" in note, note
    assert "YouTube" not in note, note


# --- B. changed:false -----------------------------------------------------

def test_route_set_changed_false_reports_no_change(nochange):
    note = nochange.note("nochange.route")
    assert "изменений нет" in note or "уже так" in note, note
    assert "применится при перезапуске VPN" not in note, note


def test_telegram_changed_false_reports_no_change(nochange):
    """changed:false у Telegram — это «настройка сохранена», а не «уже так».

    CLI всегда пишет ручной оверрайд; changed=false значит лишь, что
    действующее правило sing-box не поменялось. Обещать «уже так» и
    «применится при перезапуске» здесь нельзя.
    """
    note = nochange.note("nochange.telegram")
    assert "настройка сохранена" in note, note
    assert "действующее правило не изменилось" in note, note
    assert "применится при перезапуске VPN" not in note, note
    assert "изменений нет" not in note, note
    assert "уже так" not in note, note


# --- C. Тумблеры веток ----------------------------------------------------

def test_zapret_toggle_sends_stop_then_start(toggles):
    assert toggles.calls("zapret.stop") == [{}], toggles.calls("zapret.stop")
    assert toggles.calls("zapret.start") == [{}], toggles.calls("zapret.start")
    for key in ("toggle.zapret.on", "toggle.zapret.off"):
        note = toggles.note(key)
        assert "следующим снапшотом" in note, note


def test_vpn_toggle_sends_off_then_on(toggles):
    assert toggles.calls("vpn.off") == [{}], toggles.calls("vpn.off")
    assert toggles.calls("vpn.on") == [{}], toggles.calls("vpn.on")
    for key in ("toggle.vpn.on", "toggle.vpn.off"):
        note = toggles.note(key)
        assert "следующим снапшотом" in note, note


def test_tgws_toggle_sends_stop_then_start(toggles):
    assert toggles.calls("tgws.stop") == [{}], toggles.calls("tgws.stop")
    assert toggles.calls("tgws.start") == [{}], toggles.calls("tgws.start")
    for key in ("toggle.tgws.on", "toggle.tgws.off"):
        note = toggles.note(key)
        assert "следующим снапшотом" in note, note


# --- D. TrafficPage: сеанс и сутки ---------------------------------------

def test_traffic_null_session_and_day_use_since_start_caption(dashboard):
    value = dashboard.observations.get("traffic.missing")
    assert value is not None, dashboard.stdout
    assert value["caption"] == "с запуска", value
    assert value["hasSession"] is False, value
    assert value["hasDay"] is False, value
    assert value["sessionRx"] == 1111, value
    assert value["sessionTx"] == 2222, value


def test_traffic_numbers_switch_to_session_and_day(dashboard):
    value = dashboard.observations.get("traffic.numbers")
    assert value is not None, dashboard.stdout
    assert value["caption"] == "за сеанс", value
    assert value["hasSession"] is True and value["hasDay"] is True, value
    assert value["sessionRx"] == 1024, value
    assert value["dayRx"] == 4096, value


@pytest.mark.parametrize("fixture_name", ["dashboard", "offline", "toggles", "nochange"])
def test_run_is_clean(request, fixture_name):
    run = request.getfixturevalue(fixture_name)
    mode = run.stdout.split("DONE ", 1)[-1].split("\n", 1)[0] if "DONE " in run.stdout else ""
    assert run.returncode == 0, run.stdout
    assert "DONE " in run.stdout, run.stdout
    assert "map.error" not in run.stdout, run.stdout
    for bad in ("TypeError", "Cannot assign", "Unable to assign", "is not a function"):
        assert bad not in run.stdout, f"{bad} в {mode}:\n{run.stdout}"


# --- E. Статические страховки (поведение, которое харнесс не видит) ------

def _text(rel: str) -> str:
    return (PLUGIN / rel).read_text(encoding="utf-8")


def _function_block(text: str, marker: str) -> str:
    start = text.index(marker)
    return text[start:text.index("\n  }", start)]


def test_dashboard_passes_refilter_state_into_network_map():
    text = _text("pages/DashboardPage.qml")
    assert "refilterEnabled: root.refilterEnabled" in text, \
        "NetworkMap не знает фактическое состояние Re:filter — клик повторит on"


def test_network_map_never_routes_dpi_or_vpn_literals():
    text = _text("components/NetworkMap.qml")
    for marker in ("function cycleTarget", "function cycleDomainRow"):
        block = _function_block(text, marker)
        assert not re.search(r'path:\s*"(dpi|vpn)"', block), \
            f"{marker}: route.set получает недопустимый path"


def test_traffic_views_stay_read_only():
    for rel in ("pages/TrafficPage.qml", "components/TrafficGraph.qml"):
        text = _text(rel)
        for marker in ("MouseArea", "TapHandler", "onClicked"):
            assert marker not in text, f"{rel}: {marker} — трафик должен быть только чтением"


def test_traffic_page_hides_day_block_without_numbers():
    text = _text("pages/TrafficPage.qml")
    assert "visible: root.hasDay" in text, "блок «за сутки» рисуется без данных"
    assert 'text: "за сутки"' in text

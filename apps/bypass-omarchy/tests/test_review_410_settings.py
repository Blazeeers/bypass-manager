"""Ревью 4.1.0: опасные действия панели и честные тексты (без живой машины).

Проверяется поведение страниц через настоящий QML (offscreen Quickshell,
симлинки components/pages как в demo/) и фейковый агентский сокет:

* удаление сначала спрашивает план (app.uninstall_plan) и только по нему
  показывает подтверждение; app.uninstall — лишь после явного подтверждения;
* импорт настроек разбирается локально, пишет только после подтверждения,
  отмена и битый JSON не ходят в transfer.import;
* «Пройти заново» не сбрасывает мастер до подтверждения;
* тумблер при отказе агента возвращает прежнее значение и объясняет причину;
* Telegram показывает секрет только по кнопке; копирование не оставляет
  ключ в видимом свойстве;
* UpdatesCard: ошибка проверки — не «всё актуально», deferred — про терминал,
  повторный клик по компоненту не дублирует update_component;
* HistoryPage: пустой/строковый/ok:false ответ — ошибка, окно берётся из
  summary.window, сбои — из summary.failures.

Контракт самого API (план удаления, чужак в ~/.local/bin, окно истории)
проверяется в песочнице на настоящем ``Api`` — сеть и службы не нужны.
Ничего живого не трогаем: OMAVPN_SOCKET указывает на свой сокет,
OMAVPN_CTL=/bin/false, привилегированные методы не вызываются.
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

from omavpn_core import history as history_mod
from omavpn_core import paths
from omavpn_core.api import Api

REPO_ROOT = Path(__file__).resolve().parents[1]
PLUGIN = REPO_ROOT / "shell-plugin" / "bypass-status"

TMP_BASE = Path(os.environ.get("OMAVPN_QML_TEST_DIR", "/tmp/opencode/bypass-410-tests"))
QML_IMPORT_PATH = os.environ.get("QML_IMPORT_PATH", "/tmp/opencode/qmlmods")
SYSTEM_SHELL = Path("/usr/share/omarchy/shell")

PLAN_FILES = [
    "/home/u/.local/bin/omavpn-agent",
    "/home/u/.local/bin/omavpnctl",
    "/home/u/.config/systemd/user/omavpn-agent.service",
]
PLAN_DIRS = ["/home/u/.config/omavpn", "/home/u/.local/state/omavpn"]

SHELL_QML = r"""
import QtQuick
import Quickshell
import "components"

Item {
  id: shell
  width: 700
  height: 900

  property string mode: "__MODE__"
  property var page: null
  property var steps: []
  property int idx: 0
  property var current: null
  property int wizardRequested: 0
  property bool booted: false
  // Фазы: ping (ответ на явный test.ping) -> step -> barrier -> collect.
  property string phase: "ping"
  property bool pong: false
  property int barrierTicks: 0
  property string rpcError: ""
  property real deadline: 0
  property real nextPing: 0
  property bool finished: false

  Component.onCompleted: {
    shell.steps = shell.scenario(shell.mode)
    shell.deadline = Date.now() + 8000
    shell.nextPing = 0
    shell.phase = "ping"
  }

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

  function fail(message) {
    shell.obs("harness.error", String(message))
    shell.finish()
  }

  // --- создание проверяемой страницы ------------------------------------
  function boot() {
    var url = ""
    var props = {}
    if (shell.mode === "telegram") {
      url = "components/TelegramCard.qml"
      props = { width: 640, height: 520, config: null }
    } else if (shell.mode === "updates") {
      url = "components/UpdatesCard.qml"
      props = { width: 640, updates: { checked: 0, outdated: [], error: "" } }
    } else if (shell.mode === "history") {
      url = "pages/HistoryPage.qml"
      props = { width: 640, height: 620, snapshot: {} }
    } else {
      url = "pages/SettingsPage.qml"
      props = { width: 640, snapshot: { intent: { autoconnect: false } } }
    }
    var comp = Qt.createComponent(Qt.resolvedUrl(url))
    if (comp.status === Component.Error) {
      shell.fail("не загрузился " + url + ": " + comp.errorString())
      return false
    }
    shell.page = comp.createObject(shell, props)
    if (shell.page === null) {
      shell.fail("createObject null: " + url)
      return false
    }
    // Мастер открывается сигналом страницы — считаем вызовы.
    if (shell.page.wizardRequested !== undefined)
      shell.page.wizardRequested.connect(function () { shell.wizardRequested += 1 })
    return true
  }

  // --- сценарии ---------------------------------------------------------
  function scenario(m) {
    if (m === "uninstall_error")
      return [
        { key: "uninstall.error", fn: "uninstallPlan", read: "uninstall" }
      ]
    if (m === "uninstall_plan")
      return [
        { key: "uninstall.plain", fn: "uninstallPlan", ticket: 1,
          withSettings: false, read: "uninstall" },
        { key: "uninstall.cancel", fn: "uninstallCancel", read: "uninstall" },
        { key: "uninstall.dirs", fn: "uninstallPlan", ticket: 2,
          withSettings: true, read: "uninstall" },
        { key: "uninstall.reason", fn: "uninstallPlan", ticket: 3,
          withSettings: true, read: "uninstall" }
      ]
    if (m === "uninstall_run")
      return [
        { key: "uninstall.plan", fn: "uninstallPlan", ticket: 1,
          withSettings: false, read: "uninstall" },
        { key: "uninstall.run", fn: "uninstallRun", read: "uninstall" }
      ]
    if (m === "import_bad")
      return [
        { key: "bad.null", fn: "importRaw", text: "null", read: "import" },
        { key: "bad.settings_null", fn: "importRaw",
          text: '{"settings":null}', read: "import" },
        { key: "bad.settings_array", fn: "importRaw",
          text: '{"settings":[]}', read: "import" },
        { key: "bad.array", fn: "importRaw", text: "[]", read: "import" },
        { key: "bad.empty", fn: "importRaw", text: '{"settings":{}}', read: "import" },
        { key: "bad.broken", fn: "importRaw", text: '{"', read: "import" },
        { key: "good", fn: "importRaw",
          text: '{"settings":{"theme":"dark"}}', read: "import" }
      ]
    if (m === "import_edit")
      return [
        { key: "edit.preview", fn: "importPreview", payload: "A", read: "import" },
        { key: "edit.change", fn: "importEdit", read: "import" },
        { key: "edit.recheck", fn: "importRequest", read: "import" },
        { key: "edit.clear", fn: "importPreview", payload: "A", read: "import" },
        { key: "edit.cleared", fn: "importClear", read: "import" },
        { key: "edit.export", fn: "importPreview", payload: "A", read: "import" },
        { key: "edit.exported", fn: "importExport", read: "import" }
      ]
    if (m === "import_edit_confirm")
      return [
        { key: "edit.preview", fn: "importPreview", payload: "A", read: "import" },
        { key: "edit.change", fn: "importEdit", read: "import" },
        { key: "edit.recheck", fn: "importRequest", read: "import" },
        { key: "edit.confirm", fn: "importConfirm", read: "import" }
      ]
    if (m === "wizard_pending")
      return [
        { key: "wizard.confirm", fn: "wizardRequest", read: "wizard" },
        { key: "wizard.cancel", fn: "wizardCancel", read: "wizard" }
      ]
    if (m === "settings")
      return [
        { key: "import.preview", fn: "importPreview", payload: "A", read: "import" },
        { key: "import.confirm", fn: "importConfirm", read: "import" },
        { key: "import.preview2", fn: "importPreview", payload: "B", read: "import" },
        { key: "import.cancel", fn: "importCancel", read: "import" },
        { key: "import.invalid", fn: "importPreview", payload: "invalid", read: "import" },
        { key: "wizard.confirm", fn: "wizardRequest", read: "wizard" },
        { key: "wizard.cancel", fn: "wizardCancel", read: "wizard" },
        { key: "wizard.run", fn: "wizardRun", read: "wizard" },
        { key: "toggle.fail", fn: "toggleSet", ticket: 1, read: "toggle" },
        { key: "toggle.ok", fn: "toggleSet", ticket: 2, read: "toggle" }
      ]
    if (m === "telegram")
      return [
        { key: "telegram.baseline", fn: "none", read: "telegram" },
        { key: "telegram.reveal", fn: "telegramReveal", read: "telegram" },
        { key: "telegram.hide", fn: "telegramHide", read: "telegram" },
        { key: "telegram.copy", fn: "telegramCopy", read: "telegram" }
      ]
    if (m === "updates")
      return [
        { key: "updates.check", fn: "updatesCheck", read: "updates" },
        { key: "updates.all", fn: "updatesAll", read: "updates" },
        { key: "updates.component", fn: "updatesComponent", read: "updates" }
      ]
    return [
      // HistoryPage сама грузит историю при открытии: ждём её ответ, иначе
      // первый request() будет молча отброшен по busy.
      { key: "history.settle", fn: "none", read: "history" },
      { key: "history.null", fn: "historyRequest", ticket: 1, read: "history" },
      { key: "history.string", fn: "historyRequest", ticket: 2, read: "history" },
      { key: "history.false", fn: "historyRequest", ticket: 3, read: "history" },
      { key: "history.summary", fn: "historyRequest", ticket: 4, read: "history" }
    ]
  }

  // --- действия ---------------------------------------------------------
  function applyStep(step) {
    var p = shell.page
    if (step.ticket !== undefined)
      Backend.invoke("test.ticket", { n: step.ticket }, function () {})
    if (step.fn === "none")
      return
    if (step.fn === "uninstallPlan") {
      if (step.withSettings !== undefined)
        p.setUninstallWithSettings(step.withSettings === true)
      p.requestUninstall()
    } else if (step.fn === "uninstallCancel") {
      p.cancelUninstall()
    } else if (step.fn === "uninstallRun") {
      p.runUninstall()
    } else if (step.fn === "importPreview") {
      var text = step.payload === "A"
        ? JSON.stringify({ settings: { theme: "dark" } })
        : (step.payload === "B"
           ? JSON.stringify({ settings: { quiet: false } }) : "{")
      p.setTransferText(text)
      p.requestImport()
    } else if (step.fn === "importRaw") {
      p.setTransferText(step.text)
      p.requestImport()
    } else if (step.fn === "importRequest") {
      p.requestImport()
    } else if (step.fn === "importEdit") {
      // Ручная правка поля: именно TextArea, а не setTransferText (тот путь
      // используется экспортом/очисткой и должен сбрасывать так же).
      var area = shell.findTransferArea(shell.page)
      if (area === null) {
        p.note = "поле импорта не найдено в дереве QML"
        return
      }
      area.text = JSON.stringify({ settings: { quiet: false } })
    } else if (step.fn === "importClear") {
      p.clearTransfer()
    } else if (step.fn === "importExport") {
      p.exportSettings()
    } else if (step.fn === "importConfirm") {
      p.confirmImport()
    } else if (step.fn === "importCancel") {
      p.cancelImport()
    } else if (step.fn === "wizardRequest") {
      p.requestWizard()
    } else if (step.fn === "wizardCancel") {
      p.cancelWizard()
    } else if (step.fn === "wizardRun") {
      p.requestWizard()
      p.runWizard()
    } else if (step.fn === "toggleSet") {
      p.setValue("autoconnect", true)
    } else if (step.fn === "telegramReveal") {
      p.revealSecret()
    } else if (step.fn === "telegramHide") {
      p.hideSecret()
    } else if (step.fn === "telegramCopy") {
      p.copySecret()
    } else if (step.fn === "updatesCheck") {
      p.runCheck()
    } else if (step.fn === "updatesAll") {
      p.runUpdateAll()
    } else if (step.fn === "updatesComponent") {
      // Два клика подряд: второй обязан быть отброшен, пока идёт первый.
      p.runComponent("zapret")
      p.runComponent("zapret")
    } else if (step.fn === "historyRequest") {
      p.request()
    }
  }

  // Поле ввода импорта ищется по дереву объектов: id из чужого файла не виден.
  function findTransferArea(node) {
    var kids = node ? node.children : null
    if (!kids)
      return null
    for (var i = 0; i < kids.length; i++) {
      var child = kids[i]
      if (!child)
        continue
      if (child.placeholderText === "Вставьте JSON файла переноса")
        return child
      var nested = shell.findTransferArea(child)
      if (nested)
        return nested
    }
    return null
  }

  // --- чтение результата шага ------------------------------------------
  function readStep(step) {
    var p = shell.page
    if (step.read === "uninstall")
      return { error: String(p.uninstallError), confirm: p.uninstallConfirm === true,
               busy: p.uninstallBusy === true, hasPlan: p.uninstallPlan !== null,
               text: String(p.uninstallConfirmText), notice: String(p.notice) }
    if (step.read === "import")
      return { confirm: p.importConfirm === true, preview: p.importPreview !== null,
               ok: p.importPreview !== null && p.importPreview.ok === true,
               code: (p.importPreview && p.importPreview.error)
                     ? String(p.importPreview.error) : "",
               payload: String(p.importPayload || ""),
               keys: (p.importPreview && p.importPreview.applied !== undefined
                      && p.importPreview.applied !== null)
                     ? p.importPreview.applied.join(",") : "",
               notice: String(p.notice), busy: p.transferBusy === true }
    if (step.read === "wizard")
      return { confirm: p.wizardConfirm === true, notice: String(p.notice),
               requested: shell.wizardRequested }
    if (step.read === "toggle")
      return { value: p.settingValue("autoconnect", null), notice: String(p.notice) }
    if (step.read === "telegram")
      return { secret: String(p.secret), copy: String(p.copyNote),
               error: String(p.secretError) }
    if (step.read === "updates")
      return { status: String(p.statusText), result: String(p.resultText) }
    return { error: String(p.errorText), line: String(p.summaryLine),
             window: String(p.windowSummaryText()), failures: p.failureCount() }
  }

  // --- ping-барьер ------------------------------------------------------
  function ping() {
    shell.pong = false
    shell.rpcError = ""
    Backend.invoke("test.ping", {}, function (r, e) {
      if (e) { shell.rpcError = String(e); return }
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
        if (!shell.booted) {
          shell.booted = true
          if (!shell.boot())
            return
        }
        shell.phase = "step"
        shell.tick()
        return
      }
      if (now > shell.deadline) {
        shell.obs("harness.error", "нет ответа на test.ping за 8 с: " + shell.rpcError)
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
      // Барьер: шаг записан в тот же RPC-сокет, ставим за ним ping.
      shell.pong = false
      shell.rpcError = ""
      shell.barrierTicks = 0
      Backend.invoke("test.ping", {}, function (r, e) {
        if (e) { shell.rpcError = String(e); return }
        shell.pong = true
      })
      shell.deadline = Date.now() + 8000
      shell.phase = "barrier"
      return
    }
    if (shell.phase === "barrier") {
      if (shell.pong || shell.rpcError !== "") {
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
    shell.obs("step." + shell.current.key, shell.readStep(shell.current))
    shell.idx += 1
    shell.resetPing()
  }

  Timer { interval: 20; repeat: true; running: true; onTriggered: shell.tick() }

  Timer {
    interval: 30000
    running: true
    onTriggered: {
      shell.obs("harness.error", "харнесс не уложился в 30 с")
      shell.finish()
    }
  }
}
"""


class _Agent(socketserver.ThreadingUnixStreamServer):
    """Фейковый агент по сценарию. Ничего живого не трогает."""

    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, path: str, mode: str) -> None:
        super().__init__(path, _Handler)
        self.records: list[dict] = []
        self.mode = mode
        self.ticket = 0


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
                self.send({"jsonrpc": "2.0", "id": request.get("id"),
                           "result": {"ok": True}})
                continue
            if method == "test.ticket":
                server.ticket = int(params.get("n") or 0)
                result: object = {"ok": True}
            else:
                result = self._result(server, method, params)
            self.send({"jsonrpc": "2.0", "id": request.get("id"), "result": result})

    @staticmethod
    def _result(server: _Agent, method: str, params: dict):
        mode = server.mode
        if method == "test.ping":
            return {"ok": True}
        if mode == "uninstall_error":
            if method == "app.uninstall_plan":
                return {"ok": False, "error": "boom"}
            if method == "app.uninstall":
                return {"ok": True, "removed": [], "skipped": []}
            return {"ok": True}
        if mode in ("uninstall_plan", "uninstall_run"):
            if method == "app.uninstall_plan":
                settings = {"remove": False, "dirs": [], "reason": ""}
                if server.ticket == 2:
                    settings = {"remove": True, "dirs": list(PLAN_DIRS), "reason": ""}
                elif server.ticket == 3:
                    settings = {
                        "remove": False,
                        "dirs": [],
                        "reason": "найдена другая версия omavpn — настройки не удалены",
                    }
                return {
                    "ok": True,
                    "files": list(PLAN_FILES),
                    "skipped": [],
                    "settings": settings,
                    "settings_dir": "/home/u/.config/omavpn",
                    "remove_settings": bool(params.get("with_settings")),
                }
            if method == "app.uninstall":
                return {"ok": True, "removed": ["/a", "/b"], "skipped": [], "errors": []}
            return {"ok": True}
        if mode == "settings":
            if method == "preset.state":
                return {"ok": True, "presets": [], "active": {}}
            if method == "transfer.import":
                return {"ok": True, "applied": ["theme"], "skipped": [],
                        "dropped": [], "changed": True}
            if method == "wizard.reset":
                return {"ok": True, "wizard": {"needed": False, "step": "done"}}
            if method == "autoconnect.set":
                if server.ticket == 1:
                    return {"ok": False, "error": "not_implemented"}
                return {"ok": True}
            return {"ok": True}
        if mode == "telegram":
            if method == "telegram.config":
                return {"ok": True, "mode": "xray", "secret_configured": True,
                        "socks_host": "127.0.0.1", "socks_port": 10808,
                        "tgws_running": False}
            if method == "telegram.secret":
                return {"ok": True, "secret": "deadbeef"}
            return {"ok": True}
        if mode == "updates":
            if method == "updates.check":
                return {"ok": False, "error": "нет сети", "outdated": [], "checked": 0}
            if method == "updates.update_all":
                return {"ok": False, "deferred": True, "updated": [],
                        "messages": ["установщик открыт в терминале"]}
            if method == "updates.update_component":
                return {"ok": True, "updated": [str(params.get("name") or "")],
                        "messages": []}
            return {"ok": True}
        if mode == "history" and method == "history.get":
            ticket = server.ticket
            if ticket == 1:
                return None
            if ticket == 2:
                return "boom"
            if ticket == 3:
                return {"ok": False, "error": "диск недоступен"}
            if ticket == 4:
                return {
                    "ok": True,
                    "rows": [],
                    "summary": {"window": 48, "failures": 3, "uptime": 100,
                                "switches": 1, "heals": 0, "checks": 5},
                    "history_summary": {"failures": 9},
                }
            return {"ok": True, "rows": [], "summary": {}, "history_summary": {}}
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

    def step(self, key: str) -> dict:
        value = self.observations.get("step." + key)
        assert isinstance(value, dict), (
            f"шаг {key} не дал наблюдения; stdout:\n{self.stdout}"
        )
        return value

    def calls(self, method: str) -> list[dict]:
        return [item["params"] for item in self.records if item["method"] == method]

    def index_of(self, method: str) -> int:
        for i, item in enumerate(self.records):
            if item["method"] == method:
                return i
        return -1


def _quickshell() -> str:
    for name in ("qs", "quickshell"):
        path = shutil.which(name)
        if path:
            return path
    pytest.skip("Quickshell не установлен")


def _new_dir(prefix: str) -> Path:
    TMP_BASE.mkdir(parents=True, exist_ok=True)
    return Path(tempfile.mkdtemp(prefix=prefix, dir=TMP_BASE))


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


def _run_qml(directory: Path, socket_path: Path, mode: str) -> Run:
    import_path = _qml_import_path()
    work = directory
    for name in ("components", "pages"):
        link = work / name
        if not link.is_symlink() and not link.exists():
            link.symlink_to(PLUGIN / name)
    config = work / "shell.qml"
    config.write_text(SHELL_QML.replace("__MODE__", mode), encoding="utf-8")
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
    result = subprocess.run(
        [_quickshell(), "-p", str(config)],
        env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        text=True, timeout=60,
    )
    return Run(work, result.stdout, result.returncode, [])


def _serve(mode: str, prefix: str | None = None) -> Run:
    directory = _new_dir(prefix or (mode + "-"))
    socket_path = directory / "agent.sock"
    if not hasattr(socketserver, "ThreadingUnixStreamServer"):
        pytest.skip("нужен ThreadingUnixStreamServer")
    with _Agent(str(socket_path), mode) as server:
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        run = _run_qml(directory, socket_path, mode)
        run.records = list(server.records)
        server.shutdown()
        worker.join(timeout=5)
    return run


@pytest.fixture(scope="module")
def uninstall_error() -> Run:
    return _serve("uninstall_error")


@pytest.fixture(scope="module")
def uninstall_plan() -> Run:
    return _serve("uninstall_plan")


@pytest.fixture(scope="module")
def uninstall_run() -> Run:
    return _serve("uninstall_run")


@pytest.fixture(scope="module")
def settings() -> Run:
    return _serve("settings")


@pytest.fixture(scope="module")
def wizard_pending() -> Run:
    return _serve("wizard_pending")


@pytest.fixture(scope="module")
def import_bad() -> Run:
    return _serve("import_bad")


@pytest.fixture(scope="module")
def import_edit() -> Run:
    return _serve("import_edit")


@pytest.fixture(scope="module")
def import_edit_confirm() -> Run:
    return _serve("import_edit_confirm")


@pytest.fixture(scope="module")
def telegram() -> Run:
    return _serve("telegram")


@pytest.fixture(scope="module")
def updates() -> Run:
    return _serve("updates")


@pytest.fixture(scope="module")
def history() -> Run:
    return _serve("history")


# --- 0. Харнесс: страницы реально загрузились ----------------------------

@pytest.mark.parametrize("name", [
    "uninstall_error", "uninstall_plan", "uninstall_run", "settings",
    "wizard_pending", "import_bad", "import_edit", "import_edit_confirm",
    "telegram", "updates", "history",
])
def test_page_runs_without_harness_errors(request, name):
    run = request.getfixturevalue(name)
    assert run.returncode == 0, run.stdout
    assert "DONE " in run.stdout, run.stdout
    assert "harness.error" not in run.stdout, run.stdout
    assert "TypeError" not in run.stdout, run.stdout


# --- 1. Удаление: план до подтверждения ----------------------------------

def test_uninstall_error_has_no_confirmation(uninstall_error):
    """Ошибка плана — подтверждения нет, причина в uninstallError, удаления нет."""
    step = uninstall_error.step("uninstall.error")
    assert "план удаления не получен" in step["error"], step
    assert "boom" in step["error"], step
    assert step["confirm"] is False, step
    assert step["hasPlan"] is False, step
    assert uninstall_error.calls("app.uninstall") == []


def test_uninstall_plan_before_confirmation(uninstall_plan):
    """Клик «Удалить» сначала зовёт app.uninstall_plan, app.uninstall — молчит."""
    assert uninstall_plan.step("uninstall.plain")["confirm"] is True
    assert uninstall_plan.calls("app.uninstall") == []
    assert uninstall_plan.calls("app.uninstall_plan") == [
        {"with_settings": False},
        {"with_settings": True},
        {"with_settings": True},
    ]


def test_uninstall_confirmation_lists_files_and_settings(uninstall_plan):
    """Подтверждение: число файлов и что будет с настройками (каталоги/причина)."""
    plain = uninstall_plan.step("uninstall.plain")["text"]
    assert "Будет снято файлов: 3" in plain, plain
    assert "Общие настройки сохранятся" in plain, plain

    dirs = uninstall_plan.step("uninstall.dirs")["text"]
    assert "Настройки будут удалены:" in dirs, dirs
    for directory in PLAN_DIRS:
        assert directory in dirs, dirs

    reason = uninstall_plan.step("uninstall.reason")["text"]
    assert "не будут тронуты" in reason, reason
    assert "другая версия omavpn" in reason, reason


def test_uninstall_cancel_keeps_nothing_armed(uninstall_plan):
    step = uninstall_plan.step("uninstall.cancel")
    assert step["confirm"] is False, step
    assert uninstall_plan.calls("app.uninstall") == []


def test_uninstall_runs_only_after_confirmation(uninstall_run):
    """app.uninstall — ровно один раз и после плана; план после удаления снят."""
    calls = uninstall_run.calls("app.uninstall")
    assert calls == [{"with_settings": False}], calls
    assert uninstall_run.index_of("app.uninstall") > uninstall_run.index_of(
        "app.uninstall_plan"
    )
    step = uninstall_run.step("uninstall.run")
    assert step["hasPlan"] is False, step
    assert "удалено: 2" in step["notice"], step


# --- 2. Импорт настроек: предпросмотр, подтверждение, отмена -------------

def test_import_preview_does_not_write(settings):
    """Валидный JSON: показ ключей и подтверждение, transfer.import — ни одного."""
    step = settings.step("import.preview")
    assert step["confirm"] is True, step
    assert step["keys"] == "theme", step
    # Единственный transfer.import в прогоне — после подтверждения (см. ниже),
    # поэтому здесь его ещё нет: иначе было бы два вызова.
    assert len(settings.calls("transfer.import")) == 1


def test_import_confirmed_writes_once(settings):
    step = settings.step("import.confirm")
    assert step["confirm"] is False, step
    calls = settings.calls("transfer.import")
    assert len(calls) == 1, calls
    assert json.loads(calls[0]["payload"]) == {"settings": {"theme": "dark"}}, calls[0]


def test_import_cancel_does_not_write(settings):
    preview = settings.step("import.preview2")
    assert preview["confirm"] is True, preview
    assert preview["keys"] == "quiet", preview
    cancel = settings.step("import.cancel")
    assert cancel["confirm"] is False, cancel
    # Отмена не добавила второго импорта и не отправила отменённый payload.
    calls = settings.calls("transfer.import")
    assert len(calls) == 1, calls
    assert json.loads(calls[0]["payload"]) == {"settings": {"theme": "dark"}}, calls[0]


def test_import_invalid_json_reports_without_rpc(settings):
    step = settings.step("import.invalid")
    assert step["confirm"] is False, step
    assert "не является JSON" in step["notice"], step
    assert len(settings.calls("transfer.import")) == 1, settings.calls("transfer.import")


@pytest.mark.parametrize(("key", "code", "notice"), [
    ("bad.null", "not_object", "нужен объект"),
    ("bad.settings_null", "missing_settings", "нужен объект settings"),
    ("bad.settings_array", "missing_settings", "нужен объект settings"),
    ("bad.array", "not_object", "нужен объект"),
    ("bad.empty", "empty_settings", "settings пуст"),
    ("bad.broken", "invalid_json", "не является JSON"),
])
def test_import_preview_rejects_bad_payload(import_bad, key, code, notice):
    """Кривой перенос отсекается до RPC, с кодом и понятным текстом."""
    step = import_bad.step(key)
    assert step["ok"] is False, step
    assert step["code"] == code, step
    assert notice in step["notice"], step
    assert step["confirm"] is False, step


def test_import_preview_valid_payload_and_no_writes(import_bad):
    """Валидный JSON даёт подтверждение и ключи; кривые попытки ничего не пишут."""
    good = import_bad.step("good")
    assert good["ok"] is True, good
    assert good["confirm"] is True, good
    assert good["keys"] == "theme", good
    assert import_bad.calls("transfer.import") == [], import_bad.calls("transfer.import")


def test_import_text_change_resets_confirmation(import_edit):
    """Правка поля после предпросмотра снимает подтверждение и пишет почему."""
    preview = import_edit.step("edit.preview")
    assert preview["confirm"] is True, preview
    assert preview["keys"] == "theme", preview

    changed = import_edit.step("edit.change")
    assert changed["confirm"] is False, changed
    assert changed["preview"] is False, changed
    assert "текст изменился" in changed["notice"], changed

    # Ни правка, ни сброс не отправили импорт: вызовов нет вообще.
    assert import_edit.calls("transfer.import") == [], import_edit.calls("transfer.import")

    recheck = import_edit.step("edit.recheck")
    assert recheck["confirm"] is True, recheck
    assert recheck["keys"] == "quiet", recheck


def test_import_clear_and_export_drop_confirmation(import_edit):
    """Очистка и экспорт после предпросмотра не оставляют висящее подтверждение."""
    assert import_edit.step("edit.clear")["confirm"] is True
    cleared = import_edit.step("edit.cleared")
    assert cleared["confirm"] is False, cleared
    assert cleared["preview"] is False, cleared

    assert import_edit.step("edit.export")["confirm"] is True
    exported = import_edit.step("edit.exported")
    assert exported["confirm"] is False, exported
    assert exported["preview"] is False, exported

    assert import_edit.calls("transfer.import") == [], import_edit.calls("transfer.import")


def test_import_after_edit_confirms_new_payload(import_edit_confirm):
    """После правки и повторного «Импорт» уходит ровно новый payload B."""
    assert import_edit_confirm.step("edit.preview")["keys"] == "theme"
    assert import_edit_confirm.step("edit.change")["confirm"] is False
    recheck = import_edit_confirm.step("edit.recheck")
    assert recheck["confirm"] is True, recheck
    assert recheck["keys"] == "quiet", recheck

    calls = import_edit_confirm.calls("transfer.import")
    assert len(calls) == 1, calls
    assert json.loads(calls[0]["payload"]) == {"settings": {"quiet": False}}, calls[0]


# --- 3. Мастер: сброс только после подтверждения -------------------------

def test_wizard_reset_requires_confirmation(wizard_pending):
    """«Пройти заново» и «Отмена» не сбрасывают мастер — wizard.reset молчит."""
    assert wizard_pending.step("wizard.confirm")["confirm"] is True
    assert wizard_pending.step("wizard.cancel")["confirm"] is False
    assert wizard_pending.calls("wizard.reset") == []


def test_wizard_reset_runs_only_after_confirm(settings):
    """«Сбросить и открыть» — один wizard.reset и сигнал wizardRequested."""
    run = settings.step("wizard.run")
    assert run["confirm"] is False, run
    assert run["requested"] == 1, run
    assert settings.calls("wizard.reset") == [{}], settings.calls("wizard.reset")


# --- 4. Тумблер: откат при отказе агента ---------------------------------

def test_toggle_rolls_back_on_agent_refusal(settings):
    failed = settings.step("toggle.fail")
    assert failed["value"] is False, failed
    assert "не сохранено" in failed["notice"], failed
    assert "not_implemented" in failed["notice"], failed

    saved = settings.step("toggle.ok")
    assert saved["value"] is True, saved
    assert "сохранено" in saved["notice"], saved
    assert len(settings.calls("autoconnect.set")) == 2, settings.calls("autoconnect.set")


# --- 5. Telegram: секрет только по кнопке --------------------------------

def test_telegram_open_does_not_request_secret(telegram):
    step = telegram.step("telegram.baseline")
    assert step["secret"] == "", step
    # Все запросы секрета — от кнопок (показать + скопировать), не от открытия.
    assert len(telegram.calls("telegram.secret")) == 2, telegram.calls("telegram.secret")
    assert len(telegram.calls("telegram.config")) >= 1


def test_telegram_reveal_shows_secret(telegram):
    step = telegram.step("telegram.reveal")
    assert step["secret"] == "deadbeef", step
    assert step["error"] == "", step


def test_telegram_hide_clears_secret(telegram):
    step = telegram.step("telegram.hide")
    assert step["secret"] == "", step
    assert step["copy"] == "", step


def test_telegram_copy_keeps_secret_hidden(telegram):
    step = telegram.step("telegram.copy")
    assert step["secret"] == "", step
    assert "скопирован" in step["copy"], step
    assert len(telegram.calls("telegram.secret")) == 2, telegram.calls("telegram.secret")


# --- 6. UpdatesCard: ошибка, deferred, клик по компоненту ----------------

def test_updates_check_error_is_not_up_to_date(updates):
    step = updates.step("updates.check")
    assert "проверка не удалась" in step["status"], step
    assert "нет сети" in step["status"], step
    assert "всё актуально" not in step["status"], step


def test_updates_deferred_points_to_terminal(updates):
    step = updates.step("updates.all")
    assert "терминал" in step["result"].lower() or "терминале" in step["result"], step
    assert "обновлять нечего" not in step["result"], step


def test_updates_component_click_is_deduplicated(updates):
    calls = updates.calls("updates.update_component")
    assert calls == [{"name": "zapret"}], calls
    step = updates.step("updates.component")
    assert "обновлено" in step["result"], step


# --- 7. HistoryPage: пустой ответ, окно и сбои ---------------------------

def test_history_empty_reply_is_an_error(history):
    step = history.step("history.null")
    assert "история не получена" in step["error"], step
    assert "пустой или неверный" in step["error"], step


def test_history_string_reply_is_an_error(history):
    step = history.step("history.string")
    assert "история не получена" in step["error"], step


def test_history_ok_false_reports_agent_reason(history):
    step = history.step("history.false")
    assert "история не получена" in step["error"], step
    assert "диск недоступен" in step["error"], step


def test_history_window_and_failures_come_from_summary(history):
    """summary без window_hours, но с window; сбои — summary.failures, не лента."""
    step = history.step("history.summary")
    assert "окно 48 ч" in step["line"], step
    assert "за 48 ч" in step["window"], step
    assert "сбоев: 3" in step["window"], step
    assert step["failures"] == 3, step


# --- 8. Контракт API в песочнице (настоящий Api, без агента) -------------

def _make_v4(root: Path) -> list[Path]:
    """v4-артефакты с маркерами, как после install.sh; возвращает пути."""
    bin_dir = root / ".local" / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    agent = bin_dir / "omavpn-agent"
    agent.write_text("#!/usr/bin/env python3\nimport omavpn_core.api\n", encoding="utf-8")
    ctl = bin_dir / "omavpnctl"
    ctl.write_text("#!/usr/bin/env python3\nimport omavpn_core\n", encoding="utf-8")
    units = root / ".config" / "systemd" / "user"
    units.mkdir(parents=True, exist_ok=True)
    unit = units / "omavpn-agent.service"
    unit.write_text("[Service]\nExecStart=%h/.local/bin/omavpn-agent\n", encoding="utf-8")
    return [agent, ctl, unit]


def _make_settings_dirs(root: Path) -> None:
    paths.config_dir(root).mkdir(parents=True, exist_ok=True)
    paths.state_dir(root).mkdir(parents=True, exist_ok=True)


def test_api_plan_keeps_settings_when_other_version_present(tmp_path):
    """Чужая (не v4) версия в ~/.local/bin — общие настройки не снимаются."""
    _make_v4(tmp_path)
    legacy = tmp_path / ".local" / "bin" / "omavpn"
    legacy.write_text("#!/bin/sh\necho v3\n", encoding="utf-8")
    _make_settings_dirs(tmp_path)

    api = Api(root=tmp_path)
    plan = api.call("app.uninstall_plan", {"with_settings": True})
    assert plan["settings"]["remove"] is False, plan
    assert "другая версия" in plan["settings"]["reason"], plan

    result = api.call("app.uninstall", {"with_settings": True})
    assert paths.config_dir(tmp_path).exists()
    assert paths.state_dir(tmp_path).exists()
    assert any("другая версия" in item["reason"] for item in result["skipped"]), result


def test_api_plan_offers_settings_when_only_v4(tmp_path):
    """Только v4 — настройки готовы к удалению, каталоги перечислены."""
    _make_v4(tmp_path)
    _make_settings_dirs(tmp_path)

    plan = Api(root=tmp_path).call("app.uninstall_plan", {"with_settings": True})
    assert plan["settings"]["remove"] is True, plan
    assert plan["settings"]["reason"] == "", plan
    assert set(plan["settings"]["dirs"]) == {
        str(paths.config_dir(tmp_path)), str(paths.state_dir(tmp_path)),
    }, plan


def test_api_plan_and_removal_share_the_same_files(tmp_path):
    """План обещает ровно тот набор файлов, который затем снимает удаление."""
    _make_v4(tmp_path)
    api = Api(root=tmp_path)
    plan = api.call("app.uninstall_plan", {"with_settings": False})
    result = api.call("app.uninstall", {"with_settings": False})
    assert result["ok"] is True, result
    assert plan["files"] == result["removed"], (plan["files"], result["removed"])
    assert plan["files"], "план пуст: v4-артефакты не распознаны"


def test_api_history_window_clamped_to_stored_age(tmp_path):
    """history.get 168 → окно 48 (срок хранения), сохранённая сводка — 24."""
    report = Api(root=tmp_path).call("history.get", {"hours": 168})
    assert report["summary"]["window"] == history_mod.MAX_AGE_HOURS, report["summary"]
    assert report["history_summary"]["window"] == history_mod.DEFAULT_WINDOW_HOURS

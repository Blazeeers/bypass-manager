"""Аудит «после установки панель всё ещё предлагает обновление»: QML.

Проверяется поведение поставляемых QML-файлов, а не исходники: offscreen
Quickshell, настоящие ``UpdatesCard.qml``/``DashboardPage.qml`` из плагина и
фейковый агентский сокет.

* ``UpdatesCard`` с ``updates.outdated=["program"]`` после
  ``runComponent("program")`` получает ``updates.update_component`` и
  ``updates.get`` с пустым ``outdated`` — статус «всё актуально», в видимых
  текстах нет строки «обновить» и есть «актуально»;
* ``DashboardPage.showUpdates`` — ``false`` при пустом
  ``snapshot.updates.outdated`` и ``true`` при непустом.

Ничего живого не трогаем: сокет свой, ``OMAVPN_CTL=/bin/false``.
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

REPO_ROOT = Path(__file__).resolve().parents[1]
PLUGIN = REPO_ROOT / "shell-plugin" / "bypass-status"

#: Разрешённый каталог для временных артефактов прогона.
TMP_BASE = Path(os.environ.get("OMAVPN_QML_TEST_DIR", "/tmp/opencode/bypass-updates-tests"))
QML_IMPORT_PATH = os.environ.get("QML_IMPORT_PATH", "/tmp/opencode/qmlmods")
SYSTEM_SHELL = Path("/usr/share/omarchy/shell")

CHECKED = 1_796_500_000.0
CHECKED_AFTER = CHECKED + 60.0

SHELL_QML = r"""
import QtQuick
import Quickshell
import "components"
import "pages"

Item {
  id: shell
  width: 700
  height: 900

  property bool finished: false
  property bool dashboardDone: false
  property int attempts: 0
  property real deadline: 0

  UpdatesCard {
    id: card
    width: 640
    updates: ({
      checked: 1796500000,
      outdated: ["program"],
      error: "",
      components: {},
      program: { label: "omavpn", installed: "4.0.10", latest: "v4.0.11",
                 outdated: true, update: true }
    })
  }

  DashboardPage {
    id: dash
    width: 640
    height: 400
    snapshot: ({})
  }

  Component.onCompleted: {
    shell.obs("card.before", {
      status: String(card.statusText),
      outdated: card.outdated.length,
      programStale: card.program.outdated === true
    })
    shell.deadline = Date.now() + 15000
    card.runComponent("program")
  }

  function obs(key, value) {
    console.log("OBS " + JSON.stringify({ key: String(key), value: value }))
  }

  function finish() {
    if (shell.finished) return
    shell.finished = true
    console.log("DONE")
    Qt.exit(0)
  }

  function textsOf(item, out) {
    for (var i = 0; i < item.children.length; i++) {
      var child = item.children[i]
      if (child.visible !== false && typeof child.text === "string")
        out.push(String(child.text))
      shell.textsOf(child, out)
    }
    return out
  }

  function checkDashboard() {
    if (shell.dashboardDone) return
    shell.dashboardDone = true
    dash.snapshot = { rev: 7, updates: { checked: 1796500000, outdated: ["program"] } }
    shell.obs("dashboard.outdated", dash.showUpdates === true)
    dash.snapshot = { rev: 7, updates: { checked: 1796500000, outdated: [] } }
    shell.obs("dashboard.actual", dash.showUpdates === true)
    shell.finish()
  }

  Timer {
    interval: 120
    repeat: true
    running: !shell.finished
    onTriggered: {
      if (shell.finished || shell.dashboardDone) return
      if (card.localUpdates !== null) {
        shell.obs("card.after", {
          status: String(card.statusText),
          outdated: card.outdated.length,
          programStale: card.program.outdated === true,
          texts: shell.textsOf(card, [])
        })
        shell.checkDashboard()
        return
      }
      if (!card.busy) {
        shell.attempts += 1
        card.runComponent("program")
      }
      if (Date.now() > shell.deadline) {
        shell.obs("timeout", String(card.note))
        shell.finish()
      }
    }
  }
}
"""


class Agent(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True

    def __init__(self, path: str) -> None:
        super().__init__(path, Handler)
        self.records: list[dict] = []


class Handler(socketserver.StreamRequestHandler):
    def send(self, payload: dict) -> None:
        self.wfile.write(json.dumps(payload).encode() + b"\n")
        self.wfile.flush()

    def handle(self) -> None:
        server: Agent = self.server  # type: ignore[assignment]
        for line in self.rfile:
            try:
                request = json.loads(line)
            except ValueError:
                continue
            method = request.get("method")
            server.records.append(
                {"method": method, "params": request.get("params") or {}}
            )
            if method == "events.watch":
                self.send({"jsonrpc": "2.0", "id": request.get("id"),
                           "result": {"ok": True}})
                continue
            self.send({"jsonrpc": "2.0", "id": request.get("id"),
                       "result": _answer(method, request.get("params") or {})})


def _answer(method: str, params: dict) -> object:
    """Ответы агента после установки: кэш уже сверен с versions.json."""
    if method == "updates.update_component":
        name = str(params.get("name") or "")
        return {"ok": True, "updated": [name], "failed": [], "rolled_back": [],
                "errors": {}}
    if method == "updates.get":
        return {
            "checked": CHECKED_AFTER,
            "outdated": [],
            "cached": True,
            "error": "",
            "components": {
                "xray-core": {"installed": "26.11.9", "latest": "v26.11.9",
                              "outdated": False, "update": False},
            },
            "program": {"label": "omavpn", "installed": "4.0.11",
                        "latest": "v4.0.11", "outdated": False, "update": False},
        }
    return {"ok": True}


class Run:
    def __init__(self, directory: Path, stdout: str, returncode: int) -> None:
        self.dir = directory
        self.stdout = stdout
        self.returncode = returncode
        self.records: list[dict] = []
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

    def step(self, key: str):
        assert key in self.observations, (
            f"шаг {key} не дал наблюдения; stdout:\n{self.stdout}"
        )
        return self.observations[key]

    def methods(self) -> list[str]:
        return [str(item["method"]) for item in self.records]


def _quickshell() -> str:
    for name in ("qs", "quickshell"):
        path = shutil.which(name)
        if path:
            return path
    pytest.skip("Quickshell не установлен")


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


def _run_qml(directory: Path, socket_path: Path) -> Run:
    import_path = _qml_import_path()
    # Quickshell не резолвит импорт вне корня конфига: симлинки, как в demo/.
    for name in ("components", "pages"):
        link = directory / name
        if not link.is_symlink() and not link.exists():
            link.symlink_to(PLUGIN / name)
    config = directory / "shell.qml"
    config.write_text(SHELL_QML, encoding="utf-8")
    runtime = directory / "runtime"
    runtime.mkdir(mode=0o700, exist_ok=True)
    home = directory / "home"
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
    return Run(directory, result.stdout, result.returncode)


@pytest.fixture(scope="module")
def run() -> Run:
    TMP_BASE.mkdir(parents=True, exist_ok=True)
    directory = Path(tempfile.mkdtemp(prefix="updates-qml-", dir=TMP_BASE))
    socket_path = directory / "agent.sock"
    if not hasattr(socketserver, "ThreadingUnixStreamServer"):
        pytest.skip("нужен ThreadingUnixStreamServer")
    with Agent(str(socket_path)) as server:
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        result = _run_qml(directory, socket_path)
        result.records = list(server.records)
        server.shutdown()
        worker.join(timeout=5)
    assert result.returncode == 0, result.stdout
    return result


def test_updates_card_is_current_after_component_update(run: Run):
    """Установка program: карточка больше не предлагает «обновить»."""
    before = run.step("card.before")
    assert before["programStale"] is True, before
    assert str(before["status"]).startswith("есть обновления"), before

    after = run.step("card.after")
    assert after["outdated"] == 0, after
    assert after["programStale"] is False, after
    assert str(after["status"]).startswith("всё актуально"), after
    texts = [str(item) for item in after["texts"]]
    assert "обновить" not in texts, f"панель всё ещё предлагает откат: {texts!r}"
    assert "актуально" in texts, f"нет признака актуальности: {texts!r}"

    methods = run.methods()
    assert "updates.update_component" in methods, methods
    assert "updates.get" in methods, methods


def test_dashboard_shows_updates_indicator_only_for_outdated(run: Run):
    """Индикатор «есть обновления» — только при непустом outdated."""
    assert run.step("dashboard.outdated") is True
    assert run.step("dashboard.actual") is False

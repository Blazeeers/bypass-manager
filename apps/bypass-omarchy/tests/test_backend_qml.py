"""Exercise the shipped QML with offscreen Quickshell and no live agent."""

import json
import os
from pathlib import Path
import shutil
import socketserver
import subprocess
import threading

import pytest


BACKEND = Path(__file__).resolve().parents[1] / "shell-plugin/bypass-status/components/Backend.qml"
TELEGRAM_CARD = (Path(__file__).resolve().parents[1]
                 / "shell-plugin/bypass-status/components/TelegramCard.qml")


def test_telegram_rpc_method_names_are_unchanged_and_generic():
    """Карточка зовёт те же «telegram.config»/«telegram.secret».

    Backend.invoke передаёт метод как есть: списка разрешённых методов в QML
    нет, поэтому новые поля ответа не требуют правок транспорта.
    """
    card = TELEGRAM_CARD.read_text(encoding="utf-8")
    for method in ("telegram.config", "telegram.secret"):
        assert f'Backend.invoke("{method}"' in card, f"карточка не зовёт {method}"
    backend = BACKEND.read_text(encoding="utf-8")
    assert "function invoke(method, params, callback)" in backend
    for method in ("telegram.config", "telegram.secret"):
        assert f'"{method}"' not in backend, f"Backend.qml знает про {method}"


@pytest.fixture
def qml(tmp_path, sandbox):
    executable = shutil.which("quickshell")
    if not executable:
        pytest.skip("Quickshell not installed")
    shutil.copyfile(BACKEND, tmp_path / "Backend.qml")
    (tmp_path / "qmldir").write_text("singleton Backend 1.0 Backend.qml\n")
    runtime = tmp_path / "runtime"
    runtime.mkdir(mode=0o700)
    ctl = tmp_path / "ctl"
    ctl.write_text('#!/bin/sh\nprintf "%s\\n" "$*" >> "$CALLS"\n')
    ctl.chmod(0o700)

    def run(body):
        config = tmp_path / "shell.qml"
        config.write_text(
            'import QtQuick\nimport Quickshell\nimport "." as Local\n'
            "ShellRoot {\nproperty var backend: Local.Backend\n" + body + "\n}\n"
        )
        return subprocess.run(
            [executable, "-p", str(config)],
            env=dict(
                HOME=str(sandbox), PATH=os.defpath, XDG_RUNTIME_DIR=str(runtime),
                QT_QPA_PLATFORM="offscreen", OMAVPN_SOCKET=str(tmp_path / "agent"),
                OMAVPN_CTL=str(ctl), CALLS=str(tmp_path / "calls"),
            ),
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=13,
        )

    return run


def test_watch_reconnects_without_replacing_rpc_and_ignores_old_revision(qml, tmp_path):
    class Agent(socketserver.ThreadingUnixStreamServer):
        daemon_threads = True
        watches = []
        rpc_connections = set()
        watch_ready = threading.Event()
        close_first_watch = threading.Event()
        stale_requested = threading.Event()

    class Handler(socketserver.StreamRequestHandler):
        def send(self, payload):
            self.wfile.write(json.dumps(payload).encode() + b"\n")

        def handle(self):
            server = self.server
            for line in self.rfile:
                request = json.loads(line)
                method = request["method"]
                if method == "events.watch":
                    server.watches.append(self)
                    if len(server.watches) == 1:
                        self.send({"type": "state", "rev": 10, "state": {"mark": "first"}})
                        server.watch_ready.set()
                        server.close_first_watch.wait(8)
                    elif server.stale_requested.wait(8):
                        self.send({"type": "state", "rev": 19, "state": {"mark": "old"}})
                        self.send({"type": "notice"})
                    return
                server.rpc_connections.add(self)
                rev = 20 if server.close_first_watch.is_set() else 10
                if method == "test.drop" and server.watch_ready.wait(4):
                    server.close_first_watch.set()
                if method == "test.stale":
                    server.stale_requested.set()
                self.send({"jsonrpc": "2.0", "id": request["id"],
                           "result": {"rev": rev, "mark": "second" if rev == 20 else "first"}})

    with Agent(str(tmp_path / "agent"), Handler) as server:
        worker = threading.Thread(target=server.serve_forever)
        worker.start()
        try:
            result = qml("""
                property int step: 0
                Timer {
                    interval: 30; repeat: true; running: true
                    onTriggered: {
                        if (step === 0 && backend.connected && backend.rev === 10) {
                            step = 1
                            backend.invoke("test.drop")
                        } else if (step === 1 && backend.rev === 20) {
                            step = 2
                            backend.invoke("test.stale")
                        } else if (step === 2 && backend.queues.notice) {
                            console.log("FINAL", backend.rev, backend.snapshot.mark)
                            Qt.quit()
                        }
                    }
                }
                Timer { interval: 8000; running: true; onTriggered: Qt.quit() }
            """)
        finally:
            server.shutdown()
            worker.join()
        assert len(server.watches) == 2, result.stdout
        assert len(server.rpc_connections) == 1, result.stdout
        assert result.returncode == 0 and "FINAL 20 second" in result.stdout, result.stdout
    assert not (tmp_path / "calls").exists(), "watch-only loss must not spawn fallback"


def test_fallback_watch_waits_at_least_five_seconds_before_retry(qml, tmp_path):
    # Give the stub the real wall clock, independently of Backend's clock storage.
    ctl = tmp_path / "ctl"
    ctl.write_text('#!/bin/sh\ndate +%s%3N >> "$CALLS"\n')
    result = qml("""
        Component.onCompleted: console.log("BACKEND", backend.socketPath)
        Timer { interval: 8200; running: true; onTriggered: Qt.quit() }
    """)
    assert result.returncode == 0, result.stdout
    calls = tmp_path / "calls"
    assert calls.exists(), "fallback never launched:\n" + result.stdout
    launches = [int(value) for value in calls.read_text().splitlines()]
    assert len(launches) == 2, f"expected initial launch and one retry, got {launches}"
    # Allow small fork/exec scheduling variation; retry ticks are 1500 ms apart.
    assert launches[1] - launches[0] >= 4900, launches

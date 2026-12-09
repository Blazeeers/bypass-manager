// Спайк Ф0: минимальный Quickshell-конфиг, который проверяет Backend без
// живой панели. Запуск (в песочнице):
//
//   OMAVPN_ROOT=/tmp/opencode/qml-spike \
//     OMAVPN_CTL=$PWD/bin/omavpnctl \
//     timeout 10s qs -p shell-plugin/bypass-status/spike
//
// Печатает connected и первый state-снимок, затем проверяет RPC-запрос
// `status.get` и выходит. Если снимка нет за 6 с — код 1, если снимок есть, а
// RPC не ответил — код 3. Никаких окон: ShellRoot без визуальных детей.
//
// spike/components — симлинк на ../components: Quickshell разрешает импорты
// только внутри корня конфига, и `import "../components"` даёт
// «Backend is not defined». В реальном плагине Panel.qml лежит рядом, так что
// там обычный `import "components"`.
import QtQuick
import Quickshell
import "components"

ShellRoot {
  id: root

  property bool sawState: false
  property bool rpcProbed: false
  property int waitedMs: 0
  readonly property int limitMs: 6000

  function finish(code) {
    console.log("SPIKE exit", code)
    Qt.exit(code)
  }

  Component.onCompleted: {
    console.log("SPIKE start", JSON.stringify({
      socket: Backend.socketPath,
      ctl: Backend.ctlPath
    }))
  }

  Connections {
    target: Backend

    function onConnectedChanged() {
      console.log("SPIKE connected", Backend.connected)
    }

    function onSnapshotChanged() {
      if (root.sawState) return
      var state = Backend.snapshot || {}
      if (Object.keys(state).length === 0) return
      root.sawState = true
      console.log("SPIKE connected", Backend.connected, "fallback", Backend.fallbackActive)
      console.log("SPIKE state", JSON.stringify(state))
      if (root.rpcProbed) return
      root.rpcProbed = true
      Backend.invoke("status.get", {}, function(result, error) {
        if (error) {
          console.log("SPIKE rpc error", error)
          root.finish(3)
          return
        }
        console.log("SPIKE rpc ok rev=" + (result ? result.rev : "?"))
        root.finish(0)
      })
    }

    function onLastErrorChanged() {
      if (Backend.lastError !== "") console.log("SPIKE error", Backend.lastError)
    }
  }

  Timer {
    id: timer
    interval: 1000
    repeat: true
    running: true
    onTriggered: {
      root.waitedMs += interval
      if (root.waitedMs < root.limitMs) return
      if (!root.sawState) {
        console.log("SPIKE timeout", JSON.stringify({
          connected: Backend.connected,
          socket: Backend.socketPath,
          error: Backend.lastError
        }))
        root.finish(1)
        return
      }
      console.log("SPIKE timeout waiting rpc")
      root.finish(3)
    }
  }
}

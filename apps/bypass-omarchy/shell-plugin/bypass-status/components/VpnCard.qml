// Карточка VPN (план 2.2, пункт 3 матрицы).
//
// Щит по состоянию, строка «сервер · режим · аптайм», крупная кнопка
// «Подключить/Отключить» и раскрывающийся блок «Регионы и серверы».
// Данные — только из снапшота, действия — только через Backend.invoke
// (vpn.on/off, vpn.select, vpn.best, vpn.profiles, vpn.nodes). Своих
// таймеров лечения/опроса тут нет: это работа агента (план Ф4).
//
// `previewModel` — режим демо: {profiles, nodes, best} подставляются вместо
// invoke, клики меняют только локальные previewState/previewNode. Так демо
// проверяет вёрстку и не трогает ни агент, ни VPN.
//
// Во время активной задачи (`Backend.job` в статусе running, `vpn.state`
// connecting или ожидание ответа на действие) кнопки и строки блокируются:
// busy = actionBusy || jobBusy || connecting.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Card {
  id: root

  title: "VPN"

  property var vpn: ({})
  property var previewModel: null
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  // Демо: локальные подмены вместо реального бэкенда.
  property string previewState: ""
  property int previewNode: -1

  // Состояние раскрытого блока «Регионы и серверы».
  property bool expanded: false
  property var profiles: []
  property var nodes: []
  property var best: ({})
  // -1 — следовать за снапшотом; >=0 — регион, выбранный вручную для просмотра.
  property int profileCursor: -1
  property var nodesCache: ({})
  property bool nodesLoading: false
  // Регион, выбранный во время загрузки: подхватываем после колбэка, чтобы
  // клик по региону не терялся.
  property int queuedProfile: -1
  property string loadError: ""
  property string actionError: ""
  property bool actionBusy: false

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property bool installed: root.vpn.installed !== false

  readonly property string vpnState: {
    if (root.preview && root.previewState !== "") return root.previewState
    var value = String(root.vpn.state || "")
    return value !== "" ? value : "off"
  }
  readonly property int currentProfile: {
    if (root.profileCursor >= 0) return root.profileCursor
    var index = Number(root.vpn.profile_index)
    return isFinite(index) && index >= 0 ? index : 0
  }
  readonly property int currentNode: {
    if (root.preview && root.previewNode >= 0) return root.previewNode
    var index = Number(root.vpn.node_index)
    return isFinite(index) ? index : -1
  }
  readonly property bool jobBusy: {
    var event = Backend.job
    return !!(event && typeof event === "object" && String(event.status || "") === "running")
  }
  readonly property bool busy: root.actionBusy || root.jobBusy || root.vpnState === "connecting"

  readonly property color stateColor: {
    if (root.vpnState === "on") return root.accent
    if (root.vpnState === "connecting") return root.warning
    if (root.vpnState === "error" || root.vpnState === "degraded") return root.urgent
    return root.muted
  }

  readonly property string serverName: {
    var name = String(root.vpn.node_name || "")
    if (name === "") name = String(root.vpn.profile_name || "")
    return name !== "" ? name : "сервер не выбран"
  }
  readonly property string modeText: {
    var mode = String(root.vpn.mode || "")
    if (mode === "tun") return "TUN"
    if (mode === "proxy") return "прокси"
    return mode !== "" ? mode : "—"
  }
  readonly property string uptimeText: root.formatUptime(root.vpn.uptime)
  readonly property string lineText: root.serverName + " · " + root.modeText
    + (root.uptimeText !== "" ? " · " + root.uptimeText : "")
  readonly property string stateText: {
    if (!root.installed) return "не установлен"
    var value = root.vpnState
    if (value === "on") return "подключено"
    if (value === "connecting") return "подключается"
    if (value === "off") return "выключено"
    if (value === "error") return "ошибка"
    if (value === "degraded") return "с проблемами"
    return value
  }
  readonly property string toggleLabel: {
    if (!root.installed) return "Не установлен"
    if (root.vpnState === "connecting") return "Подключение…"
    if (root.actionBusy) return root.vpnState === "on" ? "Отключаю…" : "Подключаю…"
    if (root.vpnState === "on") return "Отключить"
    return "Подключить"
  }
  readonly property string warnText: {
    if (root.actionError !== "") return root.actionError
    var last = String(root.vpn.last_error || "")
    if (root.vpn.caps_ok === false) {
      return "нет прав для TUN" + (last !== "" ? ": " + last
        : " — нужен CAP_NET_ADMIN (pkexec или установка пакета)")
    }
    if (last !== "") return "ошибка: " + last
    return ""
  }
  readonly property string expanderCount: {
    if (!root.expanded) {
      return root.profiles.length > 0 ? String(root.profiles.length) + " регионов" : ""
    }
    return root.nodes.length > 0 ? String(root.nodes.length) + " серверов" : ""
  }

  implicitWidth: Style.space(360)

  function formatUptime(seconds) {
    var total = Number(seconds || 0)
    if (!(total > 0)) return ""
    var hours = Math.floor(total / 3600)
    var minutes = Math.floor((total % 3600) / 60)
    if (hours > 0) return hours + " ч" + (minutes > 0 ? " " + minutes + " мин" : "")
    if (minutes > 0) return minutes + " мин"
    return Math.floor(total) + " с"
  }

  function rgba(color, alpha) {
    return "rgba(" + Math.round(color.r * 255) + "," + Math.round(color.g * 255)
      + "," + Math.round(color.b * 255) + "," + alpha + ")"
  }

  // --- действия ---------------------------------------------------------
  function toggleExpanded() {
    root.expanded = !root.expanded
    if (root.expanded) root.reload()
  }

  function toggle() {
    if (root.busy || !root.installed) return
    var turningOff = root.vpnState === "on" || root.vpnState === "degraded"
      || root.vpnState === "connecting"
    if (root.preview) {
      root.previewState = turningOff ? "off" : "on"
      return
    }
    root.actionError = ""
    root.actionBusy = true
    Backend.invoke(turningOff ? "vpn.off" : "vpn.on", {}, function(result, error) {
      root.actionBusy = false
      if (error) {
        root.actionError = error
        return
      }
      if (result && result.ok === false) {
        root.actionError = String(result.error || "команда не выполнена")
      }
    })
  }

  function reload() {
    root.loadError = ""
    if (root.preview) {
      root.profiles = Array.isArray(root.previewModel.profiles)
        ? root.previewModel.profiles : []
      root.loadPreviewNodes(root.currentProfile)
      return
    }
    Backend.invoke("vpn.profiles", null, function(result, error) {
      if (error) {
        root.loadError = error
        return
      }
      root.profiles = (result && result.profiles) ? result.profiles : []
      if (result && result.ok === false) {
        root.loadError = String(result.error || "профили не получены")
      }
      root.loadNodes(root.currentProfile, true)
    })
  }

  function loadPreviewNodes(index) {
    var source = root.previewModel.nodes
    var list = []
    if (Array.isArray(source)) {
      // Общий список для любого региона (упрощённый демо-режим).
      list = source
    } else if (source && typeof source === "object") {
      let key = String(index)
      if (source[key] !== undefined) list = source[key]
      else if (source["*"] !== undefined) list = source["*"]
    }
    root.nodes = list
    var pair = root.previewModel.best
    root.best = (pair && typeof pair === "object") ? pair : ({})
  }

  function loadNodes(index, force, markBest) {
    if (root.preview) {
      root.loadPreviewNodes(index)
      return
    }
    var key = String(index)
    if (!force && root.nodesCache[key] !== undefined) {
      root.nodes = root.nodesCache[key]
      return
    }
    if (root.nodesLoading) {
      root.queuedProfile = index
      return
    }
    root.nodesLoading = true
    Backend.invoke("vpn.nodes", { "profile_index": index }, function(result, error) {
      root.nodesLoading = false
      var queued = root.queuedProfile
      root.queuedProfile = -1
      if (error) {
        root.loadError = error
        if (queued >= 0 && String(queued) !== key) root.loadNodes(queued, false)
        return
      }
      var list = (result && result.nodes) ? result.nodes : []
      var cache = {}
      for (const id in root.nodesCache) cache[id] = root.nodesCache[id]
      cache[key] = list
      root.nodesCache = cache
      if (String(root.currentProfile) === key) root.nodes = list
      if (markBest) root.best = root.pickLowestDelay(list)
      if (result && result.ok === false) {
        root.loadError = String(result.error || "серверы не получены")
      }
      if (queued >= 0 && String(queued) !== key) root.loadNodes(queued, false)
    })
  }

  function selectProfile(index) {
    if (root.busy) return
    root.profileCursor = index
    if (root.preview) root.previewNode = -1
    root.loadNodes(index, false)
  }

  function selectNode(index) {
    if (root.busy) return
    if (root.preview) {
      root.previewNode = index
      return
    }
    root.actionError = ""
    root.actionBusy = true
    Backend.invoke("vpn.select",
      { "profile_index": root.currentProfile, "node_index": index },
      function(result, error) {
        root.actionBusy = false
        root.profileCursor = -1
        if (error) {
          root.actionError = error
          return
        }
        if (result && result.ok === false) {
          root.actionError = String(result.error || "сервер не выбран")
        }
      })
  }

  function pickBest() {
    if (root.busy) return
    root.actionError = ""
    if (root.preview) {
      let pair = root.previewModel.best
      root.best = (pair && typeof pair === "object") ? pair : ({})
      return
    }
    Backend.invoke("vpn.best", {}, function(result, error) {
      if (error) {
        root.actionError = error
        return
      }
      if (result && result.accepted === false) {
        root.actionError = "уже выполняется"
          + (result.reason ? ": " + String(result.reason) : "")
      }
    })
  }

  function pickLowestDelay(list) {
    var chosen = ({})
    var bestDelay = -1
    for (var i = 0; i < list.length; i++) {
      let node = list[i]
      if (!node || node.alive === false) continue
      let delay = Number(node.delay)
      if (!(delay >= 0) || !isFinite(delay)) continue
      if (bestDelay < 0 || delay < bestDelay) {
        bestDelay = delay
        chosen = node
      }
    }
    return chosen
  }

  function onBestJobDone(event) {
    if (String(event.status || "") === "failed") {
      root.actionError = String(event.error || "подбор не удался")
      return
    }
    root.actionError = ""
    root.profileCursor = -1
    // Результат задачи в событии не приходит: ★ считаем по свежим задержкам.
    root.loadNodes(root.currentProfile, true, true)
  }

  // --- содержимое карточки ---------------------------------------------
  Column {
    width: parent.width
    spacing: Style.space(8)

    Row {
      width: parent.width
      spacing: Style.space(10)

      Canvas {
        id: shield
        width: Style.space(24)
        height: Style.space(28)
        property color tone: root.stateColor
        onToneChanged: requestPaint()
        onWidthChanged: requestPaint()
        onHeightChanged: requestPaint()

        onPaint: {
          var ctx = getContext("2d")
          ctx.reset()
          var w = shield.width
          var h = shield.height
          var pad = 2
          var left = pad
          var right = w - pad
          var top = pad
          var bottom = h - pad
          var center = w / 2
          ctx.beginPath()
          ctx.moveTo(left, top + h * 0.12)
          ctx.lineTo(center, top)
          ctx.lineTo(right, top + h * 0.12)
          ctx.lineTo(right, top + h * 0.45)
          ctx.quadraticCurveTo(right, bottom - h * 0.12, center, bottom)
          ctx.quadraticCurveTo(left, bottom - h * 0.12, left, top + h * 0.45)
          ctx.closePath()
          ctx.fillStyle = root.rgba(shield.tone, 0.16)
          ctx.fill()
          ctx.lineWidth = 1.5
          ctx.strokeStyle = root.rgba(shield.tone, 0.95)
          ctx.stroke()
        }
      }

      Column {
        width: Math.max(0, parent.width - shield.width - parent.spacing)
        spacing: Style.space(2)

        Text {
          width: parent.width
          text: root.lineText
          textFormat: Text.PlainText
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          elide: Text.ElideRight
        }

        Text {
          width: parent.width
          text: root.stateText
          textFormat: Text.PlainText
          color: root.vpnState === "on" ? root.accent : root.stateColor
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          elide: Text.ElideRight
        }
      }
    }

    Text {
      width: parent.width
      visible: root.warnText !== ""
      text: root.warnText
      textFormat: Text.PlainText
      color: root.warning
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Rectangle {
      id: toggleButton
      width: Math.min(parent.width, toggleLabel.implicitWidth + Style.space(32))
      height: Style.space(30)
      radius: Style.cornerRadius > 0 ? Style.space(8) : 0
      color: toggleHover.containsMouse && !root.busy && root.installed
        ? Qt.rgba(root.stateColor.r, root.stateColor.g, root.stateColor.b, 0.18)
        : Qt.rgba(root.stateColor.r, root.stateColor.g, root.stateColor.b, 0.08)
      border.width: 1
      border.color: Qt.rgba(root.stateColor.r, root.stateColor.g, root.stateColor.b,
                            root.busy || !root.installed ? 0.25 : 0.70)
      opacity: root.installed ? 1 : 0.55

      Text {
        id: toggleLabel
        anchors.centerIn: parent
        text: root.toggleLabel
        textFormat: Text.PlainText
        color: root.busy ? root.dim : root.stateColor
        font.family: root.fontFamily
        font.pixelSize: Style.font.body
        font.bold: true
      }

      MouseArea {
        id: toggleHover
        anchors.fill: parent
        hoverEnabled: true
        enabled: !root.busy && root.installed
        cursorShape: Qt.PointingHandCursor
        onClicked: root.toggle()
      }
    }

    // --- раскрывашка «Регионы и серверы» --------------------------------
    Item {
      width: parent.width
      height: Style.space(24)

      Text {
        anchors.left: parent.left
        anchors.verticalCenter: parent.verticalCenter
        text: (root.expanded ? "▾ " : "▸ ") + "Регионы и серверы"
        textFormat: Text.PlainText
        color: root.expanded ? root.accent : root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
      }

      Text {
        anchors.right: parent.right
        anchors.verticalCenter: parent.verticalCenter
        visible: root.expanderCount !== ""
        text: root.expanderCount
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      MouseArea {
        anchors.fill: parent
        cursorShape: Qt.PointingHandCursor
        onClicked: root.toggleExpanded()
      }
    }

    Column {
      width: parent.width
      spacing: Style.space(6)
      visible: root.expanded

      Flow {
        width: parent.width
        spacing: Style.space(6)
        visible: root.profiles.length > 0

        Repeater {
          model: root.profiles

          delegate: Rectangle {
            id: chip
            required property var modelData
            readonly property bool current: Number(chip.modelData.index) === root.currentProfile
            width: chipLabel.implicitWidth + Style.space(16)
            height: Style.space(22)
            radius: Style.cornerRadius > 0 ? Style.space(6) : 0
            color: chip.current
              ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.18)
              : (chipHover.containsMouse && !root.busy
                ? Style.hoverFillFor(root.foreground, root.accent) : "transparent")
            border.width: 1
            border.color: chip.current
              ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.75)
              : root.hairline
            opacity: root.busy ? 0.6 : 1

            Text {
              id: chipLabel
              anchors.centerIn: parent
              text: String(chip.modelData.name || ("регион " + String(chip.modelData.index)))
              textFormat: Text.PlainText
              color: chip.current ? root.accent : root.foreground
              font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }

            MouseArea {
              id: chipHover
              anchors.fill: parent
              hoverEnabled: true
              enabled: !root.busy
              cursorShape: Qt.PointingHandCursor
              onClicked: root.selectProfile(Number(chip.modelData.index))
            }
          }
        }
      }

      Text {
        width: parent.width
        visible: root.profiles.length === 0 && !root.nodesLoading && root.loadError === ""
        text: "регионы не загружены"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      ServerList {
        width: parent.width
        nodes: root.nodes
        best: root.best
        currentIndex: root.currentNode
        busy: root.busy
        loading: root.nodesLoading
        job: Backend.job
        error: root.loadError
        foreground: root.foreground
        accent: root.accent
        warning: root.warning
        urgent: root.urgent
        muted: root.muted
        onSelect: function(index) { root.selectNode(index) }
        onRefreshRequested: root.reload()
        onBestRequested: root.pickBest()
      }
    }
  }

  Connections {
    target: Backend

    function onJobChanged() {
      var event = Backend.job
      if (!event || typeof event !== "object") return
      if (String(event.job_type || "") !== "vpn.best") return
      if (String(event.action || "") !== "done") return
      root.onBestJobDone(event)
    }
  }

  Component.onCompleted: {
    // В демо данные лежат рядом: заполняем сразу, без запроса к агенту.
    if (root.preview) root.reload()
  }
}

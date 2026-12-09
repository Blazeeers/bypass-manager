// Мини-контроль VPN на Главной: сервер, состояние, вкл/выкл.
//
// Полная карточка VpnCard с регионами и серверами осталась на вкладке
// «Профили»-стороне (там же раскрытие списка), а на Главной нужен один
// взгляд и одна кнопка. Действия — только Backend.invoke("vpn.on"/"vpn.off");
// своих таймеров и лечения здесь нет, статус приходит снапшотом.
//
// preview: true — демо: клик меняет локальное состояние и пишет строку,
// агент и VPN не трогаются.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Card {
  id: root

  title: "VPN"
  icon: "◈"

  property var vpn: ({})
  property bool preview: false
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  // Демо: локальное состояние и итог клика.
  property string previewState: ""
  property bool actionBusy: false
  property string notice: ""
  property string failText: ""

  readonly property string vpnState: root.preview && root.previewState !== ""
    ? root.previewState : (String(root.vpn.state || "") || "off")
  readonly property bool on: root.vpnState === "on" || root.vpnState === "partial"
  readonly property bool connecting: root.vpnState === "connecting"
    || root.vpnState === "stopping"
  readonly property bool installed: root.vpn.installed !== false
  readonly property string serverName: {
    var node = String(root.vpn.node_name || "")
    if (node !== "") return node
    var profile = String(root.vpn.profile_name || "")
    return profile !== "" ? profile : "сервер не выбран"
  }
  readonly property string stateText: {
    if (root.vpnState === "on") return "подключён"
    if (root.vpnState === "partial") return "частично"
    if (root.vpnState === "connecting") return "подключается…"
    if (root.vpnState === "stopping") return "отключается…"
    if (root.vpnState === "degraded") return "с проблемами"
    if (root.vpnState === "error") return "ошибка"
    return "выключен"
  }
  readonly property color stateColor: {
    if (root.on) return Commons.Color.accent
    if (root.vpnState === "degraded" || root.vpnState === "error") return Commons.Color.urgent
    if (root.connecting) return root.warning
    return root.muted
  }
  readonly property int uptime: Number(root.vpn.uptime || 0)
  readonly property string uptimeText: {
    if (!root.on || !(root.uptime > 0)) return ""
    var sec = root.uptime
    if (sec >= 3600) return Math.floor(sec / 3600) + " ч " + Math.floor((sec % 3600) / 60) + " мин"
    if (sec >= 60) return Math.floor(sec / 60) + " мин"
    return sec + " с"
  }
  readonly property bool busy: root.actionBusy || root.connecting
  readonly property string buttonLabel: root.busy
    ? "работаю…" : (root.on ? "Отключить" : "Подключить")

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(Commons.Color.foreground, 1.55)
  readonly property color hoverFill: Style.hoverFillFor(Commons.Color.foreground,
                                                        Commons.Color.accent)

  function toggle() {
    if (root.busy || !root.installed) return
    root.notice = ""
    root.failText = ""
    var next = !root.on
    if (root.preview) {
      root.previewState = next ? "on" : "off"
      root.notice = next ? "демо: vpn.on" : "демо: vpn.off"
      return
    }
    root.actionBusy = true
    Backend.invoke(next ? "vpn.on" : "vpn.off", {}, function(result, error) {
      root.actionBusy = false
      if (error) {
        root.failText = error
        return
      }
      if (result && result.ok === false) {
        root.failText = String(result.error || "VPN не переключился")
        return
      }
      root.notice = next ? "команда подключения отправлена" : "команда отключения отправлена"
    })
  }

  Row {
    width: parent.width
    spacing: Style.space(8)

    Rectangle {
      width: Style.space(8)
      height: width
      radius: width / 2
      color: root.stateColor
      anchors.verticalCenter: parent.verticalCenter
    }

    Column {
      width: Math.max(0, parent.width - Style.space(8) - parent.spacing * 2
                        - stateLabel.implicitWidth)
      spacing: Style.space(1)

      Text {
        width: parent.width
        text: root.serverName
        textFormat: Text.PlainText
        color: Commons.Color.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        font.bold: true
        elide: Text.ElideRight
      }

      Text {
        width: parent.width
        visible: text !== ""
        text: root.uptimeText
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        elide: Text.ElideRight
      }
    }

    Text {
      id: stateLabel
      text: root.stateText
      textFormat: Text.PlainText
      color: root.stateColor
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      anchors.verticalCenter: parent.verticalCenter
    }
  }

  Rectangle {
    id: toggleButton
    width: Math.max(Style.space(96), toggleLabel.implicitWidth + Style.space(20))
    height: Style.space(28)
    radius: Style.cornerRadius > 0 ? Style.space(7) : 0
    color: toggleHover.containsMouse && !root.busy
      ? root.hoverFill : "transparent"
    border.width: 1
    border.color: Qt.rgba(Commons.Color.accent.r, Commons.Color.accent.g,
                          Commons.Color.accent.b, 0.45)
    opacity: root.busy || !root.installed ? 0.55 : 1

    Behavior on color { ColorAnimation { duration: Style.duration(120) } }

    Text {
      id: toggleLabel
      anchors.centerIn: parent
      text: root.installed ? root.buttonLabel : "не установлен"
      textFormat: Text.PlainText
      color: Commons.Color.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      font.bold: true
    }

    MouseArea {
      id: toggleHover
      anchors.fill: parent
      enabled: !root.busy && root.installed
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: root.toggle()
    }
  }

  Text {
    width: parent.width
    visible: root.failText !== ""
    text: root.failText
    textFormat: Text.PlainText
    color: Commons.Color.urgent
    font.family: root.fontFamily
    font.pixelSize: Style.font.caption
    wrapMode: Text.WordWrap
  }

  Text {
    width: parent.width
    visible: root.notice !== ""
    text: root.notice
    textFormat: Text.PlainText
    color: root.muted
    font.family: root.fontFamily
    font.pixelSize: Style.font.caption
    wrapMode: Text.WordWrap
  }
}

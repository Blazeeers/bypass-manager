// Одна строка проверки из health.items.
//
// Точка цвета по state (ok/warn/down/unknown), имя, detail и время в мс.
// Необязательная кнопка действия: показывается, если задан actionLabel,
// и просто отдаёт наружу сигнал action(id) — сами действия делают страницы.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var item: ({})
  property string actionLabel: ""

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color urgent: Commons.Color.urgent
  property color muted: Commons.Color.muted

  signal action(string id)

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property string itemState: String(root.item.state || "unknown")
  readonly property string name: {
    var value = String(root.item.name || root.item.id || "")
    return value !== "" ? value : "сервис"
  }
  readonly property string detail: String(root.item.detail || "")
  readonly property bool hasMs: root.item.ms !== undefined && root.item.ms !== null
  readonly property bool showAction: root.actionLabel !== ""

  readonly property color stateColor: {
    if (root.itemState === "ok") return root.accent
    if (root.itemState === "warn" || root.itemState === "warning") return root.warning
    if (root.itemState === "down" || root.itemState === "error" || root.itemState === "fail") return root.urgent
    return root.muted
  }

  implicitHeight: Math.max(Style.space(24), nameColumn.implicitHeight)
  implicitWidth: Style.space(200)

  Rectangle {
    id: dot
    width: Style.space(7)
    height: width
    radius: width / 2
    color: root.itemStateColor
    anchors.verticalCenter: parent.verticalCenter
  }

  Column {
    id: nameColumn
    anchors.left: dot.right
    anchors.leftMargin: Style.space(8)
    anchors.right: meta.left
    anchors.rightMargin: Style.space(8)
    anchors.verticalCenter: parent.verticalCenter
    spacing: Style.space(1)

    Text {
      width: parent.width
      text: root.name
      textFormat: Text.PlainText
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      elide: Text.ElideRight
    }

    Text {
      width: parent.width
      visible: text !== ""
      text: root.detail
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      elide: Text.ElideRight
    }
  }

  Text {
    id: meta
    anchors.right: button.visible ? button.left : parent.right
    anchors.rightMargin: button.visible ? Style.space(8) : 0
    anchors.verticalCenter: parent.verticalCenter
    text: root.hasMs ? (String(root.item.ms) + " мс") : ""
    visible: root.hasMs
    textFormat: Text.PlainText
    color: root.dim
    font.family: root.fontFamily
    font.pixelSize: Style.font.caption
  }

  Rectangle {
    id: button
    visible: root.showAction
    anchors.right: parent.right
    anchors.verticalCenter: parent.verticalCenter
    width: visible ? Style.space(24) : 0
    height: Style.space(20)
    radius: Style.cornerRadius > 0 ? Style.space(6) : 0
    color: buttonHover.containsMouse ? Style.hoverFillFor(root.foreground, root.accent) : "transparent"
    border.width: 1
    border.color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.18)

    Text {
      anchors.centerIn: parent
      text: root.actionLabel
      textFormat: Text.PlainText
      color: root.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
    }

    MouseArea {
      id: buttonHover
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: root.action(String(root.item.id || ""))
    }
  }
}

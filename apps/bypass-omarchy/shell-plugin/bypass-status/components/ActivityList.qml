// Последние пять записей snapshot.activity: {ts, kind, text}.
//
// Время показывается относительно снимка («N мин назад»). Своего таймера нет:
// обновится со следующим снапшотом. Пусто — «пока ничего не делал».
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var activity: []

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color muted: Commons.Color.muted

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property var entries: (root.activity && root.activity.length)
    ? root.activity.slice(0, 5) : []

  implicitHeight: column.implicitHeight
  implicitWidth: Style.space(200)

  function ago(ts) {
    var moment = Number(ts || 0)
    if (moment <= 0) return ""
    var delta = Math.floor(Date.now() / 1000 - moment)
    if (delta < 0) delta = 0
    if (delta < 60) return "только что"
    if (delta < 3600) return Math.floor(delta / 60) + " мин назад"
    if (delta < 86400) return Math.floor(delta / 3600) + " ч назад"
    return Math.floor(delta / 86400) + " дн назад"
  }

  Column {
    id: column
    width: parent.width
    spacing: Style.space(6)

    Repeater {
      model: root.entries

      delegate: Item {
        required property var modelData
        width: column.width
        height: Math.max(message.implicitHeight, stamp.implicitHeight)

        Text {
          id: message
          anchors.left: parent.left
          anchors.right: stamp.left
          anchors.rightMargin: Style.space(8)
          anchors.verticalCenter: parent.verticalCenter
          text: String(modelData.text || "")
          textFormat: Text.PlainText
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          elide: Text.ElideRight
        }

        Text {
          id: stamp
          anchors.right: parent.right
          anchors.verticalCenter: parent.verticalCenter
          text: root.ago(modelData.ts)
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }
      }
    }

    Text {
      width: parent.width
      visible: root.entries.length === 0
      text: "пока ничего не делал"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }
  }
}

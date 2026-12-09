// Список сервисов из snapshot.health.
//
// Рисует summary и строки health.items. Пусто — честная строка «проверок
// ещё не было» / «сервисы не отдали данные». Действия не выполняет:
// пробрасывает action(id) наружу.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var health: ({})

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent

  signal action(string id)

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property var items: (root.health && root.health.items) ? root.health.items : []
  readonly property string summary: root.health ? String(root.health.summary || "") : ""
  readonly property bool checked: root.health ? Number(root.health.checked || 0) > 0 : false

  implicitHeight: column.implicitHeight
  implicitWidth: Style.space(200)

  Column {
    id: column
    width: parent.width
    spacing: Style.space(6)

    Text {
      width: parent.width
      visible: root.summary !== ""
      text: root.summary
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Repeater {
      model: root.items

      delegate: ServiceRow {
        required property var modelData
        width: column.width
        item: modelData
        foreground: root.foreground
        accent: root.accent
        onAction: function(id) { root.action(id) }
      }
    }

    Text {
      width: parent.width
      visible: root.items.length === 0
      text: root.checked ? "сервисы не отдали данные" : "проверок ещё не было"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      wrapMode: Text.WordWrap
    }
  }
}

// Скруглённая карточка панели. Только оформление: ни логики, ни таймеров.
// Заголовок с необязательным глифом, тело — default-слот content.
//
// Цвета берутся из темы Omarchy; снаружи можно передать foreground/accent,
// чтобы карточка совпадала с цветом бара (Panel.qml поступает так же).
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property string title: ""
  // Текстовый глиф (◆, ▤, ↻): без внешних PNG, чтобы не зависеть от иконок.
  property string icon: ""
  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color urgent: Commons.Color.urgent

  // Содержимое карточки: дети попадают в Column после заголовка.
  default property alias content: body.data

  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color cardFill: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.05)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)
  readonly property string fontFamily: Style.font.family

  implicitWidth: Style.space(360)
  implicitHeight: body.implicitHeight + Style.space(24)

  Behavior on opacity {
    NumberAnimation { duration: Style.duration(160) }
  }

  Rectangle {
    id: surface
    anchors.fill: parent
    radius: Style.cornerRadius > 0 ? Style.space(12) : 0
    color: root.cardFill
    border.width: 1
    border.color: root.hairline
  }

  Column {
    id: body
    anchors.left: parent.left
    anchors.right: parent.right
    anchors.top: parent.top
    anchors.margins: Style.space(12)
    spacing: Style.space(8)

    Row {
      width: parent.width
      spacing: Style.space(8)
      visible: root.icon !== "" || root.title !== ""

      Text {
        id: glyph
        visible: root.icon !== ""
        text: root.icon
        color: root.accent
        font.family: root.fontFamily
        font.pixelSize: Style.font.iconLarge
      }

      Text {
        width: Math.max(0, parent.width - (glyph.visible ? glyph.width + parent.spacing : 0))
        visible: root.title !== ""
        text: root.title
        textFormat: Text.PlainText
        color: root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.title
        font.bold: true
        elide: Text.ElideRight
      }
    }
  }
}

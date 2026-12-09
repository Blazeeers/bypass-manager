// Строка настройки: заголовок, подпись и контрол справа (Ф5b).
//
// Контрол — либо собственный тумблер (toggle: true, checked), либо любой
// элемент из control-слота: справа кладут Segmented, выбор или кнопку.
// Слот получает фиксированную ширину controlWidth, поэтому строки в одной
// карточке выравниваются, а подписи не заезжают под контрол.
//
// Наружу — только changed(value): сама строка ничего не сохраняет и агента
// не зовёт, решение принимает страница.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property string title: ""
  property string subtitle: ""
  // true — рисуем тумблер и отдаём changed(bool); false — control-слот.
  property bool toggle: false
  property bool checked: false
  property bool rowEnabled: true
  // Ширина правой части для control-слота (у тумблера своя).
  property real controlWidth: Style.space(150)

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color muted: Commons.Color.muted

  // Содержимое правой части, когда toggle: false.
  default property alias control: slot.data

  signal changed(var value)

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.14)
  readonly property real gap: Style.space(10)

  implicitWidth: Style.space(300)
  implicitHeight: Math.max(Style.space(24),
                           Math.max(labels.implicitHeight,
                                    root.toggle ? toggleRect.height : slot.height))
  opacity: root.rowEnabled ? 1 : 0.5

  Column {
    id: labels
    anchors.left: parent.left
    anchors.right: controlArea.left
    anchors.rightMargin: root.gap
    anchors.verticalCenter: parent.verticalCenter
    spacing: Style.space(2)

    Text {
      width: parent.width
      text: root.title
      textFormat: Text.PlainText
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      elide: Text.ElideRight
    }

    Text {
      width: parent.width
      visible: root.subtitle !== ""
      text: root.subtitle
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }
  }

  Item {
    id: controlArea
    anchors.right: parent.right
    anchors.verticalCenter: parent.verticalCenter
    width: root.toggle ? toggleRect.width : root.controlWidth
    height: root.toggle ? toggleRect.height : Math.max(Style.space(22), slot.height)

    // Тумблер: дорожка + knob, knob едет через Behavior on x.
    Rectangle {
      id: toggleRect
      visible: root.toggle
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      width: Style.space(40)
      height: Style.space(22)
      radius: height / 2
      color: root.checked ? root.accent
        : Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.18)
      border.width: 1
      border.color: root.checked ? root.accent : root.hairline

      Behavior on color { ColorAnimation { duration: Style.duration(140) } }

      Rectangle {
        id: knob
        width: parent.height - Style.space(4)
        height: width
        radius: width / 2
        y: (parent.height - height) / 2
        x: root.checked ? parent.width - width - Style.space(2) : Style.space(2)
        color: root.checked ? Commons.Color.background : root.foreground

        Behavior on x {
          NumberAnimation {
            duration: Style.duration(160)
            easing.type: Easing.Bezier
            easing.bezierCurve: Style.easeOut
          }
        }
      }

      MouseArea {
        anchors.fill: parent
        enabled: root.rowEnabled
        hoverEnabled: true
        cursorShape: Qt.PointingHandCursor
        onClicked: root.changed(!root.checked)
      }
    }

    // Слот для Segmented/выбора: ширина задана, высота — по содержимому.
    Item {
      id: slot
      visible: !root.toggle
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      width: root.controlWidth
      height: childrenRect.height
    }
  }
}

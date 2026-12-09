// Небольшой переключатель вариантов (Ф5b): тема, маршрут YouTube/Discord.
//
// model — список строк или объектов {value, label}; value — выбранное
// значение, selected(value) — наружу. Индикатор едет через Behavior on x,
// как в TabStrip, поэтому переключение выглядит движением, а не подменой.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var model: []
  property var value
  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent

  signal selected(var value)

  readonly property int count: root.model ? root.model.length : 0
  readonly property real segWidth: root.count > 0 ? root.width / root.count : root.width
  readonly property string fontFamily: Style.font.family
  readonly property color hoverFill: Style.hoverFillFor(root.foreground, root.accent)
  readonly property color selectedFill: Style.selectedFillFor(root.foreground, root.accent)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.14)

  implicitWidth: Style.space(150)
  implicitHeight: Style.space(26)

  function itemValue(index) {
    var item = root.model[index]
    if (item !== null && item !== undefined && typeof item === "object"
        && item.value !== undefined) return item.value
    return item
  }

  function itemLabel(index) {
    var item = root.model[index]
    if (item !== null && item !== undefined && typeof item === "object"
        && item.label !== undefined) return String(item.label)
    return String(item)
  }

  function activeIndex() {
    for (let i = 0; i < root.count; i++) {
      if (root.itemValue(i) === root.value) return i
    }
    return -1
  }

  Rectangle {
    anchors.fill: parent
    radius: Style.cornerRadius > 0 ? Style.space(7) : 0
    color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.06)
    border.width: 1
    border.color: root.hairline
  }

  Rectangle {
    id: indicator
    visible: root.activeIndex() >= 0
    x: Math.max(0, root.activeIndex()) * root.segWidth
    y: 0
    width: root.segWidth
    height: root.height
    radius: Style.cornerRadius > 0 ? Style.space(6) : 0
    color: root.selectedFill
    border.width: 1
    border.color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.45)

    Behavior on x {
      NumberAnimation {
        duration: Style.duration(180)
        easing.type: Easing.Bezier
        easing.bezierCurve: Style.easeOut
      }
    }
    Behavior on width {
      NumberAnimation { duration: Style.duration(180) }
    }
  }

  Row {
    anchors.fill: parent

    Repeater {
      model: root.model

      delegate: Item {
        id: segment
        required property var modelData
        required property int index
        width: root.segWidth
        height: root.height

        readonly property bool active: root.activeIndex() === segment.index

        Rectangle {
          anchors.fill: parent
          anchors.margins: Style.space(2)
          radius: Style.cornerRadius > 0 ? Style.space(5) : 0
          color: hover.containsMouse && !segment.active ? root.hoverFill : "transparent"
          Behavior on color { ColorAnimation { duration: Style.duration(120) } }
        }

        Text {
          anchors.centerIn: parent
          width: Math.max(0, parent.width - Style.space(6))
          horizontalAlignment: Text.AlignHCenter
          text: root.itemLabel(segment.index)
          textFormat: Text.PlainText
          elide: Text.ElideRight
          color: segment.active ? root.accent : root.foreground
          opacity: segment.active ? 1 : 0.75
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          font.bold: segment.active
          Behavior on color { ColorAnimation { duration: Style.duration(140) } }
        }

        MouseArea {
          id: hover
          anchors.fill: parent
          hoverEnabled: true
          cursorShape: Qt.PointingHandCursor
          onClicked: {
            var picked = root.itemValue(segment.index)
            if (picked !== root.value) root.selected(picked)
          }
        }
      }
    }
  }
}

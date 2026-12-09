pragma ComponentBehavior: Bound

// Полоска вкладок панели: model = [{ id, label }], currentIndex, activated.
//
// Индикатор — отдельный прямоугольник под активной вкладкой, который едет
// через Behavior on x/width: переключение выглядит движением, а не подменой
// кадра. Стиль (подсветка, hover, шрифт) — токены Omarchy.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var model: []
  property int currentIndex: 0
  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent

  signal activated(int index)

  readonly property int count: root.model ? root.model.length : 0
  readonly property real tabWidth: root.count > 0 ? root.width / root.count : root.width
  readonly property string fontFamily: Style.font.family
  readonly property color hoverFill: Style.hoverFillFor(root.foreground, root.accent)
  readonly property color selectedFill: Style.selectedFillFor(root.foreground, root.accent)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)

  implicitHeight: Style.space(36)

  Rectangle {
    anchors.left: parent.left
    anchors.right: parent.right
    anchors.bottom: parent.bottom
    height: 1
    color: root.hairline
  }

  // Подложка активной вкладки.
  Rectangle {
    x: root.currentIndex * root.tabWidth
    width: root.tabWidth
    height: root.height
    radius: Style.cornerRadius > 0 ? Style.space(6) : 0
    color: root.selectedFill

    Behavior on x {
      NumberAnimation {
        duration: Style.duration(180)
        easing.type: Easing.Bezier
        easing.bezierCurve: Style.easeOut
      }
    }
    Behavior on width {
      NumberAnimation {
        duration: Style.duration(180)
        easing.type: Easing.Bezier
        easing.bezierCurve: Style.easeOut
      }
    }
  }

  // Индикатор под активной вкладкой.
  Rectangle {
    x: root.currentIndex * root.tabWidth
    y: root.height - height
    width: root.tabWidth
    height: Math.max(2, Style.space(2))
    radius: height / 2
    color: root.accent

    Behavior on x {
      NumberAnimation {
        duration: Style.duration(180)
        easing.type: Easing.Bezier
        easing.bezierCurve: Style.easeOut
      }
    }
    Behavior on width {
      NumberAnimation {
        duration: Style.duration(180)
        easing.type: Easing.Bezier
        easing.bezierCurve: Style.easeOut
      }
    }
  }

  Row {
    anchors.fill: parent

    Repeater {
      model: root.model

      delegate: Item {
        id: tab
        required property var modelData
        required property int index
        width: root.tabWidth
        height: root.height

        readonly property bool active: root.currentIndex === tab.index

        Rectangle {
          anchors.fill: parent
          anchors.margins: Style.space(2)
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: hover.containsMouse && !tab.active ? root.hoverFill : "transparent"
          Behavior on color { ColorAnimation { duration: Style.duration(120) } }
        }

        Text {
          anchors.centerIn: parent
          width: Math.max(0, parent.width - Style.space(8))
          horizontalAlignment: Text.AlignHCenter
          text: tab.modelData && tab.modelData.label !== undefined
            ? String(tab.modelData.label) : String(tab.modelData)
          textFormat: Text.PlainText
          elide: Text.ElideRight
          color: tab.active ? root.accent : root.foreground
          opacity: tab.active ? 1 : 0.75
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          font.bold: tab.active
          Behavior on color { ColorAnimation { duration: Style.duration(140) } }
        }

        MouseArea {
          id: hover
          anchors.fill: parent
          hoverEnabled: true
          cursorShape: Qt.PointingHandCursor
          onClicked: root.activated(tab.index)
        }
      }
    }
  }
}

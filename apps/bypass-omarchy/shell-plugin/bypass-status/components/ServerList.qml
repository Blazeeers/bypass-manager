// Список серверов выбранного региона (план 2.2, карточка VPN).
//
// Чистое отображение: строки из `vpn.nodes`, `★` — лучший, `●` — текущий,
// задержка с цветом по порогам (<300 мс, <800 мс, дальше). Клик по строке
// отдаёт `select(index)` наружу, кнопки — `bestRequested`/`refreshRequested`.
// Сами ничего не зовут: запросы делает VpnCard, чтобы у данных был один
// владелец и один кэш.
//
// `busy` (задача агента или connecting) блокирует строки и кнопки; прогресс
// долгой задачи `vpn.best` приходит событием `job` и рисуется полоской.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var nodes: []
  // Лучшая пара из vpn.best / previewModel: {profile_index, node_index, name, delay}.
  property var best: ({})
  // Текущий сервер из снапшота; -1 — «авто» (ничего не подсвечиваем).
  property int currentIndex: -1
  property bool busy: false
  property bool loading: false
  // Последнее событие `job` из Backend.job.
  property var job: null
  property string error: ""

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color urgent: Commons.Color.urgent
  property color muted: Commons.Color.muted

  signal select(int index)
  signal refreshRequested()
  signal bestRequested()

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                           root.foreground.b, 0.12)
  readonly property var list: Array.isArray(root.nodes) ? root.nodes : []

  readonly property int bestIndex: {
    var pair = root.best
    if (!pair || typeof pair !== "object") return -1
    var index = Number(pair.node_index)
    return isFinite(index) ? index : -1
  }

  readonly property bool jobRunning: {
    var event = root.job
    if (!event || typeof event !== "object") return false
    return String(event.job_type || "") === "vpn.best"
      && String(event.status || "") === "running"
  }
  readonly property real jobProgress: {
    var event = root.job
    if (!event || typeof event !== "object") return 0
    var value = Number(event.progress)
    return isFinite(value) ? Math.max(0, Math.min(1, value)) : 0
  }
  readonly property string jobNote: {
    var event = root.job
    if (!event || typeof event !== "object") return ""
    return String(event.note || "")
  }

  implicitHeight: column.implicitHeight
  implicitWidth: Style.space(220)

  // Задержка: быстрая — акцентом, средняя — предупреждением, медленная/мёртвая — тревогой.
  function delayColor(value, alive) {
    if (alive === false) return root.urgent
    var ms = Number(value)
    if (!(ms >= 0) || !isFinite(ms)) return root.muted
    if (ms < 300) return root.accent
    if (ms < 800) return root.warning
    return root.urgent
  }

  function rowName(item) {
    var name = String(item.name || "")
    return name !== "" ? name : ("сервер " + String(item.index))
  }

  function rowDetail(item) {
    return String(item.detail || "")
  }

  Column {
    id: column
    width: parent.width
    spacing: Style.space(4)

    // --- действия -------------------------------------------------------
    Row {
      width: parent.width
      spacing: Style.space(6)

      Rectangle {
        id: bestButton
        width: bestLabel.implicitWidth + Style.space(18)
        height: Style.space(24)
        radius: Style.cornerRadius > 0 ? Style.space(7) : 0
        color: bestHover.containsMouse && !root.busy
          ? Style.hoverFillFor(root.foreground, root.accent) : "transparent"
        border.width: 1
        border.color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b,
                              root.busy ? 0.20 : 0.55)
        opacity: root.busy ? 0.55 : 1

        Text {
          id: bestLabel
          anchors.centerIn: parent
          text: root.jobRunning ? "★ Подбираю…" : "★ Подобрать лучший"
          textFormat: Text.PlainText
          color: root.accent
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }

        MouseArea {
          id: bestHover
          anchors.fill: parent
          hoverEnabled: true
          enabled: !root.busy
          cursorShape: Qt.PointingHandCursor
          onClicked: root.bestRequested()
        }
      }

      Rectangle {
        id: refreshButton
        width: refreshLabel.implicitWidth + Style.space(18)
        height: Style.space(24)
        radius: Style.cornerRadius > 0 ? Style.space(7) : 0
        color: refreshHover.containsMouse && !root.busy
          ? Style.hoverFillFor(root.foreground, root.accent) : "transparent"
        border.width: 1
        border.color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.18)
        opacity: root.busy ? 0.55 : 1

        Text {
          id: refreshLabel
          anchors.centerIn: parent
          text: "↻ Обновить список"
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }

        MouseArea {
          id: refreshHover
          anchors.fill: parent
          hoverEnabled: true
          enabled: !root.busy
          cursorShape: Qt.PointingHandCursor
          onClicked: root.refreshRequested()
        }
      }
    }

    // --- прогресс долгой задачи ----------------------------------------
    Column {
      width: parent.width
      spacing: Style.space(3)
      visible: root.jobRunning

      Text {
        width: parent.width
        text: (root.jobNote !== "" ? root.jobNote : "подбираю сервер…")
          + " · " + Math.round(root.jobProgress * 100) + "%"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        elide: Text.ElideRight
      }

      Rectangle {
        width: parent.width
        height: Style.space(3)
        radius: height / 2
        color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.12)

        Rectangle {
          width: parent.width * root.jobProgress
          height: parent.height
          radius: parent.radius
          color: root.accent
        }
      }
    }

    // --- служебные строки ----------------------------------------------
    Text {
      width: parent.width
      visible: root.error !== ""
      text: root.error
      textFormat: Text.PlainText
      color: root.warning
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Text {
      width: parent.width
      visible: root.loading
      text: "загружаю серверы…"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
    }

    Text {
      width: parent.width
      visible: !root.loading && root.list.length === 0 && root.error === ""
      text: "нет списка · обновите"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }

    // --- строки серверов ------------------------------------------------
    Repeater {
      model: root.list

      delegate: Item {
        id: row
        required property var modelData
        width: column.width
        height: Style.space(24)

        readonly property bool current: root.currentIndex === Number(row.modelData.index)
        readonly property bool isBest: root.bestIndex === Number(row.modelData.index)
        readonly property bool alive: row.modelData.alive !== false
        readonly property bool hasDelay: row.modelData.delay !== undefined
          && row.modelData.delay !== null
        readonly property string mark: (row.isBest ? "★" : "") + (row.current ? "●" : "")

        Rectangle {
          anchors.fill: parent
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: rowHover.containsMouse && !root.busy && row.alive
            ? Style.hoverFillFor(root.foreground, root.accent) : "transparent"
        }

        Text {
          id: marks
          width: Style.space(26)
          anchors.left: parent.left
          anchors.leftMargin: Style.space(4)
          anchors.verticalCenter: parent.verticalCenter
          text: row.mark
          textFormat: Text.PlainText
          color: row.current ? root.accent : root.warning
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
        }

        Text {
          id: nameText
          anchors.left: marks.right
          anchors.leftMargin: Style.space(6)
          anchors.right: delayText.left
          anchors.rightMargin: Style.space(8)
          anchors.verticalCenter: parent.verticalCenter
          text: root.rowName(row.modelData)
          textFormat: Text.PlainText
          color: !row.alive ? root.muted : (row.current ? root.accent : root.foreground)
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          elide: Text.ElideRight
        }

        Text {
          id: delayText
          anchors.right: parent.right
          anchors.rightMargin: Style.space(4)
          anchors.verticalCenter: parent.verticalCenter
          text: !row.alive ? "не отвечает"
            : (row.hasDelay ? String(Math.round(Number(row.modelData.delay))) + " мс" : "—")
          textFormat: Text.PlainText
          color: root.delayColor(row.modelData.delay, row.alive)
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }

        MouseArea {
          id: rowHover
          anchors.fill: parent
          hoverEnabled: true
          enabled: !root.busy && row.alive
          cursorShape: Qt.PointingHandCursor
          onClicked: root.select(Number(row.modelData.index))
        }
      }
    }
  }
}

// Вкладка «История» (Ф6b): сводка, полоса уровней и лента переходов.
//
// Данные: history.get {hours} → {ok, rows[], summary, history_summary}.
// Строка истории: {at, level, verdict, vpn, node, items{id: state}};
// сводка: {window, uptime, failures, switches, heals, checks, ok, bad, ...}.
// До первого ответа показывается snapshot.history_summary из state.json —
// там та же сводка, её пишет supervisor.
//
// Чтение с диска, сети нет. preview: previewModel подставляется вместо
// history.get, кнопка «обновить» ничего не зовёт. Агент открытие вкладки
// не тревожит зря: запрос один на подключение.
import QtQuick
import QtQuick.Controls
import qs.Commons
import qs.Commons as Commons
import "../components"

Item {
  id: root

  property var snapshot: ({})
  // { rows: [...], summary: {...}, history_summary: {...} } — демо.
  property var previewModel: null
  property int hours: 24

  property var rows: []
  property var summary: ({})
  property var storedSummary: ({})
  property bool busy: false
  property string notice: ""
  property string errorText: ""

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property var snap: (root.snapshot && typeof root.snapshot === "object")
    ? root.snapshot : ({})
  readonly property var snapSummary: (root.snap.history_summary
    && typeof root.snap.history_summary === "object") ? root.snap.history_summary : ({})

  readonly property string fontFamily: Style.font.family
  readonly property color fg: Commons.Color.foreground
  readonly property color accent: Commons.Color.accent
  readonly property color urgent: Commons.Color.urgent
  readonly property color warning: Commons.Color.warning
  readonly property color muted: Commons.Color.muted
  readonly property color dim: Qt.darker(root.fg, 1.55)
  readonly property color hairline: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.12)
  readonly property color hoverFill: Style.hoverFillFor(root.fg, root.accent)

  readonly property int feedLimit: 12

  // Сегмент полосы уровней под курсором: -1 — курсора нет.
  property int hoverIndex: -1
  property var hoverRow: null

  implicitHeight: column.implicitHeight

  Component.onCompleted: root.load()

  onRowsChanged: {
    root.hoverIndex = -1
    root.hoverRow = null
    graph.requestPaint()
  }

  onHoverIndexChanged: graph.requestPaint()

  Connections {
    target: Backend

    function onConnectedChanged() {
      if (Backend.connected && !root.preview && root.rows.length === 0) root.request()
    }
  }

  // --- данные -----------------------------------------------------------
  function load() {
    root.errorText = ""
    if (root.preview) {
      root.applyPreview()
      return
    }
    if (Backend.connected) root.request()
  }

  function applyPreview() {
    var source = root.previewModel
    root.rows = Array.isArray(source.rows) ? source.rows : []
    root.summary = (source.summary && typeof source.summary === "object")
      ? source.summary : ({})
    root.storedSummary = (source.history_summary && typeof source.history_summary === "object")
      ? source.history_summary : ({})
    console.log("HistoryPage preview: rows=" + root.rows.length
      + " uptime=" + root.numberText("uptime") + " failures=" + root.numberText("failures")
      + " switches=" + root.numberText("switches") + " heals=" + root.numberText("heals"))
  }

  function request() {
    if (root.busy) return
    root.busy = true
    root.errorText = ""
    root.notice = ""
    if (root.preview) {
      root.busy = false
      root.notice = "демо: история уже загружена"
      return
    }
    Backend.invoke("history.get", { hours: root.hours }, function(result, error) {
      root.busy = false
      if (error) {
        root.errorText = error
        return
      }
      if (!result || typeof result !== "object" || Array.isArray(result)) {
        root.errorText = "история не получена: пустой или неверный ответ агента"
        return
      }
      if (result.ok === false) {
        root.errorText = "история не получена: "
          + String(result.error || "ошибка агента")
        return
      }
      root.rows = Array.isArray(result.rows) ? result.rows : []
      root.summary = (result.summary && typeof result.summary === "object")
        ? result.summary : ({})
      root.storedSummary = (result.history_summary && typeof result.history_summary === "object")
        ? result.history_summary : ({})
      root.notice = "обновлено: " + root.rows.length + " записей"
    })
  }

  // Значение сводки: свежая (summary) → сохранённая (state) → «—».
  function metric(key) {
    if (root.summary && root.summary[key] !== undefined && root.summary[key] !== null)
      return root.summary[key]
    if (root.storedSummary && root.storedSummary[key] !== undefined
        && root.storedSummary[key] !== null) return root.storedSummary[key]
    if (root.snapSummary && root.snapSummary[key] !== undefined
        && root.snapSummary[key] !== null) return root.snapSummary[key]
    return null
  }

  function numberText(key) {
    var value = root.metric(key)
    if (value === null || value === undefined || value === "") return "—"
    return String(value)
  }

  function uptimeText() {
    var value = root.metric("uptime")
    if (value === null || value === undefined || value === "") return "—"
    return String(value) + "%"
  }

  readonly property string summaryLine: {
    var window = root.windowHours()
    var parts = [
      "аптайм " + root.uptimeText(),
      "сбоев " + root.numberText("failures"),
      "смен сервера " + root.numberText("switches"),
      "лечений " + root.numberText("heals"),
      "записей " + root.numberText("checks")
    ]
    if (window !== null && window !== undefined) parts.push("окно " + String(window) + " ч")
    return parts.join(" · ")
  }

  // --- уровни -----------------------------------------------------------
  // Семантические цвета полосы: не от темы, чтобы ok и degraded не сливались.
  readonly property color okTone: "#3FB950"
  readonly property color warnTone: "#D29922"
  readonly property color badTone: "#F85149"
  readonly property color unknownTone: "#6E7681"

  function levelColor(level) {
    if (level === "ok") return root.accent
    if (level === "degraded") return root.warning
    if (level === "down") return root.urgent
    return root.muted
  }

  // Цвет сегмента полосы и легенды (явный, не из темы).
  function semanticColor(level) {
    if (level === "ok") return root.okTone
    if (level === "degraded") return root.warnTone
    if (level === "down") return root.badTone
    return root.unknownTone
  }

  function cssColor(color, alpha) {
    return "rgba(" + Math.round(color.r * 255) + ","
      + Math.round(color.g * 255) + "," + Math.round(color.b * 255) + ","
      + Number(alpha) + ")"
  }

  // Время записи: в данных поле at, ts оставлен на случай старых снимков.
  function rowTs(row) {
    if (!row) return 0
    var value = Number(row.at || row.ts || 0)
    return value > 0 ? value : 0
  }

  // Геометрия сегмента: один столбик на запись, не уже 1 px.
  function segmentBox(index, totalWidth) {
    var n = root.rows.length
    var step = totalWidth / Math.max(1, n)
    var gap = n > 1 ? Math.min(Style.space(2), Math.max(1, step * 0.3)) : 0
    var segW = n === 1 ? totalWidth : Math.max(1, step - gap)
    var x = n === 1 ? 0 : index * step + (step - segW) / 2
    x = Math.min(Math.max(0, x), Math.max(0, totalWidth - segW))
    return { x: x, width: segW }
  }

  // Наведение: x → индекс сегмента.
  function updateHover(x) {
    var n = root.rows.length
    if (n === 0 || x < 0 || graph.width <= 0) {
      root.hoverIndex = -1
      root.hoverRow = null
      return
    }
    var index = Math.floor(x / (graph.width / n))
    index = Math.max(0, Math.min(n - 1, index))
    root.hoverIndex = index
    root.hoverRow = root.rows[index]
  }

  readonly property int downCount: {
    var count = 0
    for (let i = 0; i < root.rows.length; i++)
      if (String((root.rows[i] || {}).level || "") === "down") count++
    return count
  }

  readonly property int degradedCount: {
    var count = 0
    for (let i = 0; i < root.rows.length; i++)
      if (String((root.rows[i] || {}).level || "") === "degraded") count++
    return count
  }

  // Окно сводки: summary.window_hours, затем summary.window, затем root.hours.
  function windowHours() {
    var value = root.metric("window_hours")
    if (value === null || value === undefined) value = root.metric("window")
    if (value === null || value === undefined || value === "") return root.hours
    return Number(value)
  }

  function windowSummaryText() {
    return "за " + root.windowHours() + " ч · сбоев: " + root.failureCount()
      + " · записей с замечаниями: " + root.degradedCount
  }

  // Сбои — из сводки (summary.failures), иначе по строкам ленты.
  function failureCount() {
    var value = root.metric("failures")
    if (value === null || value === undefined || value === "") return root.downCount
    return Number(value)
  }

  // Подпись сегмента под полосой: время — уровень, узел, проблемные проверки.
  function hoverCaption() {
    var row = root.hoverRow
    if (!row) return ""
    var parts = root.timeText(root.rowTs(row)) + " — "
      + root.levelLabel(String(row.level || ""))
    var node = root.rowNode(row)
    if (node !== "") parts += ", " + node
    var problems = root.failedItems(row)
    if (problems !== "") parts += ", " + problems
    return parts
  }

  readonly property real firstTs: root.rows.length > 0 ? root.rowTs(root.rows[0]) : 0
  readonly property real lastTs: root.rows.length > 0
    ? root.rowTs(root.rows[root.rows.length - 1]) : 0

  function levelLabel(level) {
    if (level === "ok") return "в порядке"
    if (level === "degraded") return "с замечаниями"
    if (level === "down") return "сбой"
    if (level === "unknown" || level === "") return "нет данных"
    return String(level)
  }

  function levelRank(level) {
    if (level === "ok") return 0
    if (level === "degraded") return 1
    if (level === "down") return 2
    return -1
  }

  function failedItems(row) {
    var items = (row && typeof row.items === "object") ? row.items : null
    if (!items) return ""
    var out = []
    for (var id in items) {
      var state = String(items[id] || "")
      if (state === "" || state === "ok") continue
      out.push(id + ": " + state)
    }
    return out.join(" · ")
  }

  function rowNode(row) {
    var node = String((row && row.node) || "").trim()
    if (node === "") return ""
    var parts = node.split(":")
    if (parts.length === 2) {
      var name = parts[1] !== "" ? parts[1] : "auto"
      return (parts[0] !== "-1" ? "#" + parts[0] + " " : "") + name
    }
    return node
  }

  function pad2(value) {
    var text = String(value)
    return text.length < 2 ? "0" + text : text
  }

  function timeText(ts) {
    var moment = Number(ts || 0)
    if (moment <= 0) return "—"
    var when = new Date(moment * 1000)
    var now = new Date()
    var sameDay = when.getFullYear() === now.getFullYear()
      && when.getMonth() === now.getMonth() && when.getDate() === now.getDate()
    var clock = root.pad2(when.getHours()) + ":" + root.pad2(when.getMinutes())
    if (sameDay) return clock
    return root.pad2(when.getDate()) + "." + root.pad2(when.getMonth() + 1) + " " + clock
  }

  readonly property var feed: {
    var list = Array.isArray(root.rows) ? root.rows.slice() : []
    list.reverse()
    return list.slice(0, root.feedLimit)
  }

  // --- кнопка -----------------------------------------------------------
  component ActionButton: Rectangle {
    id: action
    property string label: ""
    signal activated()

    implicitWidth: Math.max(Style.space(76), actionLabel.implicitWidth + Style.space(18))
    implicitHeight: Style.space(26)
    width: implicitWidth
    height: implicitHeight
    radius: Style.cornerRadius > 0 ? Style.space(7) : 0
    color: actionHover.containsMouse && action.enabled ? root.hoverFill : "transparent"
    border.width: 1
    border.color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.16)
    opacity: action.enabled ? 1 : 0.5

    Behavior on color { ColorAnimation { duration: Style.duration(120) } }

    Text {
      id: actionLabel
      anchors.centerIn: parent
      text: action.label
      textFormat: Text.PlainText
      color: root.fg
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }

    MouseArea {
      id: actionHover
      anchors.fill: parent
      enabled: action.enabled
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: action.activated()
    }
  }

  // --- разметка ---------------------------------------------------------
  Column {
    id: column
    width: parent.width
    spacing: Style.space(10)

    // --- сводка ---------------------------------------------------------
    Card {
      width: parent.width
      title: "Сводка"
      icon: "◷"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: root.summaryLine
        textFormat: Text.PlainText
        color: root.fg
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      Row {
        width: parent.width
        spacing: Style.space(10)

        ActionButton {
          label: root.busy ? "читаю…" : "Обновить"
          enabled: !root.busy
          onActivated: root.request()
        }

        Text {
          width: Math.max(0, parent.width - parent.spacing - Style.space(80))
          anchors.verticalCenter: parent.verticalCenter
          text: "history.get · " + String(root.hours) + " ч"
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          horizontalAlignment: Text.AlignRight
          elide: Text.ElideLeft
        }
      }
    }

    // --- полоса уровней -------------------------------------------------
    // Как health timeline: один столбик на запись, старые слева, новые
    // справа. Цвет столбика — сам уровень, а не «худший на участке».
    Card {
      width: parent.width
      title: "Уровень"
      icon: "⌁"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      // Легенда: цвета те же, что у сегментов полосы.
      Row {
        width: parent.width
        spacing: Style.space(12)

        Repeater {
          model: [{ level: "ok", label: root.levelLabel("ok") },
                  { level: "degraded", label: "замечания" },
                  { level: "down", label: root.levelLabel("down") }]

          delegate: Row {
            id: legendItem
            required property var modelData
            spacing: Style.space(2)

            Text {
              text: "■"
              textFormat: Text.PlainText
              color: root.semanticColor(String(legendItem.modelData.level))
              font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }

            Text {
              text: String(legendItem.modelData.label)
              textFormat: Text.PlainText
              color: root.fg
              font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }
          }
        }
      }

      Item {
        width: parent.width
        height: Style.space(28)
        visible: root.rows.length > 0

        Canvas {
          id: graph
          anchors.fill: parent
          onWidthChanged: requestPaint()

          onPaint: {
            var ctx = getContext("2d")
            ctx.reset()
            var w = width
            var h = height
            var n = root.rows.length
            if (w <= 0 || h <= 0 || n === 0) return

            var pad = Style.space(2)
            var barH = Math.max(1, h - pad * 2)

            // Дорожка под сегментами: зазоры читаются как «пусто», не как фон.
            ctx.fillStyle = root.cssColor(root.fg, 0.06)
            ctx.fillRect(0, pad, w, barH)

            for (let i = 0; i < n; i++) {
              let row = root.rows[i] || ({})
              let box = root.segmentBox(i, w)
              let alpha = i === root.hoverIndex ? 1 : 0.92
              ctx.fillStyle = root.cssColor(
                root.semanticColor(String(row.level || "")), alpha)
              ctx.fillRect(Math.round(box.x), pad,
                Math.max(1, Math.round(box.width)), barH)
            }

            // Рамка вокруг сегмента под курсором.
            if (root.hoverIndex >= 0 && root.hoverIndex < n) {
              let hoverBox = root.segmentBox(root.hoverIndex, w)
              ctx.strokeStyle = root.cssColor(root.fg, 0.85)
              ctx.lineWidth = 1
              ctx.strokeRect(Math.round(hoverBox.x) + 0.5, pad + 0.5,
                Math.max(1, Math.round(hoverBox.width) - 1), barH - 1)
            }
          }
        }

        MouseArea {
          anchors.fill: parent
          acceptedButtons: Qt.NoButton
          hoverEnabled: true
          onPositionChanged: (mouse) => root.updateHover(mouse.x)
          onExited: root.updateHover(-1)
        }
      }

      // Ось времени: слева самая старая запись, справа самая новая.
      Item {
        width: parent.width
        height: Math.max(axisStart.implicitHeight, axisEnd.implicitHeight)
        visible: root.rows.length > 0

        Text {
          id: axisStart
          anchors.left: parent.left
          text: root.timeText(root.firstTs)
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }

        Text {
          id: axisEnd
          anchors.right: parent.right
          text: root.timeText(root.lastTs)
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }
      }

      // Подпись: под курсором — запись, иначе сводка по окну.
      Text {
        width: parent.width
        visible: root.rows.length > 0
        text: root.hoverRow ? root.hoverCaption() : root.windowSummaryText()
        textFormat: Text.PlainText
        color: root.fg
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        elide: Text.ElideRight
      }

      Text {
        width: parent.width
        visible: root.rows.length === 0
        text: "истории пока нет: запись появится после первого отчёта агента"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }

    // --- лента переходов ------------------------------------------------
    Card {
      width: parent.width
      title: "Переходы"
      icon: "≡"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "новые сверху, не больше " + root.feedLimit + " записей"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      Repeater {
        model: root.feed

        delegate: Item {
          id: rowItem
          required property var modelData
          width: parent.width
          height: Math.max(rowText.implicitHeight, rowMeta.implicitHeight, Style.space(18))

          readonly property string level: String(rowItem.modelData.level || "unknown")
          readonly property string problems: root.failedItems(rowItem.modelData)

          Rectangle {
            id: dot
            width: Style.space(7)
            height: width
            radius: width / 2
            color: root.levelColor(rowItem.level)
            anchors.left: parent.left
            anchors.verticalCenter: parent.verticalCenter
          }

          Text {
            id: rowText
            anchors.left: dot.right
            anchors.leftMargin: Style.space(8)
            anchors.right: rowMeta.left
            anchors.rightMargin: Style.space(8)
            anchors.verticalCenter: parent.verticalCenter
            text: root.timeText(rowItem.modelData.at) + " · "
              + root.levelLabel(rowItem.level)
              + (String(rowItem.modelData.vpn || "") !== ""
                 ? " · vpn " + String(rowItem.modelData.vpn) : "")
              + (root.rowNode(rowItem.modelData) !== ""
                 ? " · " + root.rowNode(rowItem.modelData) : "")
              + (rowItem.problems !== "" ? " · " + rowItem.problems : "")
            textFormat: Text.PlainText
            color: root.fg
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            elide: Text.ElideRight
          }

          Text {
            id: rowMeta
            anchors.right: parent.right
            anchors.verticalCenter: parent.verticalCenter
            text: String(rowItem.modelData.verdict || "")
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
        }
      }

      Text {
        width: parent.width
        visible: root.feed.length === 0
        text: "переходов нет"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
      }
    }

    Text {
      width: parent.width
      visible: root.errorText !== ""
      text: root.errorText
      textFormat: Text.PlainText
      color: root.urgent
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
}

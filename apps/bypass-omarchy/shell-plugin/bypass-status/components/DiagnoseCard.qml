// Самостоятельная карточка «Диагностика» (Ф6b, план G3).
//
// Почему не внутри Card: Card — это Item, чей implicitHeight считается по
// Column, в который чужие Item'ы кладутся без меры. DiagnoseCard раньше
// схлопывался до одной строки. Здесь своя поверхность (фон + рамка), свой
// заголовок и Column, поэтому карточка меряет себя сама и кладётся в
// разметку напрямую.
//
// Данные: diagnose.items[] — {id, severity: error|warn|info, title, detail,
// fix_action, fix_label, facts}. Все тексты берутся из пункта как есть:
// диагноз ставит core/diagnose.py, карточка только рисует и отдаёт кнопку.
//
// severity → цвет: error — urgent, warn — warning, info — muted (план 6.3).
// Кнопка есть только при непустом fix_action: жмём — Backend.invoke(action),
// агент сам решает, что делать. preview: true — кнопка не зовёт агента,
// только пишет демо-строку и сигнал fixRequested.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Rectangle {
  id: root

  property var diagnose: ({})
  // Демо: не звать Backend, действия только логировать.
  property bool preview: false

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color urgent: Commons.Color.urgent
  property color muted: Commons.Color.muted

  // Наружу: какой fix_action нажали (демо и будущие подтверждения).
  signal fixRequested(string action)

  // Что сейчас выполняется и чем это кончилось.
  property string busyAction: ""
  property string notice: ""
  property string failText: ""

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color cardFill: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.05)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)
  readonly property var items: {
    var source = root.diagnose ? root.diagnose.items : null
    return Array.isArray(source) ? source : []
  }
  readonly property string level: String((root.diagnose && root.diagnose.level) || "unknown")

  readonly property string levelText: {
    if (root.level === "down" || root.level === "error") return "требует внимания"
    if (root.level === "degraded" || root.level === "warn") return "есть замечания"
    return ""
  }

  // Отступ содержимого и запас под заголовок.
  readonly property real pad: Style.space(12)

  implicitWidth: Style.space(280)
  implicitHeight: content.implicitHeight + root.pad * 2

  radius: Style.cornerRadius > 0 ? Style.space(12) : 0
  color: root.cardFill
  border.width: 1
  border.color: root.level === "down" || root.level === "error"
    ? Qt.rgba(root.urgent.r, root.urgent.g, root.urgent.b, 0.45)
    : root.hairline

  function severityColor(severity) {
    if (severity === "error") return root.urgent
    if (severity === "warn" || severity === "warning") return root.warning
    return root.muted
  }

  function severityGlyph(severity) {
    if (severity === "error") return "✕"
    if (severity === "warn" || severity === "warning") return "!"
    return "·"
  }

  function factsText(item) {
    var facts = (item && Array.isArray(item.facts)) ? item.facts : []
    var shown = []
    for (var i = 0; i < facts.length && i < 3; i++) {
      var text = String(facts[i] || "").trim()
      if (text !== "") shown.push(text)
    }
    return shown.join(" · ")
  }

  function activate(item) {
    if (!item) return
    var action = String(item.fix_action || "")
    if (action === "" || root.busyAction !== "") return
    var label = String(item.fix_label || action)
    root.failText = ""
    root.notice = ""
    if (root.preview) {
      root.notice = "демо: «" + label + "» не отправлено"
      root.fixRequested(action)
      return
    }
    root.busyAction = action
    Backend.invoke(action, {}, function(result, error) {
      root.busyAction = ""
      if (error) {
        root.failText = error
        return
      }
      if (result && result.ok === false) {
        root.failText = String(result.error || "действие не выполнено")
        return
      }
      root.notice = "выполнено: " + label
    })
  }

  Column {
    id: content
    anchors.left: parent.left
    anchors.right: parent.right
    anchors.top: parent.top
    anchors.margins: root.pad
    spacing: Style.space(8)

    // Заголовок карточки: глиф, название, уровень.
    Row {
      id: head
      width: parent.width
      spacing: Style.space(8)

      Text {
        id: headGlyph
        text: "⚑"
        textFormat: Text.PlainText
        color: root.accent
        font.family: root.fontFamily
        font.pixelSize: Style.font.iconLarge
        anchors.verticalCenter: parent.verticalCenter
      }

      Text {
        id: headTitle
        width: Math.max(0, head.width - headGlyph.implicitWidth - headLevel.implicitWidth
                          - head.spacing * 2)
        text: "Диагностика"
        textFormat: Text.PlainText
        color: root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.title
        font.bold: true
        elide: Text.ElideRight
        anchors.verticalCenter: parent.verticalCenter
      }

      Text {
        id: headLevel
        text: root.levelText
        textFormat: Text.PlainText
        color: root.muted
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        anchors.verticalCenter: parent.verticalCenter
      }
    }

    Repeater {
      model: root.items

      delegate: Column {
        id: entry
        required property var modelData
        width: content.width
        spacing: Style.space(3)

        readonly property string severity: String(entry.modelData.severity || "info")
        readonly property string action: String(entry.modelData.fix_action || "")
        readonly property string fixLabel: String(entry.modelData.fix_label || "")
        readonly property string facts: root.factsText(entry.modelData)
        readonly property bool busy: root.busyAction === entry.action && entry.action !== ""

        Row {
          id: entryHead
          width: parent.width
          spacing: Style.space(6)

          Text {
            id: entryGlyph
            text: root.severityGlyph(entry.severity)
            textFormat: Text.PlainText
            color: root.severityColor(entry.severity)
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            font.bold: true
            anchors.verticalCenter: parent.verticalCenter
          }

          Text {
            id: entryTitle
            width: Math.max(0, entryHead.width - entryGlyph.implicitWidth
                              - entryHead.spacing * 2
                              - (entryButton.visible ? entryButton.width + entryHead.spacing : 0))
            text: String(entry.modelData.title || entry.modelData.id || "")
            textFormat: Text.PlainText
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            wrapMode: Text.WordWrap
            maximumLineCount: 2
            elide: Text.ElideRight
            anchors.verticalCenter: parent.verticalCenter
          }

          Rectangle {
            id: entryButton
            visible: entry.action !== "" && entry.fixLabel !== ""
            anchors.verticalCenter: parent.verticalCenter
            width: entryButtonLabel.implicitWidth + Style.space(16)
            height: Style.space(22)
            radius: Style.cornerRadius > 0 ? Style.space(6) : 0
            color: entryHover.containsMouse && !entry.busy
              ? Style.hoverFillFor(root.foreground, root.accent) : "transparent"
            border.width: 1
            border.color: Qt.rgba(root.foreground.r, root.foreground.g,
                                  root.foreground.b, 0.18)
            opacity: entry.busy ? 0.6 : 1

            Text {
              id: entryButtonLabel
              anchors.centerIn: parent
              text: entry.busy ? "работаю…" : entry.fixLabel
              textFormat: Text.PlainText
              color: root.accent
              font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }

            MouseArea {
              id: entryHover
              anchors.fill: parent
              enabled: !entry.busy && root.busyAction === ""
              hoverEnabled: true
              cursorShape: Qt.PointingHandCursor
              onClicked: root.activate(entry.modelData)
            }
          }
        }

        Text {
          width: parent.width
          visible: text !== ""
          text: String(entry.modelData.detail || "")
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          wrapMode: Text.WordWrap
        }

        Text {
          width: parent.width
          visible: entry.facts !== ""
          text: entry.facts
          textFormat: Text.PlainText
          color: root.muted
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          wrapMode: Text.WordWrap
        }
      }
    }

    Text {
      width: parent.width
      visible: root.failText !== ""
      text: root.failText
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

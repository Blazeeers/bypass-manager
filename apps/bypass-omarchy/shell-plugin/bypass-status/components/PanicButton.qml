// «Отключить всё» — компактная красная кнопка на Главной (Ф7b, п.31).
//
// Раньше это была большая карточка с пошаговым списком. Теперь на Главной
// одна кнопка danger-стиля: первый клик спрашивает подтверждение, второй
// зовёт `panic.disable_all`. Ответ агента показывается одной сводкой
// (done / skipped / failed) с причинами пропусков: шаг zapret честно
// приходит skipped, если polkit не дал прав, и панель не выдаёт это за успех.
//
// previewModel — демо: готовый отчёт подставляется, Backend не зовётся.
// Своих таймеров и повторов здесь нет.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  // Демо: готовый ответ panic.disable_all.
  property var previewModel: null
  property color foreground: Commons.Color.foreground
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  property bool confirming: false
  property bool busy: false
  property var report: null
  property string errorText: ""

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property string fontFamily: Style.font.family
  readonly property color urgent: Commons.Color.urgent

  implicitHeight: column.implicitHeight
  implicitWidth: Style.space(200)

  function ask() {
    if (root.busy) return
    root.confirming = true
    root.errorText = ""
  }

  function cancel() {
    if (root.busy) return
    root.confirming = false
  }

  function run() {
    if (root.busy) return
    if (root.preview) {
      root.confirming = false
      root.report = root.previewModel
      return
    }
    root.busy = true
    root.errorText = ""
    Backend.invoke("panic.disable_all", {}, function(result, error) {
      root.busy = false
      root.confirming = false
      if (error) {
        root.errorText = error
        return
      }
      if (!result || typeof result !== "object") {
        root.errorText = "пустой ответ агента"
        return
      }
      root.report = result
      if (result.ok === false) root.errorText = String(result.error || "отключить не удалось")
    })
  }

  readonly property var steps: (root.report && Array.isArray(root.report.steps))
    ? root.report.steps : []

  function countSteps(result) {
    var count = 0
    for (var i = 0; i < root.steps.length; i++) {
      if (String(root.steps[i].result || "") === result) count += 1
    }
    return count
  }

  readonly property string summary: {
    if (root.steps.length === 0) return ""
    var done = root.countSteps("done")
    var skipped = root.countSteps("skipped")
    var failed = root.countSteps("failed")
    var text = "выполнено: " + done
    if (skipped > 0) text += " · пропущено: " + skipped
    if (failed > 0) text += " · ошибок: " + failed
    return text
  }

  readonly property string skippedText: {
    var notes = []
    for (var i = 0; i < root.steps.length; i++) {
      var step = root.steps[i]
      if (String(step.result || "") === "done") continue
      var reason = String(step.reason || "")
      notes.push(String(step.name || "шаг") + ": " + (reason !== "" ? reason : step.result))
    }
    return notes.join("\n")
  }

  Column {
    id: column
    width: parent.width
    spacing: Style.space(6)

    Rectangle {
      id: dangerButton
      visible: !root.confirming
      width: parent.width
      height: Style.space(32)
      radius: Style.cornerRadius > 0 ? Style.space(8) : 0
      color: Qt.rgba(root.urgent.r, root.urgent.g, root.urgent.b,
                     dangerHover.containsMouse && !root.busy ? 0.22 : 0.14)
      border.width: 1
      border.color: Qt.rgba(root.urgent.r, root.urgent.g, root.urgent.b, 0.7)
      opacity: root.busy ? 0.6 : 1

      Behavior on color { ColorAnimation { duration: Style.duration(120) } }

      Text {
        anchors.centerIn: parent
        text: root.busy ? "отключаю…" : "⏻  Отключить всё"
        textFormat: Text.PlainText
        color: root.urgent
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        font.bold: true
      }

      MouseArea {
        id: dangerHover
        anchors.fill: parent
        enabled: !root.busy
        hoverEnabled: true
        cursorShape: Qt.PointingHandCursor
        onClicked: root.ask()
      }
    }

    Row {
      id: confirmRow
      visible: root.confirming
      width: parent.width
      spacing: Style.space(8)

      Text {
        id: confirmLabel
        text: "Отключить VPN, мост и обходы?"
        textFormat: Text.PlainText
        color: root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        anchors.verticalCenter: parent.verticalCenter
      }

      Rectangle {
        width: yesLabel.implicitWidth + Style.space(16)
        height: Style.space(26)
        radius: Style.cornerRadius > 0 ? Style.space(7) : 0
        color: Qt.rgba(root.urgent.r, root.urgent.g, root.urgent.b, 0.9)
        anchors.verticalCenter: parent.verticalCenter

        Text {
          id: yesLabel
          anchors.centerIn: parent
          text: "Да"
          textFormat: Text.PlainText
          color: Commons.Color.background
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          font.bold: true
        }

        MouseArea {
          anchors.fill: parent
          cursorShape: Qt.PointingHandCursor
          onClicked: root.run()
        }
      }

      Rectangle {
        width: noLabel.implicitWidth + Style.space(16)
        height: Style.space(26)
        radius: Style.cornerRadius > 0 ? Style.space(7) : 0
        color: "transparent"
        border.width: 1
        border.color: Qt.rgba(root.foreground.r, root.foreground.g,
                              root.foreground.b, 0.2)
        anchors.verticalCenter: parent.verticalCenter

        Text {
          id: noLabel
          anchors.centerIn: parent
          text: "Отмена"
          textFormat: Text.PlainText
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }

        MouseArea {
          anchors.fill: parent
          cursorShape: Qt.PointingHandCursor
          onClicked: root.cancel()
        }
      }
    }

    Text {
      width: parent.width
      visible: root.summary !== ""
      text: "Отключено · " + root.summary
      textFormat: Text.PlainText
      color: root.muted
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Text {
      width: parent.width
      visible: root.skippedText !== ""
      text: root.skippedText
      textFormat: Text.PlainText
      color: root.warning
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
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
  }
}

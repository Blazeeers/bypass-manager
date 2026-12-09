// Шапка панели: заголовок, строка состояния и кнопка обновлений.
//
// Подзаголовок считается из Backend.snapshot на месте: никаких таймеров,
// ничего не опрашивается. «N мин назад» обновится со следующим снапшотом —
// агент шлёт state по rev, так что этого достаточно.
//
// Настройки живут отдельной вкладкой, поэтому шестерёнки здесь нет: справа
// кнопка «проверить и обновить» — сначала проверка, и только если она нашла
// обновления, установка. Клик по кнопке и есть согласие; итог на несколько
// секунд занимает место подзаголовка, панель установку не ждёт.
import QtQuick
import qs.Commons
import qs.Commons as Commons
import qs.Ui

Item {
  id: root

  property var snapshot: ({})

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color urgent: Commons.Color.urgent

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hoverFill: Style.hoverFillFor(root.foreground, root.accent)

  readonly property var iconState: (root.snapshot && root.snapshot.icon
    && typeof root.snapshot.icon === "object") ? root.snapshot.icon : ({})
  readonly property var vpnState: (root.snapshot && root.snapshot.vpn
    && typeof root.snapshot.vpn === "object") ? root.snapshot.vpn : ({})
  readonly property var healthState: (root.snapshot && root.snapshot.health
    && typeof root.snapshot.health === "object") ? root.snapshot.health : ({})
  //: Быстрый (5 с) локальный probe. Только отображение: ни RPC, ни действий.
  readonly property var livenessState: (root.snapshot && root.snapshot.liveness
    && typeof root.snapshot.liveness === "object") ? root.snapshot.liveness : ({})

  readonly property var updates: (root.snapshot && root.snapshot.updates
    && typeof root.snapshot.updates === "object") ? root.snapshot.updates : ({})
  readonly property int outdatedCount: (root.updates.outdated
    && typeof root.updates.outdated.length === "number")
    ? root.updates.outdated.length : 0

  //: Идёт проверка или установка обновлений (панель ответа не ждёт — спиннер).
  property bool updating: false
  //: Короткий итог запуска; несколько секунд заменяет подзаголовок.
  property string updateNote: ""

  readonly property bool hasAgent: root.snapshot !== null
    && root.snapshot !== undefined && Number(root.snapshot.rev || 0) > 0
  readonly property string level: String(root.iconState.level || "unknown")
  readonly property bool busy: root.iconState.busy === true

  readonly property string vpnText: {
    var state = String(root.vpnState.state || "")
    if (state === "on") return "VPN включён"
    if (state === "connecting" || state === "stopping") return "VPN переключается"
    if (state === "degraded") return "VPN работает с проблемами"
    if (root.vpnState.installed === false) return "VPN не установлен"
    if (state === "off" || state === "") return "VPN выключен"
    return "VPN: " + state
  }

  readonly property string healthText: {
    if (!root.hasAgent) return "нет связи с агентом"
    var checked = Number(root.healthState.checked || 0)
    if (checked <= 0) return "проверок ещё не было"
    if (root.healthState.stale === true) return "проверка устарела"
    var minutes = Math.floor((Date.now() / 1000 - checked) / 60)
    if (minutes <= 0) return "проверено только что"
    if (minutes < 60) return "проверено " + minutes + " мин назад"
    return "проверено " + Math.floor(minutes / 60) + " ч назад"
  }

  readonly property string livenessText: {
    if (!root.hasAgent) return ""
    var live = root.livenessState
    var vpn = String(live.vpn || "")
    if (vpn === "dead" && live.vpn_confident === true) {
      var recovery = (live.recovery && typeof live.recovery === "object")
        ? live.recovery : ({})
      var state = String(recovery.state || "")
      var note = String(recovery.note || "")
      if (state === "observe") return "локально: VPN не отвечает (только наблюдение)"
      if (state === "no_session") return "локально: VPN не отвечает (нет сессии — только наблюдение)"
      if ((state === "read-only" || state === "needs_privileges"
           || state === "blocked") && note !== "")
        return "локально: VPN не отвечает · " + note
      return "локально: VPN не отвечает"
    }
    if (String(live.zapret || "") === "failed") return "zapret: сбой (не выключение)"
    return ""
  }

  readonly property string subtitle: {
    if (!root.hasAgent) return "нет связи с агентом"
    var base = root.vpnText + " · " + root.healthText
    return root.livenessText !== "" ? base + " · " + root.livenessText : base
  }

  //: Первая содержательная строка: у errors/messages бывает и массив, и
  //: словарь, и просто строка — панель показывает только эту строку.
  function _firstLine(value) {
    if (Array.isArray(value)) {
      for (let i = 0; i < value.length; i++) {
        const text = String(value[i] || "").trim()
        if (text !== "") return text.split("\n")[0]
      }
      return ""
    }
    if (value && typeof value === "object") {
      for (const key in value) {
        const text = String(value[key] || "").trim()
        if (text !== "") return text.split("\n")[0]
      }
      return ""
    }
    return String(value || "").trim().split("\n")[0]
  }

  function _hasUpdates(result) {
    const outdated = (result && result.outdated
      && typeof result.outdated.length === "number") ? result.outdated : []
    const program = (result && result.program
      && typeof result.program === "object") ? result.program : ({})
    return outdated.length > 0 || program.outdated === true
  }

  function _updateNoteFor(result, error) {
    if (error) return "не удалось обновить: " + String(error)
    if (!result || typeof result !== "object") return "не удалось обновить"
    if (result.busy === true) return "обновление уже идёт"
    // deferred значит «нужен пароль в терминале» и приходит вместе с ok=false:
    // проверяем раньше общего отказа, иначе подсказка потеряется.
    if (result.deferred === true) return "установщик открыт в терминале — введи пароль"
    if (result.ok === false) {
      const reason = root._firstLine(result.errors) || root._firstLine(result.messages)
      return reason !== "" ? "не удалось обновить: " + reason : "не удалось обновить"
    }
    const done = root._firstLine(result.messages)
    return done !== "" ? done : "обновления установлены"
  }

  function runAutoUpdate() {
    if (root.updating) return
    root.updating = true
    root.updateNote = ""
    // ↻ = «проверить и обновить». Установка — только когда проверка нашла
    // обновления: клик по кнопке и есть явное согласие, но без найденных
    // обновлений код и оболочка не трогаются.
    Backend.invoke("updates.check", { force: true }, function(result, error) {
      if (error || !result || typeof result !== "object") {
        root.updating = false
        root.updateNote = "не удалось проверить обновления"
        noteTimer.restart()
        return
      }
      if (String(result.error || "") !== "") {
        root.updating = false
        root.updateNote = "нет ответа GitHub"
        noteTimer.restart()
        return
      }
      if (!root._hasUpdates(result)) {
        root.updating = false
        root.updateNote = "обновлений нет"
        noteTimer.restart()
        return
      }
      root.updateNote = "ставим обновления…"
      noteTimer.restart()
      Backend.invoke("updates.update_all", {}, function(report, updateError) {
        root.updating = false
        root.updateNote = root._updateNoteFor(report, updateError)
        noteTimer.restart()
      })
    })
  }

  implicitHeight: Math.max(labels.implicitHeight, updateButton.height,
                           levelIcon.implicitHeight)

  // Итог запуска показываем вместо подзаголовка: высота шапки не меняется.
  Timer {
    id: noteTimer
    interval: 5000
    onTriggered: root.updateNote = ""
  }

  StatusIcon {
    id: levelIcon
    anchors.left: parent.left
    anchors.verticalCenter: parent.verticalCenter
    level: root.level
    busy: root.busy
    size: Style.space(24)
    foreground: root.foreground
    accent: root.accent
    urgent: root.urgent
    cutout: Commons.Color.background
  }

  Column {
    id: labels
    anchors.left: levelIcon.right
    anchors.leftMargin: Style.space(10)
    anchors.right: updateButton.left
    anchors.rightMargin: Style.space(8)
    anchors.verticalCenter: parent.verticalCenter
    spacing: Style.space(2)

    Text {
      width: parent.width
      text: "Обходы"
      textFormat: Text.PlainText
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.heading
      font.bold: true
      elide: Text.ElideRight
    }

    Text {
      width: parent.width
      text: root.updateNote !== "" ? root.updateNote : root.subtitle
      textFormat: Text.PlainText
      color: root.updateNote !== "" ? root.accent : root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      elide: Text.ElideRight
    }
  }

  Rectangle {
    id: updateButton
    anchors.right: parent.right
    anchors.verticalCenter: parent.verticalCenter
    width: Style.space(28)
    height: width
    radius: Style.cornerRadius > 0 ? Style.space(8) : 0
    color: updateHover.containsMouse ? root.hoverFill : "transparent"
    Behavior on color { ColorAnimation { duration: Style.duration(120) } }

    Text {
      id: updateIcon
      anchors.centerIn: parent
      text: "↻"
      textFormat: Text.PlainText
      color: (root.updating || root.outdatedCount > 0) ? root.accent : root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.iconLarge

      RotationAnimation on rotation {
        running: root.updating
        from: 0
        to: 360
        duration: 900
        loops: Animation.Infinite
        onStopped: updateIcon.rotation = 0
      }
    }

    MouseArea {
      id: updateHover
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: root.runAutoUpdate()
    }

    PanelToolTip {
      visible: updateHover.containsMouse
      text: root.updating ? "Проверяю и обновляю…" : "Проверить и обновить"
      fontFamily: root.fontFamily
    }
  }
}

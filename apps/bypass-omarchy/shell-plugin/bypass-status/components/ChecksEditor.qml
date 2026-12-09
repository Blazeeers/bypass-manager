// Редактор своих проверок (Ф6b, план п.15/6.3): https и tcp-цели.
//
// Источник — settings.health_checks[] через checks.list; лимит 10 проверок
// держит сервер (checks.validate_checks), здесь он только показывается, а
// ошибка сервера («проверок больше 10») выводится как есть.
//
// Сеть — только по кнопке: checks.run зовётся из «проверить», никогда при
// открытии. Результаты: {id, state, detail, ms} → строка «state · мс».
// preview: true — список меняется локально, проверка возвращает демо-ответ и
// сети не касается.
import QtQuick
import QtQuick.Controls
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  // { checks: [...] } — демо вместо checks.list.
  property var previewModel: null

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color urgent: Commons.Color.urgent
  property color muted: Commons.Color.muted

  property var checks: []
  // id → {state, detail, ms}; живёт до следующей проверки.
  property var results: ({})
  property string notice: ""
  property string errorText: ""
  // id проверки в полёте; "*" — «проверить все».
  property string busyId: ""
  property bool addBusy: false

  // --- форма добавления ------------------------------------------------
  property string formKind: "https"
  property string formId: ""
  property string formName: ""
  property string formTarget: ""
  property string formStatus: ""
  property string formSubstring: ""
  property string formRoute: "auto"
  property bool formImportant: false

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property int limit: 10
  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)
  readonly property color hoverFill: Style.hoverFillFor(root.foreground, root.accent)
  readonly property bool busy: root.busyId !== "" || root.addBusy

  readonly property var kindModel: [
    { value: "https", label: "https" },
    { value: "tcp", label: "tcp" }
  ]
  readonly property var routeModel: [
    { value: "auto", label: "авто" },
    { value: "proxy", label: "прокси" },
    { value: "direct", label: "напрямую" }
  ]

  implicitHeight: column.implicitHeight
  implicitWidth: Style.space(280)

  Component.onCompleted: root.load()

  Connections {
    target: Backend

    function onConnectedChanged() {
      if (Backend.connected && !root.preview && root.checks.length === 0) root.load()
    }
  }

  // --- данные -----------------------------------------------------------
  function load() {
    root.errorText = ""
    if (root.preview) {
      var source = root.previewModel
      root.checks = Array.isArray(source.checks) ? source.checks : []
      console.log("ChecksEditor preview: checks=" + root.checks.length
        + " limit=" + root.limit)
      return
    }
    Backend.invoke("checks.list", {}, function(result, error) {
      if (error) {
        root.errorText = error
        return
      }
      if (result && result.ok === false) {
        root.errorText = String(result.error || "проверки не получены")
        return
      }
      if (!result || typeof result !== "object") return
      root.checks = Array.isArray(result.checks) ? result.checks : []
    })
  }

  function clearForm() {
    root.formId = ""
    root.formName = ""
    root.formTarget = ""
    root.formStatus = ""
    root.formSubstring = ""
  }

  function hasCheck(id) {
    for (var i = 0; i < root.checks.length; i++) {
      if (String(root.checks[i].id || "") === id) return true
    }
    return false
  }

  function addCheck() {
    if (root.busy) return
    root.errorText = ""
    root.notice = ""
    var id = root.formId.trim()
    var target = root.formTarget.trim()
    if (id === "") {
      root.errorText = "у проверки должен быть id"
      return
    }
    if (target === "") {
      root.errorText = "укажите адрес: URL для https или host:port для tcp"
      return
    }
    if (root.hasCheck(id)) {
      root.errorText = "проверка с id «" + id + "» уже есть"
      return
    }
    if (root.checks.length >= root.limit) {
      root.errorText = "проверок больше " + root.limit + " — лимит сервера"
      return
    }
    var payload = {
      id: id,
      name: root.formName.trim() !== "" ? root.formName.trim() : id,
      kind: root.formKind,
      target: target,
      route: root.formRoute,
      important: root.formImportant === true
    }
    if (root.formKind === "https") {
      var status = root.formStatus.trim()
      if (status !== "") {
        var code = Number(status)
        if (!isFinite(code) || Math.floor(code) !== code) {
          root.errorText = "ожидаемый код — целое число"
          return
        }
        payload.expect_status = code
      }
      var substring = root.formSubstring.trim()
      if (substring !== "") payload.expect_substring = substring
    }

    if (root.preview) {
      var list = root.checks.slice()
      list.push(payload)
      root.checks = list
      root.notice = "демо: «" + payload.name + "» добавлена"
      root.clearForm()
      return
    }
    root.addBusy = true
    Backend.invoke("checks.add", { check: payload }, function(result, error) {
      root.addBusy = false
      if (error) {
        root.errorText = error
        return
      }
      if (result && result.ok === false) {
        root.errorText = String(result.error || "проверка не добавлена")
        return
      }
      root.checks = (result && Array.isArray(result.checks)) ? result.checks : root.checks
      root.notice = "проверка «" + payload.name + "» добавлена"
      root.clearForm()
    })
  }

  function deleteCheck(id) {
    if (root.busy || id === "") return
    root.errorText = ""
    root.notice = ""
    if (root.preview) {
      var kept = []
      for (var i = 0; i < root.checks.length; i++) {
        if (String(root.checks[i].id || "") !== id) kept.push(root.checks[i])
      }
      root.checks = kept
      root.notice = "демо: «" + id + "» удалена"
      return
    }
    Backend.invoke("checks.delete", { id: id }, function(result, error) {
      if (error) {
        root.errorText = error
        return
      }
      if (result && result.ok === false) {
        root.errorText = String(result.error || "проверка не удалена")
        return
      }
      root.checks = (result && Array.isArray(result.checks)) ? result.checks : root.checks
      root.notice = "проверка «" + id + "» удалена"
    })
  }

  // ids === null — проверить все.
  function runChecks(ids) {
    if (root.busy) return
    root.errorText = ""
    root.notice = ""
    var wanted = []
    if (ids === null || ids === undefined) {
      for (var i = 0; i < root.checks.length; i++) {
        var known = String(root.checks[i].id || "")
        if (known !== "") wanted.push(known)
      }
    } else {
      wanted = ids
    }
    if (wanted.length === 0) {
      root.notice = "проверок нет — сначала добавьте"
      return
    }

    if (root.preview) {
      var map = {}
      for (var j = 0; j < wanted.length; j++) {
        map[String(wanted[j])] = { state: "ok", detail: "демо, без сети", ms: 12 }
      }
      root.results = map
      root.notice = "демо: проверка не выполнялась (сети нет)"
      return
    }

    root.busyId = ids === null || ids === undefined ? "*" : String(wanted[0])
    Backend.invoke("checks.run", { ids: wanted }, function(result, error) {
      root.busyId = ""
      if (error) {
        root.errorText = error
        return
      }
      if (result && result.ok === false) {
        root.errorText = String(result.error || "проверка не выполнена")
        return
      }
      var list = (result && Array.isArray(result.results)) ? result.results : []
      var next = {}
      for (var k = 0; k < list.length; k++) {
        var item = list[k] || ({})
        next[String(item.id || "")] = item
      }
      root.results = next
      root.notice = "проверено: " + list.length
        + (result && result.level ? " · уровень " + String(result.level) : "")
    })
  }

  function resultFor(id) {
    var value = root.results[String(id)]
    return (value && typeof value === "object") ? value : null
  }

  function resultText(id) {
    var item = root.resultFor(id)
    if (item === null) return ""
    var state = String(item.state || "")
    var label = state === "bad" ? "сбой" : (state === "warn" ? "замечание" : state)
    var text = label
    if (item.ms !== undefined && item.ms !== null) text += " · " + String(item.ms) + " мс"
    return text
  }

  function resultColor(id) {
    var item = root.resultFor(id)
    if (item === null) return root.dim
    var state = String(item.state || "")
    if (state === "ok") return root.accent
    if (state === "bad" || state === "error") return root.urgent
    if (state === "warn") return root.warning
    return root.muted
  }

  function checkTitle(item) {
    var name = String(item.name || "").trim()
    return name !== "" ? name : String(item.id || "проверка")
  }

  function routeLabel(item) {
    var route = String(item.route || "auto")
    if (route === "proxy") return "прокси"
    if (route === "direct") return "напрямую"
    return "авто"
  }

  // --- кнопка -----------------------------------------------------------
  component ActionButton: Rectangle {
    id: action
    property string label: ""
    property bool primary: false
    signal activated()

    implicitWidth: Math.max(Style.space(64), actionLabel.implicitWidth + Style.space(16))
    implicitHeight: Style.space(24)
    width: implicitWidth
    height: implicitHeight
    radius: Style.cornerRadius > 0 ? Style.space(6) : 0
    color: action.primary
      ? Style.selectedFillFor(root.foreground, root.accent)
      : (actionHover.containsMouse && action.enabled ? root.hoverFill : "transparent")
    border.width: action.primary ? 0 : 1
    border.color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.16)
    opacity: action.enabled ? 1 : 0.5

    Behavior on color { ColorAnimation { duration: Style.duration(120) } }

    Text {
      id: actionLabel
      anchors.centerIn: parent
      text: action.label
      textFormat: Text.PlainText
      color: action.primary ? root.accent : root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      font.bold: action.primary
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
    spacing: Style.space(8)

    Text {
      width: parent.width
      text: root.checks.length + " из " + root.limit
        + " · проверки выполняются только по кнопке"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    // --- список -------------------------------------------------------
    Repeater {
      model: root.checks

      delegate: Item {
        id: rowItem
        required property var modelData
        width: column.width
        height: Math.max(rowMain.implicitHeight, Style.space(22))
        readonly property string checkId: String(rowItem.modelData.id || "")
        readonly property bool rowBusy: root.busyId === rowItem.checkId
          || root.busyId === "*"

        Column {
          id: rowMain
          anchors.left: parent.left
          anchors.right: rowButtons.left
          anchors.rightMargin: Style.space(8)
          anchors.verticalCenter: parent.verticalCenter
          spacing: Style.space(1)

          Text {
            width: parent.width
            text: root.checkTitle(rowItem.modelData)
            textFormat: Text.PlainText
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            elide: Text.ElideRight
          }

          Text {
            id: routeText
            width: parent.width
            text: String(rowItem.modelData.kind || "https") + " · "
              + String(rowItem.modelData.target || "") + " · " + root.routeLabel(rowItem.modelData)
              + (rowItem.modelData.important === true ? " · важная" : "")
              + (rowItem.modelData.expect_status !== undefined
                 && rowItem.modelData.expect_status !== null
                 ? " · код " + String(rowItem.modelData.expect_status) : "")
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            elide: Text.ElideRight
          }

          Text {
            width: parent.width
            text: root.resultText(rowItem.checkId)
            visible: text !== ""
            textFormat: Text.PlainText
            color: root.resultColor(rowItem.checkId)
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            elide: Text.ElideRight
          }
        }

        Row {
          id: rowButtons
          anchors.right: parent.right
          anchors.verticalCenter: parent.verticalCenter
          spacing: Style.space(4)

          ActionButton {
            label: rowItem.rowBusy ? "…" : "▶"
            enabled: !root.busy
            onActivated: root.runChecks([rowItem.checkId])
          }

          ActionButton {
            label: "✕"
            enabled: !root.busy
            onActivated: root.deleteCheck(rowItem.checkId)
          }
        }
      }
    }

    Text {
      width: parent.width
      visible: root.checks.length === 0
      text: "своих проверок нет: добавьте https-адрес или tcp host:port"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Row {
      spacing: Style.space(8)

      ActionButton {
        label: root.busyId === "*" ? "проверяю…" : "Проверить все"
        enabled: !root.busy && root.checks.length > 0
        onActivated: root.runChecks(null)
      }
    }

    // --- добавление ---------------------------------------------------
    Text {
      width: parent.width
      text: "Добавить проверку"
      textFormat: Text.PlainText
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      font.bold: true
    }

    Segmented {
      width: Style.space(160)
      model: root.kindModel
      value: root.formKind
      foreground: root.foreground
      accent: root.accent
      onSelected: function(picked) {
        root.formKind = String(picked)
        root.errorText = ""
      }
    }

    TextField {
      id: idField
      width: parent.width
      text: root.formId
      placeholderText: "id (латиницей, без пробелов)"
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      selectByMouse: true
      background: Rectangle {
        color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.06)
        border.width: 1
        border.color: idField.activeFocus
          ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
        radius: Style.cornerRadius > 0 ? Style.space(6) : 0
      }
      onTextEdited: root.formId = idField.text
    }

    TextField {
      id: nameField
      width: parent.width
      text: root.formName
      placeholderText: "подпись для панели (необязательно)"
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      selectByMouse: true
      background: Rectangle {
        color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.06)
        border.width: 1
        border.color: nameField.activeFocus
          ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
        radius: Style.cornerRadius > 0 ? Style.space(6) : 0
      }
      onTextEdited: root.formName = nameField.text
    }

    TextField {
      id: targetField
      width: parent.width
      text: root.formTarget
      placeholderText: root.formKind === "https"
        ? "https://example.com/health" : "example.com:443"
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      selectByMouse: true
      background: Rectangle {
        color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.06)
        border.width: 1
        border.color: targetField.activeFocus
          ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
        radius: Style.cornerRadius > 0 ? Style.space(6) : 0
      }
      onTextEdited: root.formTarget = targetField.text
    }

    TextField {
      id: statusField
      width: parent.width
      visible: root.formKind === "https"
      text: root.formStatus
      placeholderText: "ожидаемый код (пусто — любой 2xx/3xx)"
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      selectByMouse: true
      background: Rectangle {
        color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.06)
        border.width: 1
        border.color: statusField.activeFocus
          ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
        radius: Style.cornerRadius > 0 ? Style.space(6) : 0
      }
      onTextEdited: root.formStatus = statusField.text
    }

    TextField {
      id: substringField
      width: parent.width
      visible: root.formKind === "https"
      text: root.formSubstring
      placeholderText: "ожидаемая подстрока в ответе (необязательно)"
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      selectByMouse: true
      background: Rectangle {
        color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.06)
        border.width: 1
        border.color: substringField.activeFocus
          ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
        radius: Style.cornerRadius > 0 ? Style.space(6) : 0
      }
      onTextEdited: root.formSubstring = substringField.text
    }

    SettingRow {
      width: parent.width
      title: "Важная проверка"
      subtitle: "Её сбой поднимает уровень диагноза до degraded"
      toggle: true
      checked: root.formImportant
      foreground: root.foreground
      accent: root.accent
      muted: root.muted
      onChanged: function(value) { root.formImportant = value === true }
    }

    Row {
      spacing: Style.space(8)

      ActionButton {
        label: root.addBusy ? "добавляю…" : "Добавить"
        primary: true
        enabled: !root.busy
        onActivated: root.addCheck()
      }

      Text {
        anchors.verticalCenter: parent.verticalCenter
        text: "маршрут:"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }
    }

    Segmented {
      width: Style.space(180)
      model: root.routeModel
      value: root.formRoute
      foreground: root.foreground
      accent: root.accent
      onSelected: function(picked) { root.formRoute = String(picked) }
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

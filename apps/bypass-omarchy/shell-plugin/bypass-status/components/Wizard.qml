// Мастер VPN и необязательная подготовка архива zapret2. Системные службы
// DPI не запускаются из мастера; локальную проверку и загрузку делает агент.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property bool opened: false
  property bool preview: false
  property var previewModel: null
  signal closed()
  // Совместимость с демо/логами: мастер теперь одноэкранный.
  readonly property string step: "quick"
  readonly property int stepIndex: 0
  readonly property int total: 1

  anchors.fill: parent
  visible: opened

  // --- состояние формы -------------------------------------------------
  property string subUrl: ""
  property string presetId: "just"
  property bool busy: false
  property bool done: false
  property string report: ""
  property bool reportOk: false
  property var dpiPlan: null
  property string dpiStatus: ""
  property string dpiArchive: ""
  property int dpiRequest: 0
  // Авто-путь этапа 4: мастер по согласию сам ставит zapret2-bin и переносит
  // zapret1. Значения: "" (нет подтверждения), "install", "migrate".
  property string dpiConfirm: ""
  readonly property string dpiState: root.dpiPlan ? String(root.dpiPlan.state || "") : ""
  // installable/migratable — кнопка авто-пути заменяет ручное скачивание.
  readonly property bool dpiAuto: root.dpiState === "installable"
                                   || root.dpiState === "migratable"

  readonly property var presetsList: [
    { id: "just", t: "Просто работает" },
    { id: "max", t: "Максимум" }
  ]

  readonly property string fontFamily: Style.font.family
  readonly property color fg: Commons.Color.foreground
  readonly property color accent: Commons.Color.accent
  readonly property color bg: Commons.Color.background
  readonly property color dim: Qt.darker(root.fg, 1.55)
  readonly property color hairline: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.16)

  onOpenedChanged: {
    if (root.opened) {
      root.done = false
      root.report = ""
      root.busy = false
      root.dpiRequest++
      root.dpiPlan = null
      root.dpiStatus = ""
      root.dpiArchive = ""
      root.dpiConfirm = ""
      if (!root.preview && root.subUrl === "") root.loadSubscription()
    }
  }

  // Подписка обычно уже задана: пустое поле выглядело как «первый запуск».
  // Ошибку молча игнорируем — поле остаётся пустым, ввод работает как раньше.
  function loadSubscription() {
    Backend.invoke("vpn.subscription.get", {}, function(result, error) {
      if (error || !result || result.ok === false) return
      var url = String(result.url || "")
      if (url !== "" && root.subUrl === "") root.subUrl = url
    })
  }

  function checkDpi(prepare) {
    if (root.busy || root.done || root.preview) return
    root.dpiConfirm = ""
    var rel = (root.dpiPlan && root.dpiPlan.release
               && typeof root.dpiPlan.release === "object") ? root.dpiPlan.release : null
    if (prepare && !rel) {
      root.dpiStatus = "Релиз ещё не определён — сначала проверьте план"
      return
    }
    var method = prepare ? "wizard.dpi_prepare" : "wizard.dpi_plan"
    var args = prepare ? {confirm: true, tag: rel.tag, sha256: rel.sha256} : {}
    var request = ++root.dpiRequest
    root.busy = true
    root.dpiStatus = prepare ? "Скачиваю архив и проверяю SHA-256…" : "Проверяю службы и релиз…"
    root.dpiArchive = ""
    Backend.invoke(method, args, function(result, error) {
      if (request !== root.dpiRequest) return
      root.busy = false
      if (error || !result) {
        root.dpiPlan = null
        root.dpiStatus = "Проверка DPI не удалась: " + (error || "пустой ответ")
        return
      }
      root.dpiPlan = prepare ? result.plan : result
      root.dpiStatus = prepare ? (result.ok ? "Архив проверен. Система не изменена."
                                            : result.detail) : root.dpiPlan.detail
      if (prepare && result.ok) root.dpiArchive = result.archive
    })
  }

  // Авто-установка: согласие уже дано в подтверждении, мастер зовёт
  // wizard.dpi_install. Установщик может ждать пароль и открывать терминал,
  // поэтому статус держим текстом, а результат показываем note от агента.
  function installDpi(action) {
    if (root.busy || root.done || root.preview) return
    if (action !== "install" && action !== "migrate") return
    root.dpiConfirm = ""
    root.dpiArchive = ""
    root.busy = true
    root.dpiStatus = action === "migrate" ? "Переношу на zapret2…" : "Ставлю zapret2…"
    var request = ++root.dpiRequest
    Backend.invoke("wizard.dpi_install", { confirm: true }, function(result, error) {
      if (request !== root.dpiRequest) return
      if (error || !result) {
        root.busy = false
        root.dpiStatus = "Установка zapret2 не удалась: " + (error || "пустой ответ")
        return
      }
      if (result.plan) root.dpiPlan = result.plan
      var note = String(result.note || (result.ok ? "Готово." : "Установка не завершена."))
      // План перечитываем отдельным запросом: установка могла изменить фазу,
      // а нам нужен уже подтверждённый state, а не снимок до установки.
      root.refreshDpiPlan(note)
    })
  }

  // Тихое обновление плана после установки: текст note остаётся на экране.
  function refreshDpiPlan(note) {
    var request = ++root.dpiRequest
    Backend.invoke("wizard.dpi_plan", {}, function(result, error) {
      if (request !== root.dpiRequest) return
      root.busy = false
      if (!error && result) root.dpiPlan = result
      root.dpiStatus = note
    })
  }

  function dpiSummary() {
    if (!root.dpiPlan) return ""
    var lines = []
    var units = root.dpiPlan.units
    for (var name in units) {
      var u = units[name]
      var owner = u.owner === "unpackaged" ? "вне базы pacman"
                                          : (u.owner === "unknown" ? "неизвестен" : u.owner)
      lines.push(name + ": " + u.load + ", " + u.active + ", " + u.enabled
                 + (u.fragment ? "\n" + u.fragment + " — владелец: " + owner
                   + (u.uid !== undefined ? " (UID " + u.uid + ")" : "")
                   + ", версия пакета: " + (u.version || "неизвестна") : ""))
    }
    var rel = root.dpiPlan.release
    if (rel) lines.push("Стабильный релиз: " + rel.source + " " + rel.tag
                        + "\n" + rel.page + "\nSHA-256: " + rel.sha256)
    if (root.dpiArchive) lines.push("Проверенный архив: " + root.dpiArchive)
    return lines.join("\n")
  }

  // Запуск автоматической настройки (или демо-заглушка в preview).
  function configure() {
    if (root.busy) return
    if (root.preview) {
      root.done = true
      root.reportOk = true
      root.report = "preview: настроено (демо)"
      return
    }
    root.busy = true
    root.report = ""
    // Новое имя не вызовет старый quick_setup с запуском zapret на старом агенте.
    Backend.invoke("wizard.vpn_setup",
                   { subscription: root.subUrl, preset: root.presetId },
                   function(result, error) {
      root.busy = false
      root.done = true
      if (error) {
        root.reportOk = false
        root.report = "Ошибка: " + error
        return
      }
      var lines = []
      var steps = (result && result.steps) ? result.steps : []
      for (var i = 0; i < steps.length; i++) {
        var s = steps[i]
        lines.push((s.ok ? "✓ " : "✗ ") + root.stepName(s.id)
                   + (s.detail ? " — " + s.detail : ""))
      }
      root.reportOk = (result && result.ok === true)
      root.report = lines.join("\n")
    })
  }

  function stepName(id) {
    if (id === "subscription") return "Подписка"
    if (id === "preset") return "Сценарий маршрутов"
    if (id === "vpn") return "Подключение VPN"
    if (id === "autoconnect") return "Автозапуск"
    return String(id)
  }

  function close() { root.closed() }

  // «Позже» запоминается в состоянии агента, иначе после перезапуска
  // оболочки экран возвращался. Закрываем сразу, отметку шлём фоном.
  function postpone() {
    if (root.busy) return
    if (!root.preview) Backend.invoke("wizard.later", {}, function() {})
    root.close()
  }

  // --- фон (ловит клики) -------------------------------------------------
  Rectangle {
    anchors.fill: parent
    color: Qt.rgba(0, 0, 0, 0.5)
    MouseArea { anchors.fill: parent }
  }

  // --- карточка ---------------------------------------------------------
  Rectangle {
    anchors.centerIn: parent
    width: Math.min(Style.space(430), root.width - Style.space(32))
    height: Math.min(col.implicitHeight + Style.space(40), root.height - Style.space(32))
    radius: Style.cornerRadius > 0 ? Style.space(14) : 0
    color: root.bg
    border.width: 1
    border.color: root.hairline

    Flickable {
      anchors.fill: parent
      anchors.margins: Style.space(20)
      contentWidth: width
      contentHeight: col.implicitHeight
      clip: true
      boundsBehavior: Flickable.StopAtBounds

      Column {
        id: col
        width: parent.width
        spacing: Style.space(12)

        Text { text: "Быстрая настройка"; color: root.fg; font.bold: true
               font.family: root.fontFamily; font.pixelSize: Style.font.title }
        Text {
          width: parent.width
          text: "Мастер настроит подписку, маршруты, VPN и автозапуск. "
              + "Системный zapret2 мастер может поставить сам и перевести с zapret1 — "
              + "только по согласию. Xray и sing-box ставятся через install.sh, "
              + "Telegram-мост — отдельно через tgwsproxy/install.sh."
          color: root.dim; wrapMode: Text.WordWrap
          font.family: root.fontFamily; font.pixelSize: Style.font.caption
        }

        // Подписка
        Text { text: "Ссылка подписки (если ещё нет)"; color: root.dim
               font.family: root.fontFamily; font.pixelSize: Style.font.caption }
        Rectangle {
          width: parent.width; height: Style.space(38)
          radius: Style.cornerRadius > 0 ? Style.space(8) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.05)
          border.width: 1; border.color: root.hairline
          TextInput {
            id: subInput
            anchors.fill: parent; anchors.leftMargin: Style.space(10)
            anchors.rightMargin: Style.space(10)
            verticalAlignment: TextInput.AlignVCenter
            color: root.fg; font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            selectByMouse: true
            text: root.subUrl
            onTextChanged: root.subUrl = text
            clip: true
            Text {
              anchors.verticalCenter: parent.verticalCenter
              visible: subInput.text.length === 0
              text: "https://…  (можно пропустить, если подписка уже задана)"
              color: root.dim; font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }
          }
        }

        // Сценарий
        Text { text: "Сценарий"; color: root.dim
               font.family: root.fontFamily; font.pixelSize: Style.font.caption }
        Flow {
          width: parent.width; spacing: Style.space(8)
          Repeater {
            model: root.presetsList
            delegate: Rectangle {
              required property var modelData
              readonly property bool active: root.presetId === modelData.id
              height: Style.space(30)
              width: ptext.implicitWidth + Style.space(20)
              radius: height / 2
              color: active ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.18)
                            : Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.05)
              border.width: 1
              border.color: active ? root.accent : root.hairline
              Text { id: ptext; anchors.centerIn: parent; text: modelData.t
                     color: active ? root.accent : root.fg
                     font.family: root.fontFamily; font.pixelSize: Style.font.caption }
              MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                          onClicked: if (!root.busy && !root.done) root.presetId = modelData.id }
            }
          }
        }

        Text {
          width: parent.width
          visible: !root.done && root.dpiStatus !== ""
          text: root.dpiStatus; textFormat: Text.PlainText
          color: root.fg; wrapMode: Text.Wrap
          font.family: root.fontFamily; font.pixelSize: Style.font.caption
        }
        TextEdit {
          width: parent.width
          visible: !root.done && root.dpiPlan !== null
          text: root.dpiSummary(); textFormat: TextEdit.PlainText
          readOnly: true; selectByMouse: true
          color: root.fg; wrapMode: TextEdit.Wrap
          font.family: root.fontFamily; font.pixelSize: Style.font.caption
        }
        Rectangle {
          // foreign/blocked — только текст состояния, без действий.
          visible: !root.done && !root.preview
                   && root.dpiState !== "foreign" && root.dpiState !== "blocked"
          width: parent.width; height: Style.space(36)
          radius: Style.cornerRadius > 0 ? Style.space(8) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.06)
          border.width: 1; border.color: root.hairline
          Text {
            anchors.centerIn: parent
            text: root.dpiState === "pending" ? "Проверить снова"
                : (root.dpiPlan ? "Проверить заново" : "Проверить системный zapret2")
            color: root.fg; font.family: root.fontFamily; font.pixelSize: Style.font.caption
          }
          MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                      enabled: !root.busy; onClicked: root.checkDpi(false) }
        }
        // Авто-путь: установка zapret2-bin или перенос zapret1. Показываем
        // вместо ручного скачивания архива; согласие — отдельным блоком ниже.
        Rectangle {
          visible: !root.done && !root.preview && root.dpiAuto && root.dpiConfirm === ""
          width: parent.width; height: Style.space(36)
          radius: Style.cornerRadius > 0 ? Style.space(8) : 0
          color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.18)
          border.width: 1; border.color: root.accent
          Text {
            anchors.centerIn: parent
            text: root.dpiState === "migratable" ? "Перенести на zapret2"
                                                : "Установить zapret2"
            color: root.accent; font.bold: true
            font.family: root.fontFamily; font.pixelSize: Style.font.caption
          }
          MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                      enabled: !root.busy
                      onClicked: root.dpiConfirm = (root.dpiState === "migratable"
                                                    ? "migrate" : "install") }
        }
        // Подтверждение авто-пути: без него установщик не зовётся.
        Rectangle {
          visible: !root.done && !root.preview && root.dpiConfirm !== ""
          width: parent.width
          height: confirmCol.implicitHeight + Style.space(16)
          radius: Style.cornerRadius > 0 ? Style.space(8) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.04)
          border.width: 1; border.color: root.hairline
          Column {
            id: confirmCol
            anchors.left: parent.left; anchors.right: parent.right
            anchors.verticalCenter: parent.verticalCenter
            anchors.margins: Style.space(10)
            spacing: Style.space(8)
            Text {
              width: parent.width; textFormat: Text.PlainText
              wrapMode: Text.WordWrap
              text: root.dpiConfirm === "migrate"
                  ? "Поставится пакет zapret2-bin из AUR. zapret1 будет отключён "
                    + "с бэкапом в /var/backups/omavpn/. Откат: "
                    + "sudo bash zapret/zapret2-migrate.sh --rollback <каталог бэкапа>."
                  : "Поставится пакет zapret2-bin из AUR, установка будет принята "
                    + "под управление omavpn. Без AUR-хелпера или прав установка "
                    + "отложится — тогда поможет install.sh из терминала."
              color: root.fg; font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }
            Row {
              spacing: Style.space(8)
              Rectangle {
                height: Style.space(30)
                width: yesText.implicitWidth + Style.space(20)
                radius: Style.cornerRadius > 0 ? Style.space(8) : 0
                color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.18)
                border.width: 1; border.color: root.accent
                Text { id: yesText; anchors.centerIn: parent
                       text: root.dpiConfirm === "migrate" ? "Да, перенести"
                                                           : "Да, установить"
                       color: root.accent; font.family: root.fontFamily
                       font.pixelSize: Style.font.caption }
                MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                            enabled: !root.busy
                            onClicked: root.installDpi(root.dpiConfirm) }
              }
              Rectangle {
                height: Style.space(30)
                width: noText.implicitWidth + Style.space(20)
                radius: Style.cornerRadius > 0 ? Style.space(8) : 0
                color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.06)
                border.width: 1; border.color: root.hairline
                Text { id: noText; anchors.centerIn: parent; text: "Отмена"
                       color: root.dim; font.family: root.fontFamily
                       font.pixelSize: Style.font.caption }
                MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                            enabled: !root.busy
                            onClicked: root.dpiConfirm = "" }
              }
            }
          }
        }
        Rectangle {
          // Ручной фолбэк: только когда авто-путь недоступен.
          visible: !root.done && root.dpiPlan !== null && root.dpiPlan.status === "manual"
                   && root.dpiPlan.release !== undefined && root.dpiPlan.release !== null
                   && !root.dpiAuto && root.dpiArchive === ""
          width: parent.width; height: Style.space(36)
          radius: Style.cornerRadius > 0 ? Style.space(8) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.06)
          border.width: 1; border.color: root.hairline
          Text {
            anchors.centerIn: parent
            text: "Скачать архив вручную: согласен скачать и проверить"
            color: root.fg; font.family: root.fontFamily; font.pixelSize: Style.font.caption
          }
          MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                      enabled: !root.busy; onClicked: root.checkDpi(true) }
        }

        // Отчёт
        Rectangle {
          visible: root.done && root.report !== ""
          width: parent.width
          height: reportText.implicitHeight + Style.space(16)
          radius: Style.cornerRadius > 0 ? Style.space(8) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.04)
          border.width: 1
          border.color: root.reportOk ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.5)
                                      : Qt.rgba(0.9, 0.4, 0.4, 0.6)
          Text {
            id: reportText
            anchors.left: parent.left; anchors.right: parent.right
            anchors.verticalCenter: parent.verticalCenter
            anchors.margins: Style.space(10)
            text: root.report; color: root.fg; wrapMode: Text.WordWrap
            font.family: root.fontFamily; font.pixelSize: Style.font.caption
          }
        }

        // Кнопки
        Row {
          width: parent.width; spacing: Style.space(8)
          Rectangle {
            height: Style.space(40); width: root.done ? col.width
                                                     : (col.width - Style.space(8)) * 0.72
            radius: Style.cornerRadius > 0 ? Style.space(9) : 0
            color: root.busy ? Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.10)
                             : root.accent
            opacity: root.busy ? 0.7 : 1
            Text {
              anchors.centerIn: parent
              width: parent.width
              horizontalAlignment: Text.AlignHCenter; wrapMode: Text.WordWrap
              text: root.busy ? "Подожди…"
                  : (root.done ? (root.reportOk ? "Готово" : "Закрыть")
                               : "Продолжить без настройки DPI")
              color: root.bg; font.bold: true
              font.family: root.fontFamily; font.pixelSize: Style.font.bodySmall
            }
            MouseArea {
              anchors.fill: parent; cursorShape: Qt.PointingHandCursor
              enabled: !root.busy
              onClicked: { if (root.done) root.close(); else root.configure() }
            }
          }
          Rectangle {
            height: Style.space(40); width: (col.width - Style.space(8)) * 0.28
            visible: !root.done
            radius: Style.cornerRadius > 0 ? Style.space(9) : 0
            color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.06)
            border.width: 1; border.color: root.hairline
            Text { anchors.centerIn: parent; text: "Позже"
                   color: root.dim; font.family: root.fontFamily
                   font.pixelSize: Style.font.bodySmall }
            MouseArea { anchors.fill: parent; cursorShape: Qt.PointingHandCursor
                        enabled: !root.busy; onClicked: root.postpone() }
          }
        }
      }
    }
  }
}

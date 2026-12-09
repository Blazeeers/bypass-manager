// Карточка Telegram (Ф7b, G2): два способа подключения в одном месте.
//
// Данные — ответ `telegram.config`: адреса SOCKS5 (Xray) и моста tg-ws,
// признак запущенного моста, наличие ключа. Ключ MTProto приходит отдельным
// запросом `telegram.secret` (локально, тот же пользователь) — в снапшоте
// и конфиге он маскирован. Тексты инструкций живут здесь, в карточке.
//
// `previewModel` — демо-режим: объект конфига подставляется вместо invoke.
// Ни агент, ни файлы в демо не трогаются.
pragma ComponentBehavior: Bound

import QtQuick
import Quickshell
import qs.Commons
import qs.Commons as Commons

Card {
  id: root

  title: "Telegram"
  icon: "✈"

  // Ответ telegram.config; пока null — карточка просит данные сама.
  property var config: null
  // Демо: готовый ответ telegram.config.
  property var previewModel: null
  property color muted: Commons.Color.muted
  property color warning: Commons.Color.warning

  property bool actionBusy: false
  property string errorText: ""
  property string copyNote: ""

  // Ключ MTProto приходит отдельным методом telegram.secret;
  // в telegram.config его нет — там только маска.
  property string secret: ""
  property bool secretBusy: false
  property string secretError: ""

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property var cfg: root.preview ? root.previewModel : (root.config || {})
  readonly property bool hasData: root.cfg.ok === true
  readonly property string mode: String(root.cfg.mode || "xray")
  // Признак живого моста: явное поле из конфига важнее производного режима.
  readonly property bool tgws: root.cfg.tgws_running !== undefined
    && root.cfg.tgws_running !== null
    ? root.cfg.tgws_running === true : root.mode === "tgws"
  readonly property string socksHost: String(root.cfg.socks_host || "127.0.0.1")
  // Порт SOCKS5 от Xray; настройки VPN отдают его же, дефолт — 10808.
  readonly property string socksPort: String(root.cfg.socks_port || 10808)
  readonly property string tgHost: String(root.cfg.tg_host || "127.0.0.1")
  readonly property string tgPort: String(root.cfg.tg_port || 1443)
  readonly property bool secretConfigured: root.cfg.secret_configured === true

  // Фактический путь клиента (C3): tgws/socks5 или пусто, если путь
  // неизвестен. Старый агент поля не отдаёт — карточка показывает «неизвестно»
  // вместо выдуманного пути.
  readonly property string client: {
    var value = String(root.cfg.client || "")
    if (value === "tgws" || value === "socks5" || value === "direct") return value
    return "unknown"
  }
  readonly property string clientLabel: {
    if (root.client === "tgws") return "мост"
    if (root.client === "socks5") return "VPN (fallback)"
    if (root.client === "direct") return "напрямую"
    return "неизвестно"
  }
  // Ссылка SOCKS5 без секрета; fallback собирается из адреса/порта карточки.
  readonly property string socksUrl: String(root.cfg.socks_url
    || ("tg://socks?server=" + root.socksHost + "&port=" + root.socksPort))
  // Отдельный локальный вход Xray для Bot API (api.telegram.org).
  readonly property string apiProxy: String(root.cfg.api_proxy
    || "http://127.0.0.1:10810")
  readonly property string apiEnv: String(root.cfg.api_env
    || ("HTTPS_PROXY=" + root.apiProxy))
  readonly property string autoSwitchHint: String(root.cfg.auto_switch_hint
    || ("В Telegram Desktop добавьте оба прокси: MTProto " + root.tgPort
      + " первым, SOCKS5 " + root.socksPort + " вторым, и включите автопереключение"))

  Component.onCompleted: {
    if (root.preview) {
      // Демо: Backend не зовём. Секрет по умолчанию скрыт и в демо.
      return
    } else if (!root.hasData) {
      root.load()
    }
  }

  // --- данные -----------------------------------------------------------
  function load() {
    if (root.actionBusy) return
    root.actionBusy = true
    root.errorText = ""
    Backend.invoke("telegram.config", {}, function(result, error) {
      root.actionBusy = false
      if (error) {
        root.errorText = error
        return
      }
      if (!result || typeof result !== "object" || result.ok === false) {
        root.errorText = "конфиг не получен" + (result && result.error
          ? ": " + String(result.error) : "")
        return
      }
      root.config = result
      // Секрет при открытии вкладки не запрашиваем: только по кнопке.
    })
  }

  function loadSecret() {
    if (root.preview || root.secretBusy) return
    root.secretBusy = true
    root.secretError = ""
    Backend.invoke("telegram.secret", {}, function(result, error) {
      root.secretBusy = false
      if (error) {
        root.secretError = String(error)
        return
      }
      if (!result || result.ok !== true || !result.secret) {
        root.secretError = (result && result.error)
          ? String(result.error) : "ключ не получен"
        return
      }
      root.secret = String(result.secret)
      root.secretError = ""
    })
  }

  // «Показать ключ»: запросить секрет и вывести его в поле.
  function revealSecret() {
    root.copyNote = ""
    if (root.preview) {
      var demo = String(root.previewModel.secret || "")
      if (demo === "") {
        root.secretError = "ключ не получен"
        return
      }
      root.secret = demo
      root.secretError = ""
      return
    }
    root.loadSecret()
  }

  // «Скопировать ключ»: секрет идёт в буфер и не пишется в видимое свойство.
  function copySecret() {
    root.copyNote = ""
    if (root.preview) {
      var demo = String(root.previewModel.secret || "")
      if (demo === "") {
        root.secretError = "ключ не получен"
        return
      }
      Quickshell.clipboardText = demo
      root.copyNote = "секрет скопирован"
      return
    }
    if (root.secretBusy) return
    root.secretBusy = true
    root.secretError = ""
    Backend.invoke("telegram.secret", {}, function(result, error) {
      root.secretBusy = false
      if (error || !result || result.ok !== true || !result.secret) {
        // Причина без значения ключа: в панели не должно светиться ничего.
        root.secretError = "ключ не получен"
        return
      }
      Quickshell.clipboardText = String(result.secret)
      root.copyNote = "секрет скопирован"
      root.secretError = ""
    })
  }

  // «Скрыть»: убрать ключ из видимого поля.
  function hideSecret() {
    root.secret = ""
    root.secretError = ""
    root.copyNote = ""
  }

  function copy(text) {
    var value = String(text || "")
    if (value === "") return
    Quickshell.clipboardText = value
    // Ключ не показываем в подтверждении: он не должен светиться в панели.
    root.copyNote = (value === root.secret) ? "секрет скопирован"
      : "скопировано: " + value
  }

  // --- адрес с кнопкой «копировать» -------------------------------------
  component AddressRow: Row {
    id: row
    property string label: ""
    property string address: ""
    property color foreground: Commons.Color.foreground
    property color muted: Commons.Color.muted
    property color accent: Commons.Color.accent
    property string fontFamily: Style.font.family
    signal copyRequested()

    width: parent.width
    spacing: Style.space(6)

    Text {
      id: rowLabel
      width: Style.space(62)
      text: row.label
      textFormat: Text.PlainText
      color: row.muted
      font.family: row.fontFamily
      font.pixelSize: Style.font.caption
    }

    Text {
      id: rowValue
      width: Math.max(0, row.width - rowLabel.width
        - copyButton.width - row.spacing * 2)
      text: row.address
      textFormat: Text.PlainText
      color: row.foreground
      font.family: row.fontFamily
      font.pixelSize: Style.font.bodySmall
      elide: Text.ElideRight
    }

    Rectangle {
      id: copyButton
      width: copyLabel.implicitWidth + Style.space(14)
      height: Style.space(22)
      radius: Style.cornerRadius > 0 ? Style.space(6) : 0
      color: copyHover.containsMouse ? Style.hoverFillFor(row.foreground, row.accent)
        : "transparent"
      border.width: 1
      border.color: Qt.rgba(row.accent.r, row.accent.g, row.accent.b, 0.45)

      Text {
        id: copyLabel
        anchors.centerIn: parent
        text: "копировать"
        textFormat: Text.PlainText
        color: row.accent
        font.family: row.fontFamily
        font.pixelSize: Style.font.caption
      }

      MouseArea {
        id: copyHover
        anchors.fill: parent
        hoverEnabled: true
        cursorShape: Qt.PointingHandCursor
        onClicked: row.copyRequested()
      }
    }
  }

  // --- один шаг нумерованного списка ------------------------------------
  component StepRow: Row {
    id: step
    property int number: 0
    property string text: ""

    width: parent.width
    spacing: Style.space(6)

    Text {
      width: Style.space(16)
      text: String(step.number) + "."
      textFormat: Text.PlainText
      color: root.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
    }

    Text {
      width: Math.max(0, step.width - Style.space(16) - step.spacing)
      text: step.text
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }
  }

  // Список шагов: массив строк → нумерованные строки.
  component StepList: Column {
    id: list
    property var steps: []

    width: parent.width
    spacing: Style.space(3)

    Repeater {
      model: list.steps

      delegate: StepRow {
        required property var modelData
        required property int index
        number: index + 1
        text: String(modelData)
      }
    }
  }

  component SectionTitle: Text {
    width: parent.width
    textFormat: Text.PlainText
    color: root.foreground
    font.family: root.fontFamily
    font.pixelSize: Style.font.bodySmall
    font.bold: true
    wrapMode: Text.WordWrap
  }

  component SectionNote: Text {
    width: parent.width
    textFormat: Text.PlainText
    color: root.dim
    font.family: root.fontFamily
    font.pixelSize: Style.font.caption
    wrapMode: Text.WordWrap
  }

  // Маленькая кнопка для действий с секретом.
  component SmallButton: Rectangle {
    id: small
    property string label: ""
    signal activated()

    width: smallLabel.implicitWidth + Style.space(16)
    height: Style.space(22)
    radius: Style.cornerRadius > 0 ? Style.space(6) : 0
    color: smallHover.containsMouse
      ? Style.hoverFillFor(root.foreground, root.accent) : "transparent"
    border.width: 1
    border.color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.45)

    Text {
      id: smallLabel
      anchors.centerIn: parent
      text: small.label
      textFormat: Text.PlainText
      color: root.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
    }

    MouseArea {
      id: smallHover
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: small.activated()
    }
  }

  // --- содержимое -------------------------------------------------------
  Column {
    id: body
    width: parent.width
    spacing: Style.space(6)

    Text {
      width: parent.width
      visible: root.actionBusy
      text: "читаю конфиг…"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
    }

    Text {
      width: parent.width
      visible: root.errorText !== ""
      text: root.errorText
      textFormat: Text.PlainText
      color: root.warning
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Text {
      width: parent.width
      visible: !root.hasData && !root.actionBusy && root.errorText === ""
      text: "Конфиг ещё не получен."
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    SectionNote {
      visible: root.hasData
      text: "Два способа подключить Telegram. Обычно достаточно MTProto "
        + "(мост tg-ws); SOCKS5 — запасной, через VPN."
    }

    // Фактический путь клиента: что реально использует Telegram-процесс.
    Text {
      width: parent.width
      visible: root.hasData
      text: "Путь клиента: " + root.clientLabel
      textFormat: Text.PlainText
      color: root.client === "tgws" ? root.accent
        : (root.client === "unknown" ? root.muted : root.foreground)
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    SectionNote {
      visible: root.hasData
      text: root.autoSwitchHint
    }

    // --- MTProto: локальный мост tg-ws ----------------------------------
    Column {
      width: parent.width
      visible: root.hasData
      spacing: Style.space(4)

      SectionTitle {
        text: "MTProto — мост tg-ws (основной)"
      }

      SectionNote {
        text: "Локальный мост tg-ws-proxy. Telegram ходит через него напрямую — "
          + "VPN для этого не нужен. Работает, пока запущен tg-ws."
      }

      Text {
        width: parent.width
        text: root.tgws ? "мост работает"
          : "мост сейчас выключен — включите tg-ws"
        textFormat: Text.PlainText
        color: root.tgws ? root.accent : root.warning
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      AddressRow {
        label: "Сервер"
        address: root.tgHost
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.tgHost)
      }

      AddressRow {
        label: "Порт"
        address: root.tgPort
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.tgPort)
      }

      Text {
        width: parent.width
        visible: root.secretBusy && root.secret === ""
        text: "читаю ключ…"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      Text {
        width: parent.width
        visible: root.secretConfigured && root.secret === ""
          && !root.secretBusy && root.secretError === ""
        text: "секрет настроен, скрыт"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(6)
        visible: root.secretConfigured && root.secret === ""
          && !root.secretBusy && root.secretError === ""

        SmallButton {
          label: "Показать ключ"
          onActivated: root.revealSecret()
        }

        SmallButton {
          label: "Скопировать ключ"
          onActivated: root.copySecret()
        }
      }

      AddressRow {
        visible: root.secret !== ""
        label: "Секрет"
        address: root.secret
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.secret)
      }

      Row {
        spacing: Style.space(6)
        visible: root.secret !== ""

        SmallButton {
          label: "Скрыть"
          onActivated: root.hideSecret()
        }
      }

      Text {
        width: parent.width
        visible: root.secret === "" && !root.secretBusy
          && (root.secretError !== "" || !root.secretConfigured)
        text: root.secretError !== "" ? root.secretError
          : "секрет не найден — запустите tg-ws-proxy"
        textFormat: Text.PlainText
        color: root.warning
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      SectionNote {
        text: "Как подключить"
        color: root.foreground
        font.bold: true
      }

      StepList {
        steps: [
          "Telegram → Настройки → Продвинутые → Тип подключения → Добавить прокси.",
          "Выберите MTProto.",
          "Укажите: Сервер — " + root.tgHost + ", Порт — " + root.tgPort
            + ", Секрет — нажмите «Скопировать ключ» выше.",
          "Сохраните и включите прокси."
        ]
      }

      SectionNote {
        text: "Если не грузятся фото и видео — очистите поле DC→IP "
          + "в настройках прокси."
      }
    }

    // Тонкий разделитель между способами.
    Rectangle {
      width: parent.width
      height: 1
      visible: root.hasData
      color: root.hairline
    }

    // --- SOCKS5: запасной путь через Xray -------------------------------
    Column {
      width: parent.width
      visible: root.hasData
      spacing: Style.space(4)

      SectionTitle {
        text: "SOCKS5 — через VPN (запасной)"
      }

      SectionNote {
        text: "Это SOCKS5-прокси от Xray. Работает ТОЛЬКО когда включён VPN "
          + "(прокси поднимается вместе с ним). Нужен, если мост tg-ws недоступен."
      }

      AddressRow {
        label: "Сервер"
        address: root.socksHost
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.socksHost)
      }

      AddressRow {
        label: "Порт"
        address: root.socksPort
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.socksPort)
      }

      // Готовая tg://socks-ссылка — без секрета, можно скопировать в Telegram.
      AddressRow {
        label: "Ссылка"
        address: root.socksUrl
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.socksUrl)
      }

      SectionNote {
        text: "Логин и пароль не нужны."
      }

      SectionNote {
        text: "Как подключить"
        color: root.foreground
        font.bold: true
      }

      StepList {
        steps: [
          "Telegram → Настройки → Продвинутые → Тип подключения → Добавить прокси.",
          "Выберите SOCKS5.",
          "Укажите: Сервер — " + root.socksHost + ", Порт — " + root.socksPort
            + "; логин и пароль оставьте пустыми.",
          "Сохраните и включите. Прокси оживёт, только когда VPN включён."
        ]
      }
    }

    // Тонкий разделитель перед блоком API.
    Rectangle {
      width: parent.width
      height: 1
      visible: root.hasData
      color: root.hairline
    }

    // --- API (VPN): Bot API через отдельный вход Xray --------------------
    Column {
      width: parent.width
      visible: root.hasData
      spacing: Style.space(4)

      SectionTitle {
        text: "API (VPN) — Bot API Telegram"
      }

      SectionNote {
        text: "Скрипты и боты ходят к api.telegram.org через отдельный локальный "
          + "вход Xray. Достаточно переменной окружения — прокси в коде не нужен."
      }

      AddressRow {
        label: "Переменная"
        address: root.apiEnv
        foreground: root.foreground
        muted: root.muted
        accent: root.accent
        fontFamily: root.fontFamily
        onCopyRequested: root.copy(root.apiEnv)
      }

      SectionNote {
        text: "Работает только при включённом VPN; другие адреса через этот "
          + "порт блокируются."
      }
    }

    Text {
      width: parent.width
      visible: root.copyNote !== ""
      text: root.copyNote
      textFormat: Text.PlainText
      color: root.muted
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      elide: Text.ElideRight
    }

    Rectangle {
      visible: !root.preview && (!root.hasData || root.errorText !== "")
      width: retryLabel.implicitWidth + Style.space(18)
      height: Style.space(24)
      radius: Style.cornerRadius > 0 ? Style.space(7) : 0
      color: retryHover.containsMouse ? Style.hoverFillFor(root.foreground, root.accent)
        : "transparent"
      border.width: 1
      border.color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.5)

      Text {
        id: retryLabel
        anchors.centerIn: parent
        text: root.actionBusy ? "получаю…" : "Получить конфиг"
        textFormat: Text.PlainText
        color: root.accent
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      MouseArea {
        id: retryHover
        anchors.fill: parent
        enabled: !root.actionBusy
        hoverEnabled: true
        cursorShape: Qt.PointingHandCursor
        onClicked: root.load()
      }
    }
  }
}

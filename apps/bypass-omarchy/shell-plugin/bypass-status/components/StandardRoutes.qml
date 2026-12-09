// «Стандартные» маршруты во вкладке «Профили»: витрина поверх готовых
// методов агента, без новой модели settings.profiles.
//
// Карточки выглядят как профили (название, описание, текущий режим и
// переключатель), но ничего не добавляют в profile.list: Telegram, YouTube,
// Discord и Re:filter остаются теми же настройками, что и в «Настройках».
// Telegram API — отдельная карточка-статус: её вход 127.0.0.1:10810 всегда
// в туннеле (fail-closed), выключателя у неё нет.
//
// Данные читаются из snapshot с fallback: старый или пустой снимок не должен
// ломать страницу. Значения по умолчанию — как в config.py: Telegram auto,
// YouTube через обход DPI, Discord через zapret, Re:filter включён.
//
// preview: демо-режим — Backend не зовётся, выбранное значение живёт в local.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var snapshot: ({})
  property bool preview: false
  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color urgent: Commons.Color.urgent
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  // Локальная правка поверх снимка: ключ → значение. Снимок приходит позже,
  // и оптимистичное значение должно пережить промежуточный пустой ответ.
  property var local: ({})
  // Одна смена за раз: второй клик ждёт ответа агента.
  property bool busy: false
  property string notice: ""

  readonly property var snap: (root.snapshot && typeof root.snapshot === "object")
    ? root.snapshot : ({})
  readonly property var intent: (root.snap.intent && typeof root.snap.intent === "object")
    ? root.snap.intent : ({})
  readonly property var tgPath: (root.snap.telegram_path
    && typeof root.snap.telegram_path === "object") ? root.snap.telegram_path : ({})
  readonly property var refilter: (root.snap.refilter
    && typeof root.snap.refilter === "object") ? root.snap.refilter : ({})
  readonly property var health: (root.snap.health
    && typeof root.snap.health === "object") ? root.snap.health : ({})
  readonly property var apiSection: (root.snap.telegram_api
    && typeof root.snap.telegram_api === "object") ? root.snap.telegram_api : ({})

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)
  readonly property color cardFill: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.05)

  // --- текущие значения -------------------------------------------------
  // Telegram: настройка из telegram_path.setting; ручной путь из снапшота
  // важнее локальной правки не становится — local только поверх.
  readonly property string telegramMode: {
    if (root.local.telegram_mode !== undefined)
      return String(root.local.telegram_mode)
    var setting = String(root.tgPath.setting || "auto")
    return (setting === "proxy" || setting === "direct") ? setting : "auto"
  }
  readonly property bool youtubeVpn: {
    if (root.local.youtube_vpn !== undefined)
      return root.local.youtube_vpn === true
    return root.intent.youtube_via_vpn === true
  }
  readonly property string discordVia: {
    if (root.local.discord_via !== undefined)
      return String(root.local.discord_via)
    return String(root.intent.discord_via || "zapret") === "vpn" ? "vpn" : "zapret"
  }
  // intent.blocked_list_enabled — декларация из state.json; живой снимок
  // кладёт фактическое состояние в refilter.enabled. Нет ни того, ни другого —
  // включён, как в config.py.
  readonly property bool blockedOn: {
    if (root.local.blocked_enabled !== undefined)
      return root.local.blocked_enabled === true
    if (root.intent.blocked_list_enabled !== undefined)
      return root.intent.blocked_list_enabled === true
    if (root.refilter.enabled !== undefined)
      return root.refilter.enabled === true
    return true
  }

  readonly property var telegramModel: [
    { value: "auto", label: "Мост" },
    { value: "proxy", label: "VPN" },
    { value: "direct", label: "Напрямую" }
  ]
  readonly property var youtubeModel: [
    { value: false, label: "Обход DPI" },
    { value: true, label: "VPN" }
  ]
  readonly property var discordModel: [
    { value: "zapret", label: "Обход DPI" },
    { value: "vpn", label: "VPN" }
  ]
  readonly property var blockedModel: [
    { value: true, label: "через VPN" },
    { value: false, label: "выкл" }
  ]

  // --- Telegram API (только статус) -------------------------------------
  readonly property var apiHealth: {
    var items = root.health.items
    if (!items || typeof items.length !== "number") return ({})
    for (let i = 0; i < items.length; i++) {
      if (items[i] && String(items[i].id || "") === "telegram_api") return items[i]
    }
    return ({})
  }
  readonly property int apiPort: {
    var port = Number(root.apiSection.port || 0)
    return port > 0 ? port : 10810
  }
  readonly property string apiState: {
    var value = String(root.apiHealth.state || root.apiSection.state || "")
    return value !== "" ? value : "unknown"
  }
  readonly property string apiDetail: {
    var state = root.apiState
    if (state === "ok") return "порт " + root.apiPort + " отвечает через туннель"
    if (state === "idle") return "VPN выключен — вход ждёт туннель"
    var detail = String(root.apiHealth.detail || root.apiSection.detail || "")
    if (detail !== "") return detail
    return "127.0.0.1:" + root.apiPort + " · ждём проверку агента"
  }
  readonly property color apiColor: {
    if (root.apiState === "ok") return root.accent
    if (root.apiState === "bad") return root.urgent
    if (root.apiState === "warn") return root.warning
    return root.muted
  }

  // --- вспомогательное --------------------------------------------------
  function patch(key, value) {
    var next = {}
    for (const name in root.local) next[name] = root.local[name]
    next[String(key)] = value
    root.local = next
  }

  function telegramLabel(value) {
    if (value === "proxy") return "VPN"
    if (value === "direct") return "напрямую"
    return "мост"
  }

  function resultError(result) {
    var reply = (result !== null && typeof result === "object") ? result : {}
    var hint = String(reply.hint || "")
    if (hint !== "") return hint
    var code = String(reply.error || "")
    var known = {
      "needs_privileges": "нужны права: действие через polkit",
      "not_implemented": "агент ещё не умеет менять этот маршрут",
      "settings_unreadable": "settings.json не читается — маршрут не изменён"
    }
    if (known[code] !== undefined) return known[code]
    return code !== "" ? "не выполнено: " + code : "не выполнено: агент не подтвердил действие"
  }

  // Один путь для всех карточек: busy, ошибки и pending_apply одинаковы.
  // Вызов идёт отсюда, поэтому у «Стандартных» ровно пять методов агента.
  // Выбор виден сразу (оптимистично), а на отказе откатывается: карточка не
  // должна показывать режим, который агент не принял.
  function run(method, params, success, revert) {
    if (root.busy) return
    root.notice = ""
    if (root.preview) {
      root.notice = "демо: " + success
      return
    }
    root.busy = true
    Backend.invoke(method, params, function(result, error) {
      root.busy = false
      if (error) {
        if (revert) revert()
        root.notice = error
        return
      }
      if (!result || typeof result !== "object" || result.ok === false) {
        if (revert) revert()
        root.notice = root.resultError(result)
        return
      }
      if (result.changed === false) {
        root.notice = success + " — настройка сохранена, действующее правило не изменилось"
        return
      }
      root.notice = success
        + (result.pending_apply === true || result.requires_restart === true
           ? "; применится при перезапуске VPN" : "")
    })
  }

  function chooseTelegram(value) {
    var mode = String(value)
    if (mode === root.telegramMode) return
    var previous = root.telegramMode
    root.patch("telegram_mode", mode)
    root.run("telegram.mode", { mode: mode },
      "Telegram → " + root.telegramLabel(mode),
      function() { root.patch("telegram_mode", previous) })
  }

  function chooseYoutube(value) {
    var vpn = value === true
    if (vpn === root.youtubeVpn) return
    var previous = root.youtubeVpn
    root.patch("youtube_vpn", vpn)
    root.run("youtube.via_vpn", { value: vpn },
      "YouTube → " + (vpn ? "VPN" : "обход DPI"),
      function() { root.patch("youtube_vpn", previous) })
  }

  function chooseDiscord(value) {
    var via = String(value) === "vpn" ? "vpn" : "zapret"
    if (via === root.discordVia) return
    var previous = root.discordVia
    root.patch("discord_via", via)
    root.run("discord.via", { value: via },
      "Discord → " + (via === "vpn" ? "VPN" : "обход DPI"),
      function() { root.patch("discord_via", previous) })
  }

  function chooseBlocked(value) {
    var on = value === true
    if (on === root.blockedOn) return
    var previous = root.blockedOn
    root.patch("blocked_enabled", on)
    root.run(on ? "refilter.on" : "refilter.off", {},
      on ? "Заблокированные → через VPN" : "Заблокированные → выкл",
      function() { root.patch("blocked_enabled", previous) })
  }

  // --- карточка маршрута ------------------------------------------------
  component RouteCard: Rectangle {
    id: card

    property string title: ""
    property string description: ""
    property string glyph: ""
    property color markColor: root.accent
    property var model: []
    property var value
    // false — у карточки нет выключателя (Telegram API), только статус.
    property bool switchable: true
    property string badge: "включён"
    property color badgeColor: root.accent
    property string statusText: ""
    signal picked(var value)

    implicitHeight: body.implicitHeight + Style.space(20)
    radius: Style.cornerRadius > 0 ? Style.space(11) : 0
    color: root.cardFill
    border.width: 1
    border.color: Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.30)
    opacity: root.busy && card.switchable ? 0.72 : 1

    Column {
      id: body
      anchors.left: parent.left
      anchors.right: parent.right
      anchors.top: parent.top
      anchors.margins: Style.space(10)
      spacing: Style.space(7)

      Row {
        width: parent.width
        spacing: Style.space(10)

        Rectangle {
          width: Style.space(34)
          height: Style.space(34)
          radius: Style.cornerRadius > 0 ? Style.space(9) : 0
          color: Qt.rgba(card.markColor.r, card.markColor.g, card.markColor.b, 0.14)
          border.width: 1
          border.color: Qt.rgba(card.markColor.r, card.markColor.g, card.markColor.b, 0.42)

          Text {
            anchors.centerIn: parent
            text: card.glyph
            textFormat: Text.PlainText
            color: card.markColor
            font.family: root.fontFamily
            font.pixelSize: Style.font.iconLarge
          }
        }

        Column {
          width: Math.max(0, parent.width - Style.space(34) - badge.width
                          - parent.spacing * 2)
          spacing: Style.space(2)

          Text {
            width: parent.width
            text: card.title
            textFormat: Text.PlainText
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.subtitle
            font.bold: true
            elide: Text.ElideRight
          }

          Text {
            width: parent.width
            text: card.description
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            wrapMode: Text.WordWrap
            maximumLineCount: 2
            elide: Text.ElideRight
          }
        }

        Rectangle {
          id: badge
          width: badgeLabel.implicitWidth + Style.space(10)
          height: Style.space(18)
          radius: Style.cornerRadius > 0 ? Style.space(5) : 0
          color: Qt.rgba(card.badgeColor.r, card.badgeColor.g, card.badgeColor.b, 0.13)
          border.width: 1
          border.color: Qt.rgba(card.badgeColor.r, card.badgeColor.g,
                                card.badgeColor.b, 0.45)

          Text {
            id: badgeLabel
            anchors.centerIn: parent
            text: card.badge
            textFormat: Text.PlainText
            color: card.badgeColor
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
        }
      }

      Segmented {
        width: Math.min(parent.width, Style.space(260))
        height: Style.space(26)
        visible: card.switchable
        model: card.model
        value: card.value
        foreground: root.foreground
        accent: root.accent
        onSelected: function(value) { card.picked(value) }
      }

      Text {
        width: parent.width
        text: card.statusText
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }
  }

  implicitHeight: column.implicitHeight

  Column {
    id: column
    width: parent.width
    spacing: Style.space(10)

    Text {
      width: parent.width
      text: "Стандартные маршруты включены сразу — это те же настройки, что "
        + "и в «Настройках», только карточками. Смена сохраняется в settings.json "
        + "и применяется при следующем перезапуске VPN."
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    RouteCard {
      width: parent.width
      title: "Telegram"
      description: "Клиент Telegram: локальный мост tg-ws, туннель или прямой выход."
      glyph: "◎"
      markColor: Qt.rgba(0.36, 0.67, 0.92, 1)
      model: root.telegramModel
      value: root.telegramMode
      statusText: "текущий режим: " + root.telegramLabel(root.telegramMode)
        + (root.telegramMode === "auto" ? " (авто: мост, если жив, иначе туннель)" : "")
      onPicked: function(value) { root.chooseTelegram(value) }
    }

    RouteCard {
      width: parent.width
      title: "YouTube"
      description: "Видео YouTube: обход DPI по умолчанию или туннель."
      glyph: "▷"
      model: root.youtubeModel
      value: root.youtubeVpn
      statusText: "текущий режим: " + (root.youtubeVpn ? "через VPN" : "обход DPI")
      onPicked: function(value) { root.chooseYoutube(value) }
    }

    RouteCard {
      width: parent.width
      title: "Discord"
      description: "Голос и данные Discord: обход DPI (zapret) или туннель."
      glyph: "◎"
      model: root.discordModel
      value: root.discordVia
      statusText: "текущий режим: "
        + (root.discordVia === "vpn" ? "через VPN" : "обход DPI (zapret)")
      onPicked: function(value) { root.chooseDiscord(value) }
    }

    RouteCard {
      width: parent.width
      title: "Заблокированные"
      description: "Список Re:filter: заблокированные сайты — через VPN или выкл."
      glyph: "⬡"
      model: root.blockedModel
      value: root.blockedOn
      statusText: "текущий режим: " + (root.blockedOn ? "через VPN" : "выключен")
      onPicked: function(value) { root.chooseBlocked(value) }
    }

    // Telegram API — не переключатель: вход всегда в туннеле, поэтому у
    // карточки только статус. Fail-closed: нет туннеля — нет доступа.
    RouteCard {
      width: parent.width
      title: "Telegram API"
      description: "api.telegram.org через локальный вход Xray 127.0.0.1:10810. "
        + "Fail-closed: без туннеля запросы не уходят напрямую."
      glyph: "⟨⟩"
      markColor: root.apiColor
      switchable: false
      badge: "всегда включён"
      badgeColor: root.apiColor
      value: true
      statusText: root.apiDetail
    }

    Text {
      width: parent.width
      visible: root.notice !== ""
      text: root.notice
      textFormat: Text.PlainText
      color: root.notice.indexOf("демо:") === 0 ? root.dim : root.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }
  }
}

// Карточка профиля (Ф3b, переделка): крупная иконка вида, имя, маршрут,
// домены и тумблер справа.
//
// Профиль — набор доменных маршрутов (lib/omavpn_core/profiles.py), а не
// второй туннель. Карточка ничего не вызывает: тумблер отдаёт наружу
// toggle(id, on), кнопки — edit(profile) и remove(id); apply/remove и
// правку делает страница, чтобы у списка был один владелец состояния.
//
// process_only — профиль, которому нужен process_name в build_singbox: его
// доменов нет, apply вернёт unsupported_process_rules. Поэтому тумблер
// выключен, а вместо «нажми — и заработает» стоит честный бейдж.
//
// preview: демо-режим — страница меняет список локально, ответ агента не
// ждём. expanded — список доменов раскрыт по клику (иначе первые три +N).
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var profile: ({})
  property bool preview: false
  // Действие по этой карточке в работе (apply/remove/правка).
  property bool busy: false
  property string actionError: ""
  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color urgent: Commons.Color.urgent
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  signal toggle(string id, bool enabled)
  signal edit(var profile)
  signal remove(string id)

  property bool expanded: false

  readonly property string profileId: String(root.profile.id || "")
  readonly property string kind: String(root.profile.kind || "")
  readonly property string path: String(root.profile.path || "")
  readonly property bool processOnly: root.profile.process_only === true
  readonly property bool builtin: root.profile.builtin === true
  readonly property bool profileEnabled: root.profile.enabled === true
  readonly property var domains: {
    var d = root.profile ? root.profile.domains : null
    if (!d) return []
    if (Array.isArray(d)) return d
    // QVariantList из модели приходит объектом с length, а не JS-массивом.
    if (typeof d.length === "number") {
      var out = []
      for (var i = 0; i < d.length; i++) out.push(d[i])
      return out
    }
    return []
  }
  readonly property bool locked: root.busy
  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)
  readonly property color kindColor: root.colorForKind(root.kind)
  readonly property color kindFill: Qt.rgba(root.kindColor.r, root.kindColor.g,
                                            root.kindColor.b, 0.14)
  readonly property color hoverFill: Style.hoverFillFor(root.foreground, root.accent)

  readonly property string metaText: root.kindLabel(root.kind) + " · "
    + root.pathLabel(root.path) + (root.builtin ? " · из шаблона" : "")
  readonly property string domainsText: {
    var list = root.domains
    if (list.length === 0) return "доменов нет"
    if (root.expanded) return list.join(" · ") + "  ·  свернуть"
    var shown = []
    for (let i = 0; i < Math.min(3, list.length); i++) shown.push(String(list[i]))
    var text = shown.join(" · ")
    if (list.length > 3) text += " · +" + (list.length - 3) + " ещё"
    return text
  }

  implicitWidth: Style.space(320)
  implicitHeight: layout.implicitHeight + Style.space(20)

  function colorForKind(value) {
    if (value === "stream") return root.mixColor(root.accent, root.warning, 0.65)
    if (value === "voice") return root.mixColor(root.accent, root.foreground, 0.35)
    if (value === "video") return root.mixColor(root.accent, root.urgent, 0.35)
    if (value === "launcher") return root.muted
    if (value === "service") return root.mixColor(root.accent, root.foreground, 0.5)
    if (value === "api") return root.mixColor(root.accent, root.warning, 0.5)
    return root.accent
  }

  function mixColor(a, b, t) {
    return Qt.rgba(a.r + (b.r - a.r) * t, a.g + (b.g - a.g) * t,
                   a.b + (b.b - a.b) * t, 1)
  }

  function kindGlyph(value) {
    if (value === "game") return "◈"
    if (value === "stream") return "▷"
    if (value === "voice") return "◎"
    if (value === "video") return "▣"
    if (value === "launcher") return "⌷"
    if (value === "service") return "⬡"
    if (value === "api") return "⟨⟩"
    return "◇"
  }

  function kindLabel(value) {
    if (value === "game") return "игра"
    if (value === "stream") return "стрим"
    if (value === "voice") return "голос"
    if (value === "video") return "видео"
    if (value === "launcher") return "лаунчер"
    if (value === "service") return "сервис"
    if (value === "api") return "API"
    return value !== "" ? value : "профиль"
  }

  function pathLabel(value) {
    if (value === "proxy") return "через VPN"
    if (value === "direct") return "напрямую"
    return value !== "" ? value : "маршрут не задан"
  }

  function requestToggle() {
    if (root.locked || root.processOnly || root.profileId === "") return
    root.toggle(root.profileId, !root.profileEnabled)
  }

  Rectangle {
    id: surface
    anchors.fill: parent
    radius: Style.cornerRadius > 0 ? Style.space(11) : 0
    color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.05)
    border.width: 1
    border.color: root.profileEnabled
      ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.45) : root.hairline

    Behavior on border.color { ColorAnimation { duration: Style.duration(140) } }
  }

  // Цветовая метка вида — вертикальная полоска у левого края.
  Rectangle {
    width: Style.space(3)
    height: Math.max(Style.space(12), surface.height - Style.space(16))
    anchors.left: surface.left
    anchors.leftMargin: Style.space(1)
    anchors.verticalCenter: surface.verticalCenter
    radius: width / 2
    color: root.kindColor
    opacity: root.profileEnabled ? 1 : 0.6
  }

  Row {
    id: layout
    anchors.left: parent.left
    anchors.right: parent.right
    anchors.top: parent.top
    anchors.margins: Style.space(10)
    spacing: Style.space(10)

    Rectangle {
      id: iconBlock
      width: Style.space(40)
      height: Style.space(40)
      radius: Style.cornerRadius > 0 ? Style.space(10) : 0
      color: root.kindFill
      border.width: 1
      border.color: Qt.rgba(root.kindColor.r, root.kindColor.g, root.kindColor.b, 0.42)

      Text {
        anchors.centerIn: parent
        text: root.kindGlyph(root.kind)
        textFormat: Text.PlainText
        color: root.kindColor
        font.family: root.fontFamily
        font.pixelSize: Math.round(Style.font.iconLarge * 1.35)
      }
    }

    Column {
      id: middle
      width: Math.max(0, layout.width - iconBlock.width - rightCol.width
                      - layout.spacing * 2)
      spacing: Style.space(3)

      Text {
        width: parent.width
        text: String(root.profile.name || "профиль")
        textFormat: Text.PlainText
        color: root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.subtitle
        font.bold: true
        elide: Text.ElideRight
      }

      Text {
        width: parent.width
        text: root.metaText
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        elide: Text.ElideRight
      }

      Rectangle {
        visible: root.processOnly
        width: Math.min(parent.width, badgeLabel.implicitWidth + Style.space(12))
        height: Style.space(18)
        radius: Style.cornerRadius > 0 ? Style.space(5) : 0
        color: Qt.rgba(root.warning.r, root.warning.g, root.warning.b, 0.12)
        border.width: 1
        border.color: Qt.rgba(root.warning.r, root.warning.g, root.warning.b, 0.45)

        Text {
          id: badgeLabel
          anchors.centerIn: parent
          text: "требует процессных правил"
          textFormat: Text.PlainText
          color: root.warning
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          elide: Text.ElideRight
        }
      }

      Text {
        width: parent.width
        text: root.domainsText
        textFormat: Text.PlainText
        color: root.domains.length > 0
          ? (domainsHover.containsMouse ? root.accent : root.foreground) : root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
        elide: root.expanded ? Text.ElideNone : Text.ElideRight
        maximumLineCount: root.expanded ? 12 : 1

        MouseArea {
          id: domainsHover
          anchors.fill: parent
          hoverEnabled: true
          enabled: root.domains.length > 3
          cursorShape: Qt.PointingHandCursor
          onClicked: root.expanded = !root.expanded
        }
      }

      Text {
        width: parent.width
        visible: root.actionError !== ""
        text: root.actionError
        textFormat: Text.PlainText
        color: root.urgent
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }

    Column {
      id: rightCol
      width: Math.max(Style.space(48), toggleTrack.width)
      spacing: Style.space(7)

      Item {
        width: parent.width
        height: Style.space(22)

        Rectangle {
          id: toggleTrack
          width: Style.space(40)
          height: Style.space(21)
          radius: height / 2
          anchors.right: parent.right
          anchors.verticalCenter: parent.verticalCenter
          color: root.profileEnabled
            ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.55)
            : Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.12)
          border.width: 1
          border.color: root.profileEnabled
            ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.80) : root.hairline
          opacity: root.processOnly ? 0.45 : 1

          Behavior on color { ColorAnimation { duration: Style.duration(140) } }

          Rectangle {
            id: knob
            y: (parent.height - height) / 2
            width: Style.space(15)
            height: Style.space(15)
            radius: height / 2
            x: root.profileEnabled ? parent.width - width - Style.space(3) : Style.space(3)
            color: root.profileEnabled ? root.accent : root.foreground

            Behavior on x {
              NumberAnimation { duration: Style.duration(140); easing.type: Easing.OutCubic }
            }
          }

          MouseArea {
            anchors.fill: parent
            hoverEnabled: true
            enabled: !root.locked && !root.processOnly
            cursorShape: Qt.PointingHandCursor
            onClicked: root.requestToggle()
          }
        }
      }

      Text {
        width: parent.width
        horizontalAlignment: Text.AlignRight
        text: root.busy ? "…" : (root.processOnly ? "выкл" : (root.profileEnabled ? "вкл" : "выкл"))
        textFormat: Text.PlainText
        color: root.processOnly ? root.muted
          : (root.profileEnabled ? root.accent : root.dim)
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      Row {
        spacing: Style.space(3)
        x: parent.width - width

        Rectangle {
          width: Style.space(22)
          height: Style.space(22)
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: editHover.containsMouse ? root.hoverFill : "transparent"
          border.width: 1
          border.color: editHover.containsMouse ? root.hairline : "transparent"
          opacity: root.locked ? 0.5 : 1

          Text {
            anchors.centerIn: parent
            text: "✎"
            textFormat: Text.PlainText
            color: editHover.containsMouse ? root.accent : root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
          }

          MouseArea {
            id: editHover
            anchors.fill: parent
            hoverEnabled: true
            enabled: !root.locked
            cursorShape: Qt.PointingHandCursor
            onClicked: root.edit(root.profile)
          }
        }

        Rectangle {
          width: Style.space(22)
          height: Style.space(22)
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: deleteHover.containsMouse ? root.hoverFill : "transparent"
          border.width: 1
          border.color: deleteHover.containsMouse ? root.hairline : "transparent"
          opacity: root.locked ? 0.5 : 1

          Text {
            anchors.centerIn: parent
            text: "×"
            textFormat: Text.PlainText
            color: deleteHover.containsMouse ? root.urgent : root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.body
          }

          MouseArea {
            id: deleteHover
            anchors.fill: parent
            hoverEnabled: true
            enabled: !root.locked
            cursorShape: Qt.PointingHandCursor
            onClicked: root.remove(root.profileId)
          }
        }
      }
    }
  }
}

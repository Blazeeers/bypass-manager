// Главная страница v4: экран управления, а не свалка карточек.
//
// Порядок сверху вниз (строго по раскладке):
//   1) иконка-индикатор обновлений (только если updates.outdated не пуст);
//   2) диагностика — только когда реально есть проблемы (items>0 и level≠ok);
//   3) сценарии компактными чипами над графом;
//   4) «Путь трафика» — крупный интерактивный граф;
//   5) красная кнопка «Отключить всё».
//
// VPN здесь больше нет: сервер, подключение и список серверов — в
// «Настройках» (VpnCard). «Сервисы» и журнал убраны: они дублировали граф и
// «Историю». Telegram и обновления переехали в «Настройки».
//
// Только чтение снапшота и отрисовка; действия — в самих карточках через
// Backend.invoke. Никаких таймеров лечения и опросов.
import QtQuick
import qs.Commons
import qs.Commons as Commons
import "../components"

Item {
  id: root

  property var snapshot: ({})
  // Демо: готовый отчёт panic.disable_all.
  property var panicPreview: null
  // Демо: сценарии { presets, active } вместо preset.state.
  property var presetsPreview: null
  // Демо: явный список активных профилей для графа (в проде — из netmap).
  property var profilesOverride: null
  // Демо: переопределить netmap целиком (например, флаги VPN/DPI/tg-ws).
  property var netmapOverride: null
  // Демо-режим: карточки не зовут действия у агента.
  property bool preview: false

  // Наружу: открыть вкладку «Настройки» (иконка обновлений).
  signal settingsRequested()
  // Демо: граф просит переключить ветку (vpn/zapret/tgws) в превью.
  signal previewToggle(string kind)

  readonly property var snap: (root.snapshot && typeof root.snapshot === "object")
    ? root.snapshot : ({})
  readonly property bool hasAgent: root.snapshot !== null && root.snapshot !== undefined
    && Number(root.snap.rev || 0) > 0

  readonly property var vpn: (root.snap.vpn && typeof root.snap.vpn === "object")
    ? root.snap.vpn : ({})
  readonly property var traffic: (root.snap.traffic && typeof root.snap.traffic === "object")
    ? root.snap.traffic : ({})
  readonly property var netmap: (root.netmapOverride !== null && root.netmapOverride !== undefined)
    ? root.netmapOverride
    : ((root.snap.netmap && typeof root.snap.netmap === "object") ? root.snap.netmap : ({}))
  readonly property var updates: (root.snap.updates && typeof root.snap.updates === "object")
    ? root.snap.updates : ({})
  readonly property var diagnose: (root.snap.diagnose && typeof root.snap.diagnose === "object")
    ? root.snap.diagnose : ({})
  readonly property var refilter: (root.snap.refilter && typeof root.snap.refilter === "object")
    ? root.snap.refilter : ({})
  // Фактическое состояние Re:filter: клик по «Заблокированным» листает его.
  readonly property bool refilterEnabled: root.refilter.enabled === true

  readonly property var diagnoseItems: (root.diagnose.items
    && root.diagnose.items.length) ? root.diagnose.items : []
  readonly property string diagnoseLevel: String(root.diagnose.level || "")
  // Диагностика на Главной — только когда есть проблемы, а не «всё ок».
  // Пока идёт подбор стратегии или сервера — не показываем предупреждение
  // диагностики: сеть может кратко моргать, это не авария.
  readonly property bool activityBusy: {
    var z = (root.snap && root.snap.zapret) ? root.snap.zapret : ({})
    var v = (root.snap && root.snap.vpn) ? root.snap.vpn : ({})
    var h = (root.snap && root.snap.health) ? root.snap.health : ({})
    return z.testing === true || v.selecting === true
      || String(h.verdict || "") === "tuning"
  }
  readonly property bool showDiagnose: root.hasAgent
    && !root.activityBusy
    && root.diagnoseItems.length > 0
    && root.diagnoseLevel !== "ok"

  readonly property var outdated: (root.updates.outdated
    && root.updates.outdated.length) ? root.updates.outdated : []
  readonly property bool showUpdates: root.hasAgent && root.outdated.length > 0

  readonly property string fontFamily: Style.font.family
  readonly property color fg: Commons.Color.foreground
  readonly property color accent: Commons.Color.accent
  readonly property color urgent: Commons.Color.urgent
  readonly property color dim: Qt.darker(root.fg, 1.55)
  readonly property color hoverFill: Style.hoverFillFor(root.fg, root.accent)

  implicitHeight: column.implicitHeight

  Column {
    id: column
    width: parent.width
    spacing: Style.space(10)

    // --- 1. Обновления: маленький индикатор ------------------------------
    Item {
      id: updatesRow
      width: parent.width
      height: root.showUpdates ? Style.space(24) : 0
      visible: root.showUpdates

      Rectangle {
        id: updatesButton
        anchors.right: parent.right
        anchors.verticalCenter: parent.verticalCenter
        width: updatesIcon.implicitWidth + updatesCaption.implicitWidth
          + Style.space(16)
        height: Style.space(24)
        radius: Style.cornerRadius > 0 ? Style.space(7) : 0
        color: updatesHover.containsMouse ? root.hoverFill : "transparent"
        border.width: 1
        border.color: Qt.rgba(Commons.Color.warning.r, Commons.Color.warning.g,
                              Commons.Color.warning.b, 0.5)

        Behavior on color { ColorAnimation { duration: Style.duration(120) } }

        Row {
          anchors.centerIn: parent
          spacing: Style.space(6)

          Text {
            id: updatesIcon
            text: "↻ " + root.outdated.length
            textFormat: Text.PlainText
            color: Commons.Color.warning
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            font.bold: true
          }

          Text {
            id: updatesCaption
            text: "есть обновления"
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
        }

        MouseArea {
          id: updatesHover
          anchors.fill: parent
          hoverEnabled: true
          cursorShape: Qt.PointingHandCursor
          onClicked: root.settingsRequested()
        }
      }
    }

    // Нет агента — честный скелетон вместо пустых карточек.
    Card {
      width: parent.width
      visible: !root.hasAgent
      title: "Нет данных"
      icon: "◆"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "Агент omavpn не отвечает. Карточки появятся, когда придёт первый снапшот."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }
    }

    // --- 2. Диагностика (только когда есть проблемы) ---------------------
    DiagnoseCard {
      width: parent.width
      visible: root.showDiagnose
      diagnose: root.diagnose
      preview: root.preview
      foreground: root.fg
      accent: root.accent
      warning: Commons.Color.warning
      urgent: root.urgent
      muted: Commons.Color.muted
    }

    // --- 3. Сценарии: чипы над графом ------------------------------------
    PresetChips {
      width: parent.width
      visible: root.hasAgent || root.preview
      previewModel: root.presetsPreview
      foreground: root.fg
      accent: root.accent
      warning: Commons.Color.warning
      muted: Commons.Color.muted
    }

    // --- 4. Путь трафика: главный экран управления -----------------------
    NetworkMap {
      width: parent.width
      visible: root.hasAgent || root.preview
      netmap: root.netmap
      traffic: root.traffic
      profilesOverride: root.profilesOverride
      preview: root.preview
      refilterEnabled: root.refilterEnabled
      onPreviewToggle: root.previewToggle(kind)
      foreground: root.fg
      accent: root.accent
      warning: Commons.Color.warning
      urgent: root.urgent
      muted: Commons.Color.muted
    }

    // --- 5. Аварийно: одна красная кнопка --------------------------------
    PanicButton {
      width: parent.width
      visible: root.hasAgent || root.preview
      previewModel: root.panicPreview
      foreground: root.fg
      warning: Commons.Color.warning
      muted: Commons.Color.muted
    }
  }
}

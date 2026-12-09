// Компактные «Сценарии» на Главной (бывшие пресеты из настроек).
//
// Раньше сценарии жили большой карточкой в настройках с описаниями. Здесь —
// ряд чипов: один клик применяет сценарий (`preset.apply`), активный
// подсвечен, ручная правка помечена «✱». Описание сценария — плавающий
// tooltip поверх раскладки (не строка под рядом): высота панели при наведении
// не меняется.
//
// Источник в живом режиме — `preset.state` (список + активный снимок);
// в демо — previewModel {presets, active}. Ничего не пишет на диск само:
// запись делает агент по preset.apply.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  // Демо: { presets: [...], active: {...} } вместо запроса к агенту.
  property var previewModel: null

  property var presets: []
  property var active: ({})
  property bool busy: false
  property string busyId: ""
  property string notice: ""
  // Наведённый чип и его описание для плавающей подсказки (см. tip ниже).
  property Item tipChip: null
  property string tipText: ""

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hoverFill: Style.hoverFillFor(root.foreground, root.accent)
  readonly property color selectedFill: Style.selectedFillFor(root.foreground, root.accent)
  readonly property real tipGap: Style.space(6)
  readonly property real tipPadH: Style.space(10)
  readonly property real tipPadV: Style.space(7)

  // Подсказка рисуется поверх соседей по Column (граф стоит после чипов и
  // иначе перекрыл бы её). z меняет только порядок отрисовки, не раскладку.
  z: 1

  implicitHeight: column.implicitHeight
  implicitWidth: Style.space(280)

  Component.onCompleted: root.load()

  // Список сценариев пересобрали — ссылка на старый чип могла умереть.
  onPresetsChanged: {
    root.tipChip = null
    root.tipText = ""
  }

  Connections {
    target: Backend

    function onConnectedChanged() {
      if (Backend.connected && !root.preview && root.presets.length === 0) root.load()
    }
  }

  function load() {
    if (root.preview) {
      var source = root.previewModel
      root.presets = Array.isArray(source.presets) ? source.presets : []
      root.active = (source.active && typeof source.active === "object")
        ? source.active : ({})
      return
    }
    Backend.invoke("preset.state", {}, function(result, error) {
      if (error) {
        root.notice = error
        return
      }
      if (!result || result.ok === false) {
        root.notice = String((result && result.error) || "сценарии не получены")
        return
      }
      root.presets = Array.isArray(result.presets) ? result.presets : []
      root.active = (result.active && typeof result.active === "object")
        ? result.active : ({})
    })
  }

  function isActive(id) {
    return root.active.active === true && String(root.active.id || "") === String(id)
  }

  function presetTitle(item) {
    var title = String((item && item.title) || "")
    return title !== "" ? title : String((item && item.id) || "")
  }

  function apply(id) {
    if (root.busy || id === "") return
    root.notice = ""
    if (root.preview) {
      root.active = {
        id: String(id), active: true,
        changed: root.active.changed === true && String(root.active.id || "") === String(id),
        changed_keys: String(root.active.id || "") === String(id)
          ? (Array.isArray(root.active.changed_keys) ? root.active.changed_keys : []) : []
      }
      root.notice = "демо: сценарий «" + root.presetTitle(root.find(id)) + "» выбран"
      return
    }
    root.busy = true
    root.busyId = String(id)
    Backend.invoke("preset.apply", { id: String(id) }, function(result, error) {
      root.busy = false
      root.busyId = ""
      if (error) {
        root.notice = error
        return
      }
      if (result && result.ok === false) {
        root.notice = String(result.error || "сценарий не применён")
        return
      }
      var pending = !!(result && (result.pending_apply === true
                                  || result.requires_restart === true))
      root.active = { id: String(id), active: true, changed: false, changed_keys: [] }
      root.notice = pending
        ? "сценарий «" + root.presetTitle(root.find(id)) + "» сохранён, применится при перезапуске VPN"
        : "сценарий «" + root.presetTitle(root.find(id)) + "» применён"
    })
  }

  function find(id) {
    for (var i = 0; i < root.presets.length; i++) {
      if (String(root.presets[i].id || "") === String(id)) return root.presets[i]
    }
    return null
  }

  Column {
    id: column
    width: parent.width
    spacing: Style.space(6)

    Flow {
      id: flow
      width: parent.width
      spacing: Style.space(6)

      Repeater {
        model: root.presets

        delegate: Rectangle {
          id: chip
          required property var modelData
          required property int index
          readonly property bool on: root.isActive(chip.modelData.id)
          readonly property bool changed: chip.on && root.active.changed === true

          width: chipLabel.implicitWidth + Style.space(20)
          height: Style.space(26)
          radius: height / 2
          color: chip.on ? root.selectedFill
            : (chipHover.containsMouse ? root.hoverFill : "transparent")
          border.width: 1
          border.color: chip.on
            ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.5) : root.dim
          opacity: root.busy && root.busyId !== String(chip.modelData.id) ? 0.6 : 1

          Behavior on color { ColorAnimation { duration: Style.duration(120) } }

          Text {
            id: chipLabel
            anchors.centerIn: parent
            text: root.presetTitle(chip.modelData)
              + (chip.changed ? " ✱" : "")
              + (root.busyId === String(chip.modelData.id) ? " …" : "")
            textFormat: Text.PlainText
            color: chip.on ? root.accent : root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            font.bold: chip.on
          }

          MouseArea {
            id: chipHover
            anchors.fill: parent
            hoverEnabled: true
            cursorShape: Qt.PointingHandCursor
            onEntered: {
              root.tipChip = chip
              root.tipText = String(chip.modelData.hint || "")
            }
            onExited: if (root.tipChip === chip) {
              root.tipChip = null
              root.tipText = ""
            }
            onClicked: root.apply(String(chip.modelData.id || ""))
          }
        }
      }
    }

    // Результат применения сценария (редкое, по клику). Описание по
    // наведению сюда больше не попадает — для него плавающий tip.
    Text {
      width: parent.width
      visible: root.notice !== ""
      text: root.notice
      textFormat: Text.PlainText
      color: root.muted
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
      maximumLineCount: 2
      elide: Text.ElideRight
    }
  }

  // Плавающая подсказка сценария. Лежит прямо в root, вне Column, поэтому её
  // появление не меняет ни высоту ряда, ни implicitHeight — панель при
  // наведении не прыгает.
  Item {
    id: tip

    // Ширина текста считается отдельно (TextMetrics), чтобы не было
    // циклической зависимости «текст ↔ ширина окна».
    readonly property real maxWidth: Math.max(Style.space(140),
      Math.min(Style.space(260), root.width))
    readonly property real measured: tipMetrics.advanceWidth + root.tipPadH * 2
    readonly property real corner: Style.cornerRadius > 0 ? Style.space(7) : 0

    visible: root.tipChip !== null && root.tipText !== ""
    z: 100
    width: Math.min(tip.measured, maxWidth)
    height: tipLabel.implicitHeight + root.tipPadV * 2

    // Над чипом, если внутри root для подсказки есть место; иначе — под ним
    // (сверху подсказку срезал бы clip прокручиваемой области панели).
    // На ширину root: прижимаем к краям, длинный текст переносится.
    x: {
      if (!root.tipChip) return 0
      var p = root.tipChip.mapToItem(root, 0, 0)
      return Math.max(0, Math.min(p.x, root.width - tip.width))
    }
    y: {
      if (!root.tipChip) return 0
      var p = root.tipChip.mapToItem(root, 0, 0)
      var above = p.y - tip.height - root.tipGap
      return above >= 0 ? above : p.y + root.tipChip.height + root.tipGap
    }

    // Тень: тот же прямоугольник, сдвинутый вниз на 2px (порядок объявления
    // задаёт и порядок отрисовки — фон рисуется поверх тени).
    Rectangle {
      anchors.fill: parent
      anchors.topMargin: Style.space(2)
      radius: tip.corner
      color: Qt.rgba(0, 0, 0, 0.35)
    }

    Rectangle {
      anchors.fill: parent
      radius: tip.corner
      color: Commons.Color.tooltip.background
      border.width: 1
      border.color: Commons.Color.tooltip.border
    }

    Text {
      id: tipLabel
      anchors.left: parent.left
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      anchors.leftMargin: root.tipPadH
      anchors.rightMargin: root.tipPadH
      text: root.tipText
      textFormat: Text.PlainText
      color: Commons.Color.tooltip.text
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    TextMetrics {
      id: tipMetrics
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      text: root.tipText
    }
  }
}

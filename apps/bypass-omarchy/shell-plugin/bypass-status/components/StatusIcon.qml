// Иконка состояния по state.icon из снапшота агента (план 2.1).
//
// Рисуется на Canvas: щит + внутренний знак, без PNG и без шрифтовых иконок —
// глифы Nerd Font на разных темах отличаются, а форма должна читаться всегда.
// Уровни: ok / degraded / down / off / unknown. busy — вращающаяся дуга
// поверх щита; это индикатор занятости, а не отдельный таймер.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property string level: "unknown"
  property bool busy: false
  // Фоновые подборы: стратегии zapret (cyan) и сервера VPN (violet). Они
  // рисуются своим кольцом, а не busy-дугой, и не путаются с уровнями.
  // Если идут оба, приоритет у подбора стратегии.
  property bool tuning: false
  property bool vpnSelecting: false
  property real size: Style.space(16)

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color urgent: Commons.Color.urgent
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted
  // Цвет фона под иконкой: им рисуются внутренний знак и подложка спиннера.
  property color cutout: Commons.Color.background
  // Свои цвета активностей: cyan — подбор стратегии, violet — подбор сервера.
  property color tuningColor: Qt.rgba(0.25, 0.85, 0.85, 1)
  property color selectingColor: Qt.rgba(0.72, 0.45, 0.95, 1)

  readonly property bool activity: root.tuning || root.vpnSelecting

  implicitWidth: size
  implicitHeight: size

  readonly property color levelColor: {
    if (root.tuning) return root.tuningColor
    if (root.vpnSelecting) return root.selectingColor
    if (root.level === "ok") return root.accent
    if (root.level === "degraded") return root.warning
    if (root.level === "down") return root.urgent
    return root.muted
  }

  // Canvas принимает строки: цвет QML конвертируем вручную, без toString().
  function cssColor(value, alpha) {
    var a = alpha === undefined ? value.a : alpha
    return "rgba(" + Math.round(value.r * 255) + "," + Math.round(value.g * 255) + ","
      + Math.round(value.b * 255) + "," + a + ")"
  }

  onLevelChanged: shield.requestPaint()
  onSizeChanged: shield.requestPaint()
  onCutoutChanged: shield.requestPaint()
  onTuningChanged: { shield.requestPaint(); tuneRing.requestPaint() }
  onVpnSelectingChanged: shield.requestPaint()

  Canvas {
    id: shield
    anchors.fill: parent

    onPaint: {
      var ctx = getContext("2d")
      ctx.reset()
      var w = width
      var h = height
      if (w <= 0 || h <= 0) return

      var c = root.levelColor
      var solid = root.level === "ok" || root.level === "degraded" || root.level === "down"

      // Щит: верхняя кромка и скруглённое сужение к низу.
      ctx.beginPath()
      ctx.moveTo(w * 0.5, h * 0.05)
      ctx.lineTo(w * 0.88, h * 0.22)
      ctx.lineTo(w * 0.88, h * 0.5)
      ctx.bezierCurveTo(w * 0.88, h * 0.76, w * 0.68, h * 0.92, w * 0.5, h * 0.97)
      ctx.bezierCurveTo(w * 0.32, h * 0.92, w * 0.12, h * 0.76, w * 0.12, h * 0.5)
      ctx.lineTo(w * 0.12, h * 0.22)
      ctx.closePath()

      if (solid) {
        ctx.fillStyle = root.cssColor(c, 1)
        ctx.fill()
      } else {
        ctx.fillStyle = root.cssColor(c, 0.12)
        ctx.fill()
        ctx.lineWidth = Math.max(1, w * 0.07)
        ctx.strokeStyle = root.cssColor(c, 0.85)
        ctx.stroke()
      }

      // Внутренний знак: на заливке — цветом фона, на контуре — цветом уровня.
      var ink = solid ? root.cssColor(root.cutout, 1) : root.cssColor(c, 0.9)
      ctx.strokeStyle = ink
      ctx.fillStyle = ink
      ctx.lineWidth = Math.max(1.2, w * 0.1)
      ctx.lineCap = "round"
      ctx.lineJoin = "round"

      if (root.level === "ok") {
        ctx.beginPath()
        ctx.moveTo(w * 0.32, h * 0.5)
        ctx.lineTo(w * 0.45, h * 0.63)
        ctx.lineTo(w * 0.7, h * 0.36)
        ctx.stroke()
      } else if (root.level === "degraded") {
        ctx.beginPath()
        ctx.moveTo(w * 0.5, h * 0.3)
        ctx.lineTo(w * 0.5, h * 0.58)
        ctx.stroke()
        ctx.beginPath()
        ctx.arc(w * 0.5, h * 0.72, w * 0.055, 0, Math.PI * 2)
        ctx.fill()
      } else if (root.level === "down") {
        ctx.beginPath()
        ctx.moveTo(w * 0.36, h * 0.4)
        ctx.lineTo(w * 0.64, h * 0.68)
        ctx.moveTo(w * 0.64, h * 0.4)
        ctx.lineTo(w * 0.36, h * 0.68)
        ctx.stroke()
      } else if (root.level === "off") {
        ctx.beginPath()
        ctx.moveTo(w * 0.36, h * 0.54)
        ctx.lineTo(w * 0.64, h * 0.54)
        ctx.stroke()
      } else {
        ctx.beginPath()
        ctx.arc(w * 0.5, h * 0.53, w * 0.055, 0, Math.PI * 2)
        ctx.fill()
      }
    }
  }

  // busy-модификатор: дуга, вращающаяся вокруг своей оси. Подложка цветом
  // cutout отделяет её от щита.
  Item {
    id: spinner
    visible: root.busy
    width: root.size * 0.52
    height: width
    anchors.right: parent.right
    anchors.bottom: parent.bottom

    onVisibleChanged: if (!visible) spinner.rotation = 0

    Canvas {
      id: spinnerArc
      anchors.fill: parent
      onPaint: {
        var ctx = getContext("2d")
        ctx.reset()
        var s = Math.min(width, height)
        if (s <= 0) return
        var cx = s / 2
        var cy = s / 2
        var r = s * 0.3
        ctx.beginPath()
        ctx.arc(cx, cy, r * 1.55, 0, Math.PI * 2)
        ctx.fillStyle = root.cssColor(root.cutout, 0.92)
        ctx.fill()
        ctx.beginPath()
        ctx.arc(cx, cy, r, -Math.PI / 2, Math.PI * 0.9)
        ctx.strokeStyle = root.cssColor(root.accent, 1)
        ctx.lineWidth = Math.max(1.2, s * 0.14)
        ctx.lineCap = "round"
        ctx.stroke()
      }
    }

    RotationAnimation on rotation {
      from: 0
      to: 360
      duration: 900
      loops: Animation.Infinite
      running: root.busy
    }
  }

  // Подбор стратегии zapret: вращающееся пунктирное кольцо вокруг щита.
  // Отдельный рисунок (а не busy-дуга) — состояние штатное и не должно
  // выглядеть как «занято действием пользователя».
  Item {
    id: tuneRingItem
    anchors.fill: parent
    visible: root.tuning
    onVisibleChanged: if (!visible) rotation = 0

    Canvas {
      id: tuneRing
      anchors.fill: parent
      onPaint: {
        var ctx = getContext("2d")
        ctx.reset()
        var s = Math.min(width, height)
        if (s <= 0) return
        var cx = s / 2
        var cy = s / 2
        var r = s * 0.46
        ctx.strokeStyle = root.cssColor(root.tuningColor, 0.95)
        ctx.lineWidth = Math.max(1.2, s * 0.075)
        ctx.lineCap = "round"
        // Три коротких сегмента: при вращении читается как пунктирное кольцо.
        for (var i = 0; i < 3; i++) {
          var a0 = -Math.PI / 2 + i * (Math.PI * 2 / 3)
          ctx.beginPath()
          ctx.arc(cx, cy, r, a0, a0 + Math.PI * 0.34)
          ctx.stroke()
        }
      }
    }

    RotationAnimation on rotation {
      from: 0
      to: 360
      duration: 1600
      loops: Animation.Infinite
      running: root.tuning
    }
  }

  // Подбор сервера VPN: пульсирующее кольцо violet (расширяется и гаснет).
  // При одновременном подборе стратегии не рисуется — стратегия приоритетнее.
  Rectangle {
    id: selectPulse
    anchors.centerIn: parent
    width: parent.width * 0.86
    height: width
    radius: width / 2
    color: "transparent"
    border.width: Math.max(1, root.size * 0.08)
    border.color: root.selectingColor
    visible: root.vpnSelecting && !root.tuning
    opacity: 0.2

    SequentialAnimation on opacity {
      running: selectPulse.visible
      loops: Animation.Infinite
      NumberAnimation { to: 0.95; duration: 620; easing.type: Easing.OutCubic }
      NumberAnimation { to: 0.2; duration: 620; easing.type: Easing.InCubic }
    }
    SequentialAnimation on scale {
      running: selectPulse.visible
      loops: Animation.Infinite
      NumberAnimation { to: 1.18; duration: 620; easing.type: Easing.OutCubic }
      NumberAnimation { to: 0.94; duration: 620; easing.type: Easing.InCubic }
    }
  }
}

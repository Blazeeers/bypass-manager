// График трафика на Canvas (план 2.2, 6.3).
//
// Две ломаные из traffic.series: [ts, rx, tx]. Автомасштаб по максимуму за
// окно, но не ниже 64 КиБ/с — иначе шумовой хвост раздувает график. Никаких
// анимаций на кадр: перерисовка только по приходу нового snapshot.
import QtQuick
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var traffic: ({})

  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color muted: Commons.Color.muted

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g,
                                            root.foreground.b, 0.12)

  readonly property var series: (root.traffic && root.traffic.series)
    ? root.traffic.series : []
  readonly property real rxRate: root.traffic ? Number(root.traffic.rx || 0) : 0
  readonly property real txRate: root.traffic ? Number(root.traffic.tx || 0) : 0
  readonly property string iface: root.traffic ? String(root.traffic.iface || "") : ""

  // Минимум шкалы — 64 КиБ/с.
  readonly property real minScale: 65536
  readonly property real peak: {
    var value = root.minScale
    for (var i = 0; i < root.series.length; i++) {
      var point = root.series[i]
      if (!point) continue
      var rx = Number(point[1] || 0)
      var tx = Number(point[2] || 0)
      if (rx > value) value = rx
      if (tx > value) value = tx
    }
    return value
  }

  // Высота полотна: маленький график на карточке, большой — на вкладке «Трафик».
  property real plotHeight: Style.space(74)
  // Подписи «↓/↑/макс»: страница «Трафик» рисует свои крупные и выключает эти.
  property bool showLabels: true

  implicitHeight: (root.showLabels ? labels.implicitHeight + Style.space(6) : 0)
    + root.plotHeight
  implicitWidth: Style.space(280)

  function humanRate(bytes) {
    var value = Number(bytes || 0)
    if (!(value > 0)) return "0 Б/с"
    if (value >= 1048576) return (value / 1048576).toFixed(1) + " МиБ/с"
    if (value >= 1024) return Math.round(value / 1024) + " КиБ/с"
    return Math.round(value) + " Б/с"
  }

  function cssColor(value, alpha) {
    var a = alpha === undefined ? value.a : alpha
    return "rgba(" + Math.round(value.r * 255) + "," + Math.round(value.g * 255) + ","
      + Math.round(value.b * 255) + "," + a + ")"
  }

  onTrafficChanged: graph.requestPaint()
  onSeriesChanged: graph.requestPaint()
  onPeakChanged: graph.requestPaint()
  onWidthChanged: graph.requestPaint()
  onVisibleChanged: if (root.visible) graph.requestPaint()

  Row {
    id: labels
    width: parent.width
    height: root.showLabels ? implicitHeight : 0
    visible: root.showLabels
    spacing: Style.space(12)

    Text {
      id: rxLabel
      text: "↓ " + root.humanRate(root.rxRate)
      textFormat: Text.PlainText
      color: root.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      font.bold: true
    }

    Text {
      id: txLabel
      text: "↑ " + root.humanRate(root.txRate)
      textFormat: Text.PlainText
      color: root.warning
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }

    Text {
      width: Math.max(0, parent.width - parent.spacing * 2
                        - rxLabel.implicitWidth - txLabel.implicitWidth)
      text: (root.iface !== "" ? root.iface + " · " : "") + "макс " + root.humanRate(root.peak)
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      horizontalAlignment: Text.AlignRight
      elide: Text.ElideLeft
    }
  }

  Canvas {
    id: graph
    y: labels.implicitHeight + Style.space(6)
    width: parent.width
    height: root.plotHeight

    onPaint: {
      var ctx = getContext("2d")
      ctx.reset()
      var w = width
      var h = height
      if (w <= 0 || h <= 0) return

      var pad = Style.space(2)
      var plotH = Math.max(1, h - pad * 2)

      // Сетка: три горизонтали.
      ctx.strokeStyle = root.cssColor(root.hairline, 0.9)
      ctx.lineWidth = 1
      for (var g = 1; g <= 3; g++) {
        var gy = pad + plotH * g / 4
        ctx.beginPath()
        ctx.moveTo(0, gy)
        ctx.lineTo(w, gy)
        ctx.stroke()
      }

      var points = root.series
      var n = points.length
      if (n === 0) return

      function xAt(index) {
        return n <= 1 ? w / 2 : (index / (n - 1)) * w
      }
      function yAt(value) {
        return pad + plotH - (Math.min(value, root.peak) / root.peak) * plotH
      }

      // Заливка под входящим трафиком.
      ctx.beginPath()
      ctx.moveTo(xAt(0), h)
      for (var f = 0; f < n; f++) {
        ctx.lineTo(xAt(f), yAt(Number(points[f][1] || 0)))
      }
      ctx.lineTo(xAt(n - 1), h)
      ctx.closePath()
      ctx.fillStyle = root.cssColor(root.accent, 0.12)
      ctx.fill()

      // Линия rx.
      ctx.beginPath()
      for (var i = 0; i < n; i++) {
        var rx = Number(points[i][1] || 0)
        if (i === 0) ctx.moveTo(xAt(i), yAt(rx))
        else ctx.lineTo(xAt(i), yAt(rx))
      }
      ctx.strokeStyle = root.cssColor(root.accent, 0.95)
      ctx.lineWidth = 1.6
      ctx.lineJoin = "round"
      ctx.stroke()

      // Линия tx.
      ctx.beginPath()
      for (var j = 0; j < n; j++) {
        var tx = Number(points[j][2] || 0)
        if (j === 0) ctx.moveTo(xAt(j), yAt(tx))
        else ctx.lineTo(xAt(j), yAt(tx))
      }
      ctx.strokeStyle = root.cssColor(root.warning, 0.85)
      ctx.lineWidth = 1.2
      ctx.stroke()

      if (n === 1) {
        ctx.beginPath()
        ctx.arc(w / 2, yAt(Number(points[0][1] || 0)), 2, 0, Math.PI * 2)
        ctx.fillStyle = root.cssColor(root.accent, 1)
        ctx.fill()
      }
    }
  }
}

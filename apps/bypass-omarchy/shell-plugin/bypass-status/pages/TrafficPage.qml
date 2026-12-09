// Вкладка «Трафик»: детальная страница скорости, сумм и разбивки по путям.
//
// Источник — snapshot.traffic: {rx, tx, rx_total, tx_total, series, iface,
// updated}. Новые поля бэкенда поддерживаются с fallback:
//   * session_rx/session_tx — «за сеанс»; если их нет, показываем rx_total/
//     tx_total с честной подписью «с запуска»;
//   * day_rx/day_tx — «за сутки»; если их нет, блок не рисуется;
//   * by_path/channels — байты по direct/dpi/vpn; если их нет, показываем
//     список потоков-адресатов из netmap с их путями (без выдуманных цифр).
//
// Всё только чтение снапшота: ни запросов, ни таймеров. Большой график —
// тот же TrafficGraph, только с plotHeight крупнее и без мелких подписей.
import QtQuick
import qs.Commons
import qs.Commons as Commons
import "../components"

Item {
  id: root

  property var snapshot: ({})

  readonly property var snap: (root.snapshot && typeof root.snapshot === "object")
    ? root.snapshot : ({})
  readonly property var traffic: (root.snap.traffic && typeof root.snap.traffic === "object")
    ? root.snap.traffic : ({})
  readonly property var netmap: (root.snap.netmap && typeof root.snap.netmap === "object")
    ? root.snap.netmap : ({})

  readonly property string fontFamily: Style.font.family
  readonly property color fg: Commons.Color.foreground
  readonly property color accent: Commons.Color.accent
  readonly property color warning: Commons.Color.warning
  readonly property color urgent: Commons.Color.urgent
  readonly property color muted: Commons.Color.muted
  readonly property color dim: Qt.darker(root.fg, 1.55)
  readonly property color hairline: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.12)

  readonly property real rxRate: Number(root.traffic.rx || 0)
  readonly property real txRate: Number(root.traffic.tx || 0)
  readonly property string iface: String(root.traffic.iface || "")
  readonly property int updated: Number(root.traffic.updated || 0)

  // --- «за сеанс» и «за сутки» ------------------------------------------
  readonly property bool hasSession: root.traffic.session_rx != null
    || root.traffic.session_tx != null
  readonly property real sessionRx: root.hasSession
    ? Number(root.traffic.session_rx || 0) : Number(root.traffic.rx_total || 0)
  readonly property real sessionTx: root.hasSession
    ? Number(root.traffic.session_tx || 0) : Number(root.traffic.tx_total || 0)
  readonly property string sessionCaption: root.hasSession ? "за сеанс" : "с запуска"

  readonly property bool hasDay: root.traffic.day_rx != null
    || root.traffic.day_tx != null
  readonly property real dayRx: Number(root.traffic.day_rx || 0)
  readonly property real dayTx: Number(root.traffic.day_tx || 0)

  // --- разбивка по каналам ---------------------------------------------
  // Поддерживаем объект {direct:{rx,tx},...} и массив [{path,rx,tx}].
  readonly property var channelRows: root.buildChannels()
  // Есть ли настоящие байты по каналам: иначе показываем потоки из netmap.
  readonly property bool hasChannelBytes: {
    for (var i = 0; i < root.channelRows.length; i++) {
      if (root.channelRows[i].rx > 0 || root.channelRows[i].tx > 0) return true
    }
    return false
  }
  readonly property var flowRows: (root.netmap && Array.isArray(root.netmap.targets))
    ? root.netmap.targets : []
  readonly property string updatedText: {
    if (!(root.updated > 0)) return ""
    var minutes = Math.floor((Date.now() / 1000 - root.updated) / 60)
    if (minutes <= 0) return "обновлено только что"
    if (minutes < 60) return "обновлено " + minutes + " мин назад"
    return "обновлено " + Math.floor(minutes / 60) + " ч назад"
  }

  implicitHeight: column.implicitHeight

  function humanBytes(bytes) {
    var value = Number(bytes || 0)
    if (!(value > 0)) return "0 Б"
    if (value >= 1073741824) return (value / 1073741824).toFixed(2) + " ГиБ"
    if (value >= 1048576) return (value / 1048576).toFixed(1) + " МиБ"
    if (value >= 1024) return Math.round(value / 1024) + " КиБ"
    return Math.round(value) + " Б"
  }

  function humanRate(bytes) {
    var value = Number(bytes || 0)
    if (!(value > 0)) return "0 Б/с"
    if (value >= 1048576) return (value / 1048576).toFixed(1) + " МиБ/с"
    if (value >= 1024) return Math.round(value / 1024) + " КиБ/с"
    return Math.round(value) + " Б/с"
  }

  function normalizePath(value) {
    var text = String(value || "").toLowerCase()
    if (text === "proxy" || text === "vpn" || text === "tunnel" || text === "tun") return "vpn"
    if (text === "zapret" || text === "dpi" || text === "bypass") return "dpi"
    return "direct"
  }

  function pathColor(path) {
    if (path === "dpi") return root.warning
    if (path === "vpn") return root.accent
    return root.fg
  }

  function pathLabel(path) {
    if (path === "dpi") return "через обход DPI"
    if (path === "vpn") return "через VPN"
    return "напрямую"
  }

  function buildChannels() {
    var source = root.traffic.by_path !== undefined
      ? root.traffic.by_path : root.traffic.channels
    var rows = []
    if (Array.isArray(source)) {
      for (var i = 0; i < source.length; i++) {
        var item = source[i] || {}
        rows.push({
          path: root.normalizePath(item.path || item.channel),
          rx: Number(item.rx || 0),
          tx: Number(item.tx || 0)
        })
      }
      return rows
    }
    if (source && typeof source === "object") {
      var order = ["direct", "dpi", "vpn"]
      for (var k = 0; k < order.length; k++) {
        var entry = source[order[k]]
        if (!entry) continue
        if (typeof entry === "number") {
          rows.push({ path: order[k], rx: Number(entry), tx: 0 })
          continue
        }
        rows.push({
          path: root.normalizePath(entry.path || order[k]),
          rx: Number(entry.rx || 0),
          tx: Number(entry.tx || 0)
        })
      }
    }
    return rows
  }

  Column {
    id: column
    width: parent.width
    spacing: Style.space(10)

    // --- Скорость: крупно ------------------------------------------------
    Card {
      width: parent.width
      title: "Скорость"
      icon: "↕"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Row {
        id: speedRow
        width: parent.width
        spacing: Style.space(16)

        Column {
          width: Math.max(0, (speedRow.width - speedRow.spacing) / 2)
          spacing: 0

          Text {
            width: parent.width
            text: root.humanRate(root.rxRate)
            textFormat: Text.PlainText
            color: root.accent
            font.family: root.fontFamily
            font.pixelSize: Style.font.displayLarge
            font.bold: true
            elide: Text.ElideRight
          }

          Text {
            width: parent.width
            text: "↓ входящий"
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
        }

        Column {
          width: Math.max(0, (speedRow.width - speedRow.spacing) / 2)
          spacing: 0

          Text {
            width: parent.width
            text: root.humanRate(root.txRate)
            textFormat: Text.PlainText
            color: root.warning
            font.family: root.fontFamily
            font.pixelSize: Style.font.displayLarge
            font.bold: true
            elide: Text.ElideRight
          }

          Text {
            width: parent.width
            text: "↑ исходящий"
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
        }
      }

      Text {
        width: parent.width
        visible: text !== ""
        text: (root.iface !== "" ? root.iface + " · " : "") + root.updatedText
        textFormat: Text.PlainText
        color: root.muted
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        elide: Text.ElideRight
      }
    }

    // --- График: крупный -------------------------------------------------
    Card {
      width: parent.width
      title: "Динамика"
      icon: "∿"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      TrafficGraph {
        width: parent.width
        height: implicitHeight
        traffic: root.traffic
        plotHeight: Style.space(180)
        showLabels: false
        foreground: root.fg
        accent: root.accent
        warning: root.warning
        muted: root.muted
      }

      Row {
        width: parent.width
        spacing: Style.space(12)

        Text {
          width: Math.max(0, parent.width - legendTx.implicitWidth - parent.spacing)
          text: "— входящий"
          textFormat: Text.PlainText
          color: root.accent
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }

        Text {
          id: legendTx
          text: "— исходящий"
          textFormat: Text.PlainText
          color: root.warning
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }
      }
    }

    // --- Суммы: за сеанс / за сутки --------------------------------------
    Card {
      width: parent.width
      title: "Объём"
      icon: "∑"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Row {
        width: parent.width
        spacing: Style.space(8)

        Text {
          width: Style.space(96)
          text: root.sessionCaption
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
        }

        Text {
          width: Math.max(0, (parent.width - Style.space(96) - parent.spacing) / 2)
          text: "↓ " + root.humanBytes(root.sessionRx)
          textFormat: Text.PlainText
          color: root.fg
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          font.bold: true
          elide: Text.ElideRight
        }

        Text {
          width: Math.max(0, (parent.width - Style.space(96) - parent.spacing) / 2)
          text: "↑ " + root.humanBytes(root.sessionTx)
          textFormat: Text.PlainText
          color: root.fg
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          elide: Text.ElideRight
        }
      }

      Row {
        width: parent.width
        visible: root.hasDay
        spacing: Style.space(8)

        Text {
          width: Style.space(96)
          text: "за сутки"
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
        }

        Text {
          width: Math.max(0, (parent.width - Style.space(96) - parent.spacing) / 2)
          text: "↓ " + root.humanBytes(root.dayRx)
          textFormat: Text.PlainText
          color: root.fg
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          font.bold: true
          elide: Text.ElideRight
        }

        Text {
          width: Math.max(0, (parent.width - Style.space(96) - parent.spacing) / 2)
          text: "↑ " + root.humanBytes(root.dayTx)
          textFormat: Text.PlainText
          color: root.fg
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          elide: Text.ElideRight
        }
      }

      Text {
        width: parent.width
        visible: !root.hasSession
        text: "Точных границ сеанса агент пока не отдаёт — это накопительный счётчик с запуска."
        textFormat: Text.PlainText
        color: root.muted
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }

    // --- Разбивка по путям ----------------------------------------------
    Card {
      width: parent.width
      title: "По путям"
      icon: "⇄"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        visible: !root.hasChannelBytes
        text: root.flowRows.length > 0
          ? "Байтов по каналам агент пока не считает. Ниже — потоки и их текущий путь."
          : "Нет ни байтов по каналам, ни списка потоков."
        textFormat: Text.PlainText
        color: root.muted
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      // Настоящие байты по прямым/DPI/VPN.
      Repeater {
        model: root.hasChannelBytes ? root.channelRows : []

        delegate: Row {
          id: channelRow
          required property var modelData
          width: parent.width
          spacing: Style.space(8)

          Rectangle {
            width: Style.space(7)
            height: width
            radius: width / 2
            color: root.pathColor(channelRow.modelData.path)
            anchors.verticalCenter: parent.verticalCenter
          }

          Text {
            width: Style.space(120)
            text: root.pathLabel(channelRow.modelData.path)
            textFormat: Text.PlainText
            color: root.fg
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            elide: Text.ElideRight
            anchors.verticalCenter: parent.verticalCenter
          }

          Text {
            width: Math.max(0, channelRow.width - Style.space(7) - Style.space(120)
                              - channelRow.spacing * 2)
            text: "↓ " + root.humanBytes(channelRow.modelData.rx)
              + " · ↑ " + root.humanBytes(channelRow.modelData.tx)
            textFormat: Text.PlainText
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            elide: Text.ElideRight
            anchors.verticalCenter: parent.verticalCenter
          }
        }
      }

      // Потоки из netmap: путь и причина, без выдуманных объёмов.
      Repeater {
        model: !root.hasChannelBytes ? root.flowRows : []

        delegate: Row {
          id: flowRow
          required property var modelData
          width: parent.width
          spacing: Style.space(8)

          readonly property string path: root.normalizePath(flowRow.modelData.path)

          Rectangle {
            width: Style.space(7)
            height: width
            radius: width / 2
            color: root.pathColor(flowRow.path)
            anchors.verticalCenter: parent.verticalCenter
          }

          Text {
            width: Style.space(120)
            text: String(flowRow.modelData.label || flowRow.modelData.domain || "поток")
            textFormat: Text.PlainText
            color: root.fg
            font.family: root.fontFamily
            font.pixelSize: Style.font.bodySmall
            elide: Text.ElideRight
            anchors.verticalCenter: parent.verticalCenter
          }

          Text {
            width: Math.max(0, flowRow.width - Style.space(7) - Style.space(120)
                              - flowRow.spacing * 2)
            text: root.pathLabel(flowRow.path)
            textFormat: Text.PlainText
            color: root.pathColor(flowRow.path)
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            elide: Text.ElideRight
            anchors.verticalCenter: parent.verticalCenter
          }
        }
      }
    }
  }
}

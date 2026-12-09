// Связь QML-панели с агентом omavpn (Ф0).
//
// Транспорт — unix-socket агента, JSON-RPC 2.0, одна строка = один объект
// (план 3.4). Нативные JsonAdapter в Quickshell 0.3.2 нет, поэтому строки
// разбираются через JSON.parse в JS, а читаются через SplitParser.
//
// Почему два сокета, а не один: сервер, получив `events.watch`, уходит в
// поток событий и больше не читает запросы с этого соединения
// (lib/omavpn_core/api.py::_serve_events). Поэтому запросы (`status.snapshot`,
// действия) идут по rpcSocket, а подписка на события — по watchSocket.
//
// Фолбэк: если сокет агента недоступен (агент не запущен/старая установка),
// поднимается `omavpnctl watch` и те же NDJSON-события читаются из stdout.
// Никаких таймеров лечения/оптимизации/аудита здесь нет и быть не должно:
// это работа агента (план, Ф4).
pragma Singleton

import QtQuick
import Quickshell
import Quickshell.Io

QtObject {
  id: root

  // --- пути -------------------------------------------------------------
  // OMAVPN_SOCKET — прямой override; OMAVPN_ROOT — песочница (совпадает с
  // lib/omavpn_core/paths.py: <root>/.run/omavpn/agent.sock).
  property string socketPath: {
    var explicit = root._env("OMAVPN_SOCKET")
    if (explicit !== "") return explicit
    var sandbox = root._env("OMAVPN_ROOT")
    if (sandbox !== "") return sandbox + "/.run/omavpn/agent.sock"
    var runtime = root._env("XDG_RUNTIME_DIR")
    if (runtime !== "") return runtime + "/omavpn/agent.sock"
    // paths.runtime_dir() без XDG_RUNTIME_DIR кладёт сокет в state/run,
    // а не в /run/user/0: подставлять чужой uid нельзя.
    var state = root._env("XDG_STATE_HOME")
    if (state !== "") return state + "/omavpn/run/agent.sock"
    var home = root._env("HOME")
    if (home !== "") return home + "/.local/state/omavpn/run/agent.sock"
    return "/run/user/0/omavpn/agent.sock"
  }

  // OMAVPN_CTL — явный override. Дальше — установленный клиент
  // (~/.local/bin/omavpnctl: установщик кладёт его туда), а без HOME —
  // клиент из репозитория рядом с плагином (demo/spike). Прежний порядок
  // давал ~/.config/omarchy/bin/omavpnctl, которого в установке нет, и
  // fallback молча не запускался.
  property string ctlPath: {
    var explicit = root._env("OMAVPN_CTL")
    if (explicit !== "") return explicit
    var home = root._env("HOME")
    if (home !== "") return home + "/.local/bin/omavpnctl"
    var local = Qt.resolvedUrl("../../../bin/omavpnctl").toString()
    return local.indexOf("file://") === 0 ? decodeURIComponent(local.slice(7)) : local
  }

  // --- публичное состояние ---------------------------------------------
  // RPC сам по себе не означает, что панель получает свежие события.
  readonly property bool connected: root.watchSocket.connected || root.fallbackActive
  property var snapshot: ({})
  property string lastError: ""
  property var pending: ({})
  property int pendingCount: 0
  // Последние события по типам: traffic/health/audit/activity/job/notice.
  property var queues: ({})
  // Последнее job-событие отдельно: по нему Ф1 рисует busy/прогресс.
  property var job: null
  property int rev: 0
  // Источник данных: true — omavpnctl watch (сокет недоступен).
  property bool fallbackActive: false

  // --- настройки --------------------------------------------------------
  readonly property int queueLimit: 60
  // Базовый дедлайн для быстрых чтений. Долгие методы получают свой по
  // _timeoutFor(): 10 с не хватало на законные vpn.on/checks.run/updates.*,
  // панель показывала «агент не ответил» и разрешала повторный клик.
  readonly property int requestTimeoutMs: 10000
  readonly property int reconnectMs: 1500
  readonly property int fallbackCooldownMs: 5000

  // Дедлайны согласованы с таймаутами lib/omavpn_core (vpn.ACTION_TIMEOUT
  // 120 с, checks до 10×30 с, updater install до 900 с) плюс запас.
  function _timeoutFor(method) {
    var name = String(method || "")
    if (name === "updates.update_all" || name === "updates.update_component")
      return 960000
    if (name === "updates.check" || name === "updates.auto")
      return 120000
    // «Отключить всё» внутри зовёт vpn.off (до 120 с), затем юнит моста,
    // zapret (systemctl до 30 с) и пробу. Дефолтные 10 с давали ложный
    // «агент не ответил», пока агент продолжал выключение.
    if (name === "panic.disable_all")
      return 200000
    if (name === "checks.run" || name === "wizard.test"
        || name === "route.audit_apply" || name === "refilter.update")
      return 320000
    if (name === "wizard.vpn_setup")
      return 420000
    if (name === "wizard.dpi_plan")
      return 50000
    if (name === "wizard.dpi_prepare")
      return 180000
    if (name === "wizard.dpi_install")
      return 960000
    if (name === "profile.apply" || name === "profile.remove"
        || name === "preset.apply" || name === "route.set"
        || name === "route.unset" || name === "telegram.mode"
        || name === "refilter.on" || name === "refilter.off"
        || name === "zapret.rescan"
        || name === "vpn.on" || name === "vpn.off" || name === "vpn.restart"
        || name === "vpn.select")
      return 130000
    if (name === "zapret.start" || name === "zapret.stop"
        || name === "zapret.restart" || name === "tgws.start"
        || name === "tgws.restart")
      return 40000
    if (name === "transfer.import" || name === "history.get")
      return 30000
    return root.requestTimeoutMs
  }

  // --- служебное --------------------------------------------------------
  property bool _rpcUp: false
  property int _nextId: 0
  property double _lastFallbackAt: 0

  function _env(name) {
    var value = Quickshell.env(name)
    return (value === undefined || value === null) ? "" : String(value)
  }

  // --- RPC --------------------------------------------------------------
  property Socket rpcSocket: Socket {
    path: root.socketPath
    parser: SplitParser {
      onRead: function(line) { root._onRpcLine(line) }
    }
    onConnectionStateChanged: root._onRpcState()
    onError: function(error) { root._onSocketError(error) }
  }

  property Socket watchSocket: Socket {
    path: root.socketPath
    parser: SplitParser {
      onRead: function(line) { root._onWatchLine(line) }
    }
    onConnectionStateChanged: root._onWatchState()
    onError: root._startReconnect()
  }

  property Timer reconnectTimer: Timer {
    interval: root.reconnectMs
    repeat: true
    onTriggered: root._reconnect()
  }

  // Проверка дедлайнов запросов; не лечение и не опрос — только pending.
  property Timer timeoutTimer: Timer {
    interval: 500
    repeat: true
    running: root.pendingCount > 0
    onTriggered: root._expirePending()
  }

  // Фолбэк без сокета: stdout omavpnctl watch — тот же NDJSON.
  property Process fallbackWatch: Process {
    command: [root.ctlPath, "--socket", root.socketPath, "watch"]
    running: root.fallbackActive
    stdout: SplitParser {
      onRead: function(line) { root._onWatchLine(line) }
    }
    onExited: {
      if (root.fallbackActive) root.fallbackActive = false
      root._clearDisconnectedState()
      root._updateReconnect()
    }
  }

  Component.onCompleted: {
    root._startReconnect()
    root.rpcSocket.connected = true
    root.watchSocket.connected = true
  }

  // --- публичные методы -------------------------------------------------
  function invoke(method, params, callback) {
    if (!root._rpcUp) {
      const message = "агент недоступен: " + root.socketPath
      root.lastError = message
      if (callback) callback(null, message)
      return 0
    }
    var id = ++root._nextId
    var entry = {
      id: id,
      method: method,
      callback: callback || null,
      deadline: Date.now() + root._timeoutFor(method)
    }
    var map = {}
    for (const key in root.pending) map[key] = root.pending[key]
    map[String(id)] = entry
    root.pending = map
    root.pendingCount = Object.keys(map).length
    var request = { jsonrpc: "2.0", id: id, method: method }
    if (params !== undefined && params !== null) request.params = params
    root.rpcSocket.write(JSON.stringify(request) + "\n")
    root.rpcSocket.flush()
    return id
  }

  function requestStatus() {
    return root.invoke("status.snapshot", {}, function(result, error) {
      if (error) {
        root.lastError = error
        return
      }
      if (result && typeof result === "object") root._applyState(result, result.rev)
    })
  }

  // --- разбор строк -----------------------------------------------------
  function _onRpcLine(line) {
    var message = root._parse(line)
    if (!message) return
    if (message.id !== undefined && message.id !== null
        && ("result" in message || "error" in message)) {
      root._resolve(message)
      return
    }
    root._dispatch(message)
  }

  function _onWatchLine(line) {
    var message = root._parse(line)
    if (!message) return
    root._dispatch(message)
  }

  function _parse(line) {
    var text = String(line).trim()
    if (text === "") return null
    try {
      const message = JSON.parse(text)
      return (message && typeof message === "object") ? message : null
    } catch (e) {
      root.lastError = "битый JSON от агента: " + e.message
      return null
    }
  }

  function _dispatch(message) {
    if (message.method === "event" && message.params) {
      root._onEvent(message.params)
      return
    }
    if (message.type) root._onEvent(message)
  }

  function _resolve(message) {
    var key = String(message.id)
    var entry = root.pending[key]
    if (!entry) return
    var map = {}
    for (const id in root.pending) if (id !== key) map[id] = root.pending[id]
    root.pending = map
    root.pendingCount = Object.keys(map).length
    if (message.error) {
      const text = String(message.error.message || "ошибка RPC")
      root.lastError = text
      if (entry.callback) entry.callback(null, text)
      return
    }
    if (entry.callback) entry.callback(message.result, null)
  }

  function _onEvent(event) {
    var type = String(event.type || "")
    if (type === "") return
    if (type === "state" && event.state && typeof event.state === "object") {
      root._applyState(event.state, event.rev)
      return
    }
    var queues = {}
    for (const key in root.queues) queues[key] = root.queues[key]
    var list = queues[type] ? queues[type].slice() : []
    list.push(event)
    if (list.length > root.queueLimit) list = list.slice(list.length - root.queueLimit)
    queues[type] = list
    root.queues = queues
    if (type === "job") root.job = event
  }

  function _applyState(value, rev) {
    var nextRev = (rev !== undefined && rev !== null) ? Number(rev) : Number(value.rev || 0)
    if (nextRev < root.rev) return
    root.snapshot = value
    root.rev = nextRev
    root.lastError = ""
  }

  // --- соединение -------------------------------------------------------
  function _onRpcState() {
    root._rpcUp = root.rpcSocket.connected
    if (root._rpcUp) {
      root._stopFallback()
      root.requestStatus()
      root._updateReconnect()
      return
    }
    root._failAllPending("соединение с агентом потеряно")
    root._clearDisconnectedState()
    root._maybeStartFallback()
    root._updateReconnect()
  }

  function _onWatchState() {
    if (root.watchSocket.connected) {
      root._stopFallback()
      root.watchSocket.write('{"jsonrpc":"2.0","id":"watch","method":"events.watch"}\n')
      root.watchSocket.flush()
      // Добираем снимок после разрыва. Если RPC ещё нет, первый state
      // придёт по watch, а RPC запросит снимок при своём подключении.
      if (root._rpcUp) root.requestStatus()
    } else {
      root._clearDisconnectedState()
      root._maybeStartFallback()
    }
    root._updateReconnect()
  }

  function _clearDisconnectedState() {
    if (root._rpcUp || root.watchSocket.connected || root.fallbackActive) return
    root.snapshot = ({})
    root.rev = 0
    root.job = null
  }

  function _onSocketError(error) {
    // Код QLocalSocket в тексте не нужен пользователю: путь информативнее.
    root.lastError = "сокет агента недоступен: " + root.socketPath
    root._maybeStartFallback()
    root._startReconnect()
  }

  function _startReconnect() {
    if (!root.reconnectTimer.running) root.reconnectTimer.start()
  }

  function _updateReconnect() {
    if (root._rpcUp && root.watchSocket.connected) root.reconnectTimer.stop()
    else root._startReconnect()
  }

  function _reconnect() {
    if (!root._rpcUp) {
      // Target state уже true после неудачи — без toggle повторного connect нет
      // (см. docs Quickshell.Io/Socket).
      root.rpcSocket.connected = false
      root.rpcSocket.connected = true
    }
    if (!root.watchSocket.connected) {
      root.watchSocket.connected = false
      root.watchSocket.connected = true
    }
    root._updateReconnect()
  }

  // --- фолбэк через omavpnctl watch -------------------------------------
  function _maybeStartFallback() {
    if (root._rpcUp || root.watchSocket.connected || root.fallbackActive) return
    if (root.ctlPath === "") return
    var now = Date.now()
    if (root._lastFallbackAt > 0 && now - root._lastFallbackAt < root.fallbackCooldownMs) return
    root._lastFallbackAt = now
    root.fallbackActive = true
  }

  function _stopFallback() {
    if (root.fallbackActive) root.fallbackActive = false
  }

  // --- pending ----------------------------------------------------------
  function _expirePending() {
    var now = Date.now()
    var expired = []
    var map = {}
    for (const id in root.pending) {
      const entry = root.pending[id]
      if (entry.deadline <= now) expired.push(entry)
      else map[id] = entry
    }
    if (expired.length === 0) return
    root.pending = map
    root.pendingCount = Object.keys(map).length
    for (let i = 0; i < expired.length; i++) {
      const text = "агент не ответил на " + expired[i].method
      root.lastError = text
      if (expired[i].callback) expired[i].callback(null, text)
    }
  }

  function _failAllPending(message) {
    var entries = []
    for (const id in root.pending) entries.push(root.pending[id])
    if (entries.length === 0) return
    root.pending = ({})
    root.pendingCount = 0
    for (let i = 0; i < entries.length; i++) {
      if (entries[i].callback) entries[i].callback(null, message)
    }
  }
}

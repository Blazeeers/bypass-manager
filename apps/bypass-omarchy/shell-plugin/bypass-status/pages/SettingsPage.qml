// Вкладка «Настройки» (Ф5b): сценарии, поведение, тема, маршруты сервисов,
// перенос настроек и повторный запуск мастера.
//
// Источники: preset.state (список сценариев и активный снимок) и
// snapshot.intent (autoconnect/autoheal/quiet/theme/YouTube/Discord из
// state.json). Сценарий применяется через preset.apply — это единственный
// записывающий вызов страницы, который реализован в api.py.
//
// Сеттеры поведения (theme.set/autoconnect.set/autoheal.set/quiet.set) и
// youtube.via_vpn в api.py пока заглушка Ф7: страница их зовёт, значение
// держит локально, а на not_implemented честно пишет «ещё не поддерживается».
// TODO Ф7: отдельный discord.set в API не объявлен — Discord меняется только
// сценарием; когда появится, заменить локальную ветку setValue("discord_via").
//
// previewModel — демо-режим: {presets, active, settings} подставляются вместо
// invoke, правки меняют только локальные значения. Агент и файлы не трогаются.
import QtQuick
import QtQuick.Controls
import qs.Commons
import qs.Commons as Commons
import "../components"

Item {
  id: root

  property var snapshot: ({})
  // Демо-данные VPN для секции «VPN» в настройках.
  property var vpnPreview: null
  // { presets: [...], active: {...}, settings: {...} } — демо вместо агента.
  property var previewModel: null

  // «Пройти заново»: панель открывает Wizard; сброс состояния — здесь.
  signal wizardRequested()

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property var model: root.preview ? root.previewModel : ({})
  readonly property var snap: (root.snapshot && typeof root.snapshot === "object")
    ? root.snapshot : ({})
  readonly property var intent: (root.snap.intent && typeof root.snap.intent === "object")
    ? root.snap.intent : ({})

  // Локальные значения поверх snapshot.intent и снимка сценария.
  property var values: ({})
  property var presetList: []
  property var activePreset: ({})
  property string notice: ""
  property string loadError: ""
  property bool presetBusy: false
  property string busyPreset: ""

  // Перенос настроек.
  property string transferText: ""
  property bool transferBusy: false
  property var transferReport: null
  // Экспорт с адресом подписки: это ключ доступа, поэтому только явным
  // тумблером и с предупреждением рядом.
  property bool transferSecrets: false
  // Предпросмотр импорта: разбор на клиенте до записи и подтверждение.
  property bool importConfirm: false
  property var importPreview: null
  // Точный payload, который пользователь подтвердил в предпросмотре.
  property string importPayload: ""

  // Удаление (Ф7b): только план, никаких удалений.
  property bool uninstallWithSettings: false
  property bool uninstallBusy: false
  property bool uninstallConfirm: false
  property var uninstallPlan: null
  property string uninstallError: ""

  // Мастер: сброс прогресса только после подтверждения. Ответ wizard.reset
  // кладём в override, чтобы строка не показывала старый прогресс.
  property bool wizardConfirm: false
  property var wizardOverride: null

  readonly property int sectionCount: 8

  readonly property string fontFamily: Style.font.family
  readonly property color fg: Commons.Color.foreground
  readonly property color accent: Commons.Color.accent
  readonly property color urgent: Commons.Color.urgent
  readonly property color warning: Commons.Color.warning
  readonly property color muted: Commons.Color.muted
  readonly property color dim: Qt.darker(root.fg, 1.55)
  readonly property color hairline: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.12)
  readonly property color hoverFill: Style.hoverFillFor(root.fg, root.accent)
  readonly property color selectedFill: Style.selectedFillFor(root.fg, root.accent)

  readonly property var themeModel: [
    { value: "auto", label: "Авто" },
    { value: "light", label: "Светлая" },
    { value: "dark", label: "Тёмная" }
  ]
  readonly property var youtubeModel: [
    { value: false, label: "DPI" },
    { value: true, label: "VPN" }
  ]
  readonly property var discordModel: [
    { value: "zapret", label: "DPI" },
    { value: "vpn", label: "VPN" }
  ]

  implicitHeight: column.implicitHeight

  Component.onCompleted: root.load()

  Connections {
    target: Backend

    function onConnectedChanged() {
      if (Backend.connected && !root.preview) root.loadPresetState()
    }
  }

  // --- данные -----------------------------------------------------------
  function load() {
    root.loadError = ""
    if (root.preview) {
      root.applyPreview()
      return
    }
    root.loadPresetState()
  }

  function applyPreview() {
    var source = root.model
    root.presetList = Array.isArray(source.presets) ? source.presets : []
    root.activePreset = (source.active && typeof source.active === "object")
      ? source.active : ({})
    var settings = (source.settings && typeof source.settings === "object")
      ? source.settings : ({})
    var map = {}
    for (const key in settings) map[key] = settings[key]
    root.values = map
    // Демо сразу показывает план удаления: так проверяется вёрстка списка,
    // а кнопка остаётся рабочей. В живом режиме план появляется только по ней.
    if (source.uninstall && typeof source.uninstall === "object") {
      root.uninstallPlan = source.uninstall
    }
    console.log("SettingsPage preview: presets=" + root.presetList.length
      + " active=" + String(root.activePreset.id || "")
      + " sections=" + root.sectionCount)
  }

  function loadPresetState() {
    root.loadError = ""
    Backend.invoke("preset.state", {}, function(result, error) {
      if (error) {
        root.loadError = error
        return
      }
      if (result && result.ok === false) {
        root.loadError = String(result.error || "сценарии не получены")
        return
      }
      if (!result || typeof result !== "object") return
      root.presetList = Array.isArray(result.presets) ? result.presets : []
      root.activePreset = (result.active && typeof result.active === "object")
        ? result.active : ({})
    })
  }

  function defaultOf(key) {
    if (key === "autoconnect") return false
    if (key === "autoheal") return true
    if (key === "quiet") return true
    if (key === "theme") return "auto"
    if (key === "youtube_via_vpn") return false
    if (key === "discord_via") return "zapret"
    if (key === "routing_mode") return "normal"
    if (key === "blocked_list_enabled") return true
    return undefined
  }

  // Порядок: локальная правка → снимок сценария → intent из state.json.
  function settingValue(key, fallback) {
    if (root.values[key] !== undefined) return root.values[key]
    var activeValues = (root.activePreset && typeof root.activePreset === "object")
      ? root.activePreset.values : null
    if (activeValues && activeValues[key] !== undefined) return activeValues[key]
    if (root.intent[key] !== undefined) return root.intent[key]
    return fallback
  }

  function keyLabel(key) {
    if (key === "routing_mode") return "маршруты"
    if (key === "youtube_via_vpn") return "YouTube"
    if (key === "blocked_list_enabled") return "список заблокированных"
    if (key === "discord_via") return "Discord"
    return String(key)
  }

  function wizardStepLabel(id) {
    if (id === "transfer") return "перенос настроек"
    if (id === "components") return "компоненты"
    if (id === "vpn") return "VPN и подписка"
    if (id === "telegram") return "Telegram"
    if (id === "profiles") return "профили"
    if (id === "strategy") return "стратегия"
    if (id === "verify") return "проверки"
    if (id === "autostart") return "автозапуск"
    if (id === "done") return "завершён"
    return id !== "" ? String(id) : "не начат"
  }

  // --- производные тексты -----------------------------------------------
  readonly property string presetSummary: {
    var routing = String(root.settingValue("routing_mode", "normal"))
    var routes = routing === "all" ? "весь трафик через VPN" : "обычные правила"
    var youtube = root.settingValue("youtube_via_vpn", true) === true
      ? "YouTube через VPN" : "YouTube через обход DPI"
    var blocked = root.settingValue("blocked_list_enabled", true) === true
      ? "список заблокированных включён" : "список заблокированных выключен"
    var discord = String(root.settingValue("discord_via", "zapret")) === "vpn"
      ? "Discord через VPN" : "Discord через обход DPI"
    return routes + " · " + youtube + " · " + blocked + " · " + discord
  }

  readonly property string changedText: {
    var keys = (root.activePreset && Array.isArray(root.activePreset.changed_keys))
      ? root.activePreset.changed_keys : []
    if (keys.length === 0) return ""
    var names = []
    for (let i = 0; i < keys.length; i++) names.push(root.keyLabel(keys[i]))
    return "изменено вручную: " + names.join(", ")
  }

  readonly property string wizardSummary: {
    if (root.preview && root.model.wizard && typeof root.model.wizard === "object") {
      let w = root.model.wizard
      return w.needed === true
        ? "мастер ждёт шага: " + root.wizardStepLabel(String(w.step || ""))
        : "мастер " + root.wizardStepLabel(String(w.step || ""))
    }
    var state = root.wizardOverride !== null ? root.wizardOverride : root.snap.wizard
    if (!state || typeof state !== "object")
      return root.preview ? "мастер ещё не запускался" : "состояние мастера пока неизвестно"
    if (state.needed === true)
      return "мастер ждёт шага: " + root.wizardStepLabel(String(state.step || ""))
    return "мастер " + root.wizardStepLabel(String(state.step || ""))
  }

  function shortList(list, limit) {
    var items = Array.isArray(list) ? list : []
    var count = limit || 6
    var shown = items.slice(0, count)
    var text = shown.join(", ")
    if (items.length > shown.length) text += " и ещё " + (items.length - shown.length)
    return text
  }

  readonly property string reportText: {
    var r = root.transferReport
    if (!r || typeof r !== "object") return ""
    if (r.ok === false) return "Импорт не применён: " + String(r.error || "ошибка")
      + (r.hint ? " — " + String(r.hint) : "")
    var applied = Array.isArray(r.applied) ? r.applied : []
    var skipped = Array.isArray(r.skipped) ? r.skipped : []
    var dropped = Array.isArray(r.dropped) ? r.dropped : []
    var text = "Применено: " + applied.length
    if (applied.length > 0) text += " (" + root.shortList(applied) + ")"
    text += " · пропущено: " + skipped.length
    if (skipped.length > 0) text += " (" + root.shortList(skipped) + ")"
    text += " · отброшено: " + dropped.length
    if (r.backup) text += "\nБэкап: " + String(r.backup)
    return text
  }

  // Текст подтверждения импорта: сколько ключей и какие затронуты.
  readonly property string importConfirmText: {
    var p = root.importPreview
    if (!p || p.ok !== true) return ""
    var keys = Array.isArray(p.applied) ? p.applied : []
    var text = "Импортировать настройки: ключей " + keys.length
    if (keys.length > 0) text += " (" + root.shortList(keys) + ")"
    text += "?\nБэкап текущих настроек будет создан, если импорт что-то изменит."
    return text
  }

  // Подтверждение удаления: сколько файлов, что с настройками и почему.
  readonly property string uninstallConfirmText: {
    var plan = root.uninstallPlan
    if (!plan || typeof plan !== "object") return "План удаления не получен."
    var files = Array.isArray(plan.files) ? plan.files : []
    var text = "Будет снято файлов: " + files.length + "."
    if (root.uninstallWithSettings) {
      var settings = (plan.settings && typeof plan.settings === "object")
        ? plan.settings : ({})
      if (settings.remove === true) {
        var dirs = Array.isArray(settings.dirs) ? settings.dirs : []
        text += "\nНастройки будут удалены: "
          + (dirs.length > 0 ? dirs.join(", ") : "каталогов нет")
      } else {
        text += "\nНастройки не будут тронуты: "
          + String(settings.reason || "причина не указана")
      }
    } else {
      text += " Общие настройки сохранятся."
    }
    return text + "\nДействие необратимо."
  }

  function findPreset(id) {
    for (let i = 0; i < root.presetList.length; i++) {
      if (String(root.presetList[i].id || "") === String(id)) return root.presetList[i]
    }
    return null
  }

  function presetTitle(id) {
    var names = { just: "Просто работает", max: "Максимум" }
    var item = root.findPreset(id)
    if (item && item.title) return String(item.title)
    return names[String(id)] || String(id)
  }

  function presetStatus(item) {
    var id = String(item.id || "")
    if (root.busyPreset === id) return "применяю…"
    if (root.activePreset.active !== true) return ""
    if (String(root.activePreset.id || "") !== id) return ""
    if (root.activePreset.changed === true) return "изменён вручную"
    return "активен"
  }

  // --- сценарии ---------------------------------------------------------
  function applyPreset(id) {
    if (root.presetBusy || id === "") return
    root.notice = ""
    root.loadError = ""
    var item = root.findPreset(id)
    if (item === null) return
    if (root.preview) {
      var presetValues = (item.values && typeof item.values === "object") ? item.values : {}
      var map = {}
      for (const key in root.values) map[key] = root.values[key]
      for (const key in presetValues) map[key] = presetValues[key]
      root.values = map
      root.activePreset = {
        id: String(id),
        active: true,
        changed: false,
        changed_keys: [],
        values: presetValues
      }
      root.notice = "демо: сценарий «" + root.presetTitle(id) + "» выбран"
      return
    }
    root.presetBusy = true
    root.busyPreset = String(id)
    Backend.invoke("preset.apply", { id: String(id) }, function(result, error) {
      root.presetBusy = false
      root.busyPreset = ""
      if (error) {
        root.loadError = error
        return
      }
      if (result && result.ok === false) {
        root.loadError = String(result.error || "сценарий не применён")
        return
      }
      var pending = !!(result && (result.pending_apply === true
                                  || result.requires_restart === true))
      root.notice = pending
        ? "сценарий «" + root.presetTitle(id) + "» сохранён, применится при перезапуске VPN"
        : "сценарий «" + root.presetTitle(id) + "» применён"
      // Значения придут из свежего preset.state, локальные правки поверх — нет.
      root.values = ({})
      root.loadPresetState()
    })
  }

  // --- отдельные настройки ----------------------------------------------
  function restoreValue(key, hadPrevious, previous) {
    var map = {}
    for (const name in root.values) map[name] = root.values[name]
    if (hadPrevious) map[key] = previous
    else delete map[key]
    root.values = map
  }

  function setValue(key, value) {
    var method = ""
    var params = {}
    if (key === "theme") {
      method = "theme.set"
      params = { value: String(value) }
    } else if (key === "autoconnect" || key === "autoheal" || key === "quiet") {
      method = key + ".set"
      params = { value: value === true }
    } else if (key === "youtube_via_vpn") {
      method = "youtube.via_vpn"
      params = { value: value === true }
    } else {
      // TODO Ф7: discord.set в API нет; список заблокированных меняет сценарий.
      root.notice = "«" + root.keyLabel(key) + "» пока меняется только сценарием (Ф7)"
      return
    }

    // Значение запоминаем до правки: при отказе агента вернём прежнее.
    var hadPrevious = Object.prototype.hasOwnProperty.call(root.values, key)
    var previous = root.values[key]
    var map = {}
    for (const name in root.values) map[name] = root.values[name]
    map[key] = value
    root.values = map
    root.notice = ""
    if (root.preview) {
      root.notice = "демо: " + root.keyLabel(key) + " → " + String(value)
      return
    }

    Backend.invoke(method, params, function(result, error) {
      if (error) {
        root.restoreValue(key, hadPrevious, previous)
        root.notice = "не сохранено: " + root.keyLabel(key) + " — " + String(error)
        return
      }
      if (result && result.ok === false) {
        root.restoreValue(key, hadPrevious, previous)
        var reason = result.error || result.reason || result.hint
        root.notice = "не сохранено: " + root.keyLabel(key)
          + (reason ? " — " + String(reason) : "")
        return
      }
      root.notice = "сохранено: " + root.keyLabel(key)
    })
  }

  // --- перенос ----------------------------------------------------------
  function currentSettings() {
    var settings = {}
    var keys = ["autoconnect", "autoheal", "quiet", "theme", "youtube_via_vpn",
                "discord_via", "routing_mode", "blocked_list_enabled"]
    for (let i = 0; i < keys.length; i++) {
      settings[keys[i]] = root.settingValue(keys[i], root.defaultOf(keys[i]))
    }
    return settings
  }

  // Сбросить подтверждение импорта: текст изменился или импорт уже отправлен.
  function invalidateImportConfirmation(message) {
    var had = root.importConfirm || root.importPreview !== null
      || root.importPayload !== ""
    root.importConfirm = false
    root.importPreview = null
    root.importPayload = ""
    if (had && message) root.notice = message
  }

  function setTransferText(value) {
    root.transferText = String(value || "")
    // Экспорт/очистка не должны оставлять висящее подтверждение.
    root.invalidateImportConfirmation("")
    transferArea.text = root.transferText
  }

  function exportSettings() {
    if (root.transferBusy) return
    root.transferReport = null
    root.notice = ""
    if (root.preview) {
      var sample = {
        version: 1,
        app: "omavpn",
        exported_at: Math.floor(Date.now() / 1000),
        secrets_included: root.transferSecrets,
        settings: root.currentSettings()
      }
      root.setTransferText(JSON.stringify(sample, null, 2))
      root.notice = "демо: экспорт готов — текст можно скопировать"
      return
    }
    root.transferBusy = true
    Backend.invoke("transfer.export", { include_secrets: root.transferSecrets },
                   function(result, error) {
      root.transferBusy = false
      if (error) {
        root.notice = error
        return
      }
      if (result && result.ok === false) {
        root.notice = String(result.error || "экспорт не удался")
          + (result.hint ? " — " + String(result.hint) : "")
        return
      }
      root.setTransferText(JSON.stringify(result, null, 2))
      root.notice = "экспорт готов: скопируйте текст или сохраните в файл"
      if (result && result.secrets_included === true) {
        root.notice += "; в файле адрес подписки — это ключ доступа, "
          + "храните его как секрет"
      }
      var warnings = (result && Array.isArray(result.warnings)) ? result.warnings : []
      if (warnings.length > 0) {
        root.notice += "; " + warnings.join("; ")
      }
    })
  }

  // Настоящий объект: null и массивы тоже проходят typeof === "object",
  // а Object.keys(null) роняет страницу. JSON.parse("null") — валидный JSON.
  function isPlainObject(value) {
    return value !== null && typeof value === "object" && !Array.isArray(value)
  }

  function previewImport(payload) {
    var parsed = null
    try {
      parsed = JSON.parse(payload)
    } catch (e) {
      return { ok: false, error: "invalid_json" }
    }
    if (!root.isPlainObject(parsed))
      return { ok: false, error: "not_object" }
    if (!root.isPlainObject(parsed.settings))
      return { ok: false, error: "missing_settings" }
    // Пустой объект — не перенос настроек: подтверждать нечего.
    var keys = Object.keys(parsed.settings)
    if (keys.length === 0)
      return { ok: false, error: "empty_settings" }
    return {
      ok: true,
      applied: keys,
      skipped: [],
      dropped: [],
      backup: "",
      changed: true
    }
  }

  // Первый клик «Импорт»: разбор на клиенте и подтверждение, без записи.
  function requestImport() {
    if (root.transferBusy) return
    root.transferReport = null
    root.invalidateImportConfirmation("")
    root.notice = ""
    var payload = String(root.transferText || "")
    if (payload.trim() === "") {
      root.notice = "вставьте JSON файла переноса"
      return
    }
    var preview = root.previewImport(payload)
    root.importPreview = preview
    if (preview.ok !== true) {
      var message = "нужен объект settings"
      if (preview.error === "invalid_json") message = "файл не является JSON"
      else if (preview.error === "not_object") message = "файл не подходит: нужен объект"
      else if (preview.error === "empty_settings") message = "файл не подходит: settings пуст"
      root.notice = message
      return
    }
    if (root.preview) {
      root.transferReport = preview
      root.notice = "демо: импорт разобран"
      return
    }
    // Подтверждаем ровно этот текст: правка поля сбросит подтверждение.
    root.importPayload = payload
    root.importConfirm = true
  }

  function confirmImport() {
    root.importConfirm = false
    root.importSettings()
  }

  function cancelImport() {
    root.invalidateImportConfirmation("")
  }

  function importSettings() {
    if (root.transferBusy) return
    root.transferReport = null
    root.notice = ""
    root.importConfirm = false
    // Отправляем подтверждённый payload, а не текущее содержимое поля.
    var payload = String(root.importPayload || "")
    root.importPayload = ""
    if (payload.trim() === "") {
      root.notice = "подтверждение устарело — нажмите «Импорт» снова"
      return
    }
    if (root.preview) {
      root.transferReport = root.previewImport(payload)
      root.notice = root.transferReport.ok === true
        ? "демо: импорт разобран" : "демо: файл не подходит"
      return
    }
    root.transferBusy = true
    Backend.invoke("transfer.import", { payload: payload }, function(result, error) {
      root.transferBusy = false
      if (error) {
        root.notice = error
        return
      }
      root.transferReport = result || ({ ok: false, error: "пустой ответ" })
      var pending = !!(result && (result.pending_apply === true
                                  || result.requires_restart === true))
      root.notice = (result && result.ok === true)
        ? "импорт разобран — смотрите отчёт" : "импорт не применён"
      if (pending) {
        root.notice += "; текущий туннель работает по прежним правилам — "
          + "изменение применится при перезапуске VPN"
      }
      if (result && result.ok === true && result.changed === true) {
        root.values = ({})
        root.loadPresetState()
      }
      root.importPreview = null
      root.importPayload = ""
    })
  }

  function clearTransfer() {
    root.transferReport = null
    root.notice = ""
    root.setTransferText("")
  }

  // --- удаление -------------------------------------------------------
  function setUninstallWithSettings(value) {
    root.uninstallWithSettings = value === true
  }

  function requestUninstall() {
    if (root.uninstallBusy) return
    root.uninstallError = ""
    root.uninstallConfirm = false
    if (root.preview) {
      root.uninstallConfirm = true
      return
    }
    // Сначала план (read-only): без него подтверждения нет.
    root.uninstallPlan = null
    root.uninstallBusy = true
    Backend.invoke("app.uninstall_plan",
                   { with_settings: root.uninstallWithSettings },
      function(result, error) {
        root.uninstallBusy = false
        if (error) {
          root.uninstallError = error
          return
        }
        if (!result || typeof result !== "object" || result.ok === false) {
          root.uninstallError = "план удаления не получен"
            + (result && result.error ? ": " + String(result.error) : "")
          return
        }
        root.uninstallPlan = result
        root.uninstallConfirm = true
      })
  }

  function cancelUninstall() {
    root.uninstallConfirm = false
  }

  function runUninstall() {
    root.uninstallConfirm = false
    root.uninstallBusy = true
    root.uninstallError = ""
    root.notice = ""
    if (root.preview) {
      root.uninstallBusy = false
      root.notice = "демо: удаление не выполняется"
      return
    }
    Backend.invoke("app.uninstall", { with_settings: root.uninstallWithSettings },
      function(result, error) {
        root.uninstallBusy = false
        if (error) { root.uninstallError = error; return }
        if (!result || result.ok === false) {
          root.uninstallError = "удаление не удалось"
            + (result && result.error ? ": " + String(result.error) : "")
          return
        }
        var removed = Array.isArray(result.removed) ? result.removed.length : 0
        var skipped = Array.isArray(result.skipped) ? result.skipped.length : 0
        root.uninstallPlan = null
        root.notice = "удалено: " + removed + " · пропущено: " + skipped
      })
  }

  // --- мастер -----------------------------------------------------------
  function requestWizard() {
    root.notice = ""
    root.loadError = ""
    root.wizardConfirm = true
  }

  function cancelWizard() {
    root.wizardConfirm = false
  }

  function applyWizardStatus(result) {
    if (!result || typeof result !== "object") return false
    if (result.wizard && typeof result.wizard === "object") {
      root.wizardOverride = result.wizard
      return true
    }
    if (result.step !== undefined) {
      root.wizardOverride = {
        needed: result.needed === true,
        step: String(result.step || "")
      }
      return true
    }
    return false
  }

  function runWizard() {
    root.wizardConfirm = false
    root.notice = ""
    root.loadError = ""
    if (root.preview) {
      root.wizardRequested()
      return
    }
    Backend.invoke("wizard.reset", {}, function(result, error) {
      if (error) {
        root.notice = error
        return
      }
      if (!result || typeof result !== "object" || result.ok === false) {
        root.notice = (result && result.error)
          ? String(result.error) : "мастер не сброшен"
        return
      }
      if (!root.applyWizardStatus(result)) {
        // Ответ без состояния — перечитываем статус, чтобы строка не врала.
        Backend.invoke("wizard.status", {}, function(status, statusError) {
          if (!statusError) root.applyWizardStatus(status)
        })
      }
      root.wizardRequested()
    })
  }

  // --- кнопка -----------------------------------------------------------
  component ActionButton: Rectangle {
    id: action
    property string label: ""
    property bool primary: false
    signal activated()

    implicitWidth: Math.max(Style.space(76),
                            actionLabel.implicitWidth + Style.space(18))
    implicitHeight: Style.space(26)
    width: implicitWidth
    height: implicitHeight
    radius: Style.cornerRadius > 0 ? Style.space(7) : 0
    color: action.primary
      ? Style.selectedFillFor(Commons.Color.foreground, Commons.Color.accent)
      : (actionHover.containsMouse && action.enabled
         ? Style.hoverFillFor(Commons.Color.foreground, Commons.Color.accent)
         : "transparent")
    border.width: action.primary ? 0 : 1
    border.color: Qt.rgba(Commons.Color.foreground.r, Commons.Color.foreground.g,
                          Commons.Color.foreground.b, 0.16)
    opacity: action.enabled ? 1 : 0.5

    Behavior on color { ColorAnimation { duration: Style.duration(120) } }

    Text {
      id: actionLabel
      anchors.centerIn: parent
      text: action.label
      textFormat: Text.PlainText
      color: action.primary ? Commons.Color.accent : Commons.Color.foreground
      font.family: Style.font.family
      font.pixelSize: Style.font.bodySmall
      font.bold: action.primary
    }

    MouseArea {
      id: actionHover
      anchors.fill: parent
      enabled: action.enabled
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: action.activated()
    }
  }

  // --- разметка ---------------------------------------------------------
  Column {
    id: column
    width: parent.width
    spacing: Style.space(10)

    // --- VPN -----------------------------------------------------------
    // Управление подключением и серверами перенесено с Главной сюда.
    VpnCard {
      width: parent.width
      vpn: root.snap.vpn || ({})
      previewModel: root.preview ? root.vpnPreview : null
    }

    // --- поведение -----------------------------------------------------
    Card {
      width: parent.width
      title: "Поведение"
      icon: "⚙"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      SettingRow {
        width: parent.width
        title: "Автоподключение"
        subtitle: "Поднимать VPN при входе в систему"
        toggle: true
        checked: root.settingValue("autoconnect", false) === true
        foreground: root.fg
        accent: root.accent
        muted: root.muted
        onChanged: function(value) { root.setValue("autoconnect", value === true) }
      }

      SettingRow {
        width: parent.width
        title: "Самолечение"
        subtitle: "Перезапускать туннель, если проверки упали"
        toggle: true
        checked: root.settingValue("autoheal", true) === true
        foreground: root.fg
        accent: root.accent
        muted: root.muted
        onChanged: function(value) { root.setValue("autoheal", value === true) }
      }

      SettingRow {
        width: parent.width
        title: "Тихий режим"
        subtitle: "Не показывать уведомления о лечении"
        toggle: true
        checked: root.settingValue("quiet", true) === true
        foreground: root.fg
        accent: root.accent
        muted: root.muted
        onChanged: function(value) { root.setValue("quiet", value === true) }
      }
    }

    // --- тема ----------------------------------------------------------
    Card {
      width: parent.width
      title: "Тема"
      icon: "◐"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      SettingRow {
        width: parent.width
        title: "Оформление"
        subtitle: "Тема панели поверх темы Omarchy"
        controlWidth: Style.space(160)
        foreground: root.fg
        accent: root.accent

        Segmented {
          width: parent.width
          model: root.themeModel
          value: root.settingValue("theme", "auto")
          foreground: root.fg
          accent: root.accent
          onSelected: function(picked) { root.setValue("theme", picked) }
        }
      }
    }

    // --- обновления ----------------------------------------------------
    Card {
      width: parent.width
      title: "Обновления"
      icon: "↻"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      UpdatesCard {
        width: parent.width
        updates: (root.preview && root.model.updates) ? root.model.updates : root.snap.updates
        preview: root.preview
      }
    }

    // --- telegram ------------------------------------------------------
    TelegramCard {
      width: parent.width
      config: root.snap.telegram_config || null
      previewModel: root.preview ? (root.model.telegram || null) : null
    }

    // --- перенос -------------------------------------------------------
    Card {
      width: parent.width
      title: "Перенос"
      icon: "⇅"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "Без тумблера адрес подписки в файл не попадает. Импорт сначала "
          + "показывает список ключей, пишет только после подтверждения и "
          + "делает бэкап перед записью."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      SettingRow {
        width: parent.width
        title: "Включить адрес подписки"
        subtitle: root.transferSecrets
          ? "Файл содержит ключ доступа — храните и передавайте его как секрет"
          : "Подписка останется на этом устройстве"
        toggle: true
        checked: root.transferSecrets
        foreground: root.fg
        accent: root.accent
        muted: root.muted
        onChanged: function(value) { root.transferSecrets = value === true }
      }

      TextArea {
        id: transferArea
        width: parent.width
        height: Style.space(92)
        text: root.transferText
        placeholderText: "Вставьте JSON файла переноса"
        wrapMode: TextArea.Wrap
        selectByMouse: true
        color: root.fg
        placeholderTextColor: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        leftPadding: Style.space(8)
        rightPadding: Style.space(8)
        topPadding: Style.space(6)
        bottomPadding: Style.space(6)
        onTextChanged: {
          if (root.transferText !== text) {
            root.transferText = text
            // Ручной ввод/вставка после предпросмотра отменяет подтверждение.
            root.invalidateImportConfirmation("текст изменился — проверьте снова")
          }
        }
        background: Rectangle {
          radius: Style.cornerRadius > 0 ? Style.space(7) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.04)
          border.width: 1
          border.color: root.hairline
        }
      }

      Row {
        spacing: Style.space(8)

        ActionButton {
          label: root.transferBusy ? "работаю…" : "Экспорт"
          enabled: !root.transferBusy
          onActivated: root.exportSettings()
        }

        ActionButton {
          label: "Импорт"
          primary: true
          enabled: !root.transferBusy && root.transferText.trim() !== ""
          onActivated: root.requestImport()
        }

        ActionButton {
          label: "Очистить"
          enabled: !root.transferBusy
          onActivated: root.clearTransfer()
        }
      }

      Text {
        width: parent.width
        visible: root.importConfirm
        text: root.importConfirmText
        textFormat: Text.PlainText
        color: root.fg
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(8)
        visible: root.importConfirm

        ActionButton {
          label: "Импортировать"
          primary: true
          onActivated: root.confirmImport()
        }

        ActionButton {
          label: "Отмена"
          onActivated: root.cancelImport()
        }
      }

      Text {
        width: parent.width
        visible: root.reportText !== ""
        text: root.reportText
        textFormat: Text.PlainText
        color: (root.transferReport && root.transferReport.ok === false)
          ? root.urgent : root.fg
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }

    // --- мастер --------------------------------------------------------
    Card {
      width: parent.width
      title: "Мастер"
      icon: "✦"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: root.wizardSummary
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      ActionButton {
        label: "Пройти заново"
        visible: !root.wizardConfirm
        onActivated: root.requestWizard()
      }

      Text {
        width: parent.width
        visible: root.wizardConfirm
        text: "Сбросить прогресс и открыть мастер?"
        textFormat: Text.PlainText
        color: root.urgent
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(8)
        visible: root.wizardConfirm

        ActionButton {
          label: "Сбросить и открыть"
          primary: true
          onActivated: root.runWizard()
        }

        ActionButton {
          label: "Отмена"
          onActivated: root.cancelWizard()
        }
      }
    }

    // --- удаление (Ф7b, G6) --------------------------------------------
    // Только план: панель показывает, что будет затронуто, и ничего не стирает.
    Card {
      width: parent.width
      title: "Удаление"
      icon: "⌫"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "Удаляет артефакты версии 4: omavpn-agent, omavpnctl и unit "
          + "omavpn-agent.service. Чужие файлы без маркера v4 не трогаются. "
          + "Общие настройки (~/.config/omavpn, ~/.local/state/omavpn) — только "
          + "по галочке и только если другой версии не найдено."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      SettingRow {
        width: parent.width
        title: "Включая настройки"
        subtitle: "Удалить также конфиг и состояние"
        toggle: true
        checked: root.uninstallWithSettings
        foreground: root.fg
        accent: root.accent
        muted: root.muted
        onChanged: function(value) { root.setUninstallWithSettings(value === true) }
      }

      Row {
        spacing: Style.space(8)
        visible: !root.uninstallConfirm

        ActionButton {
          label: root.uninstallBusy ? "работаю…" : "Удалить"
          primary: true
          enabled: !root.uninstallBusy
          onActivated: root.requestUninstall()
        }
      }

      Text {
        width: parent.width
        visible: root.uninstallConfirm
        text: root.uninstallConfirmText
        textFormat: Text.PlainText
        color: root.urgent
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(8)
        visible: root.uninstallConfirm
        ActionButton { label: "Да, удалить"; primary: true; onActivated: root.runUninstall() }
        ActionButton { label: "Отмена"; onActivated: root.cancelUninstall() }
      }

      Text {
        width: parent.width
        visible: root.uninstallError !== ""
        text: root.uninstallError
        textFormat: Text.PlainText
        color: root.urgent
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      Text {
        width: parent.width
        visible: root.uninstallPlan !== null
        text: {
          if (root.uninstallPlan === null) return ""
          var files = Array.isArray(root.uninstallPlan.files)
            ? root.uninstallPlan.files : []
          var text = "будет снято файлов: " + files.length
          if (root.uninstallPlan.remove_settings === true) {
            var settings = (root.uninstallPlan.settings
              && typeof root.uninstallPlan.settings === "object")
              ? root.uninstallPlan.settings : ({})
            text += settings.remove === true
              ? " · настройки: " + (Array.isArray(settings.dirs)
                                   ? settings.dirs.length : 0) + " каталог(ов)"
              : " · настройки не тронутся"
          } else {
            text += " · настройки сохранятся"
          }
          return text
        }
        textFormat: Text.PlainText
        color: root.fg
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      Column {
        width: parent.width
        spacing: Style.space(1)
        visible: root.uninstallPlan !== null

        Repeater {
          model: (root.uninstallPlan !== null && Array.isArray(root.uninstallPlan.files))
            ? root.uninstallPlan.files : []

          delegate: Text {
            id: planRow
            required property var modelData
            required property int index
            width: parent.width
            text: String(planRow.modelData)
            textFormat: Text.PlainText
            color: root.muted
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            elide: Text.ElideMiddle
          }
        }
      }

      Column {
        width: parent.width
        spacing: Style.space(1)
        visible: root.uninstallPlan !== null

        Repeater {
          model: (root.uninstallPlan !== null && Array.isArray(root.uninstallPlan.skipped))
            ? root.uninstallPlan.skipped : []

          delegate: Text {
            id: skipRow
            required property var modelData
            width: parent.width
            text: (skipRow.modelData && skipRow.modelData.path
              ? String(skipRow.modelData.path) : "?")
              + " — " + (skipRow.modelData && skipRow.modelData.reason
              ? String(skipRow.modelData.reason) : "без причины")
            textFormat: Text.PlainText
            color: root.warning
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
            wrapMode: Text.WordWrap
          }
        }
      }

      Text {
        width: parent.width
        visible: root.uninstallPlan !== null
        text: "Это план, а не удаление: файлы на месте."
        textFormat: Text.PlainText
        color: root.muted
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }

    // --- сообщения -----------------------------------------------------
    Text {
      width: parent.width
      visible: root.loadError !== ""
      text: root.loadError
      textFormat: Text.PlainText
      color: root.urgent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Text {
      width: parent.width
      visible: root.notice !== ""
      text: root.notice
      textFormat: Text.PlainText
      color: root.muted
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }
  }
}

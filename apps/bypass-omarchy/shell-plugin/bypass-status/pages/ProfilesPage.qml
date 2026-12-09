pragma ComponentBehavior: Bound

// Вкладка «Профили» (Ф3b, переделка): компактная шапка, карточки в столбец,
// своя форма профиля, экспорт/импорт JSON и шаблоны в выпадашке.
//
// Данные — profile.template (без id отдаёт все шаблоны) и profile.list;
// запись — profile.create/update/delete, включение — profile.apply/remove.
// Все вызовы идут отсюда: ProfileCard только показывает и отдаёт сигналы,
// поэтому у списка один владелец состояния и один кэш.
//
// Экспорт собирается в QML из текущего списка и кладётся в буфер через
// Quickshell.clipboardText; импорт разбирает JSON, пропускает дубликаты по
// имени и пересечению доменов и создаёт остальное по одному.
//
// previewModel — демо-режим: {templates, profiles} подставляются вместо
// invoke, правки меняют только локальный список. Ни агента, ни маршрутов
// демо не трогает.
//
// Подвкладки: «Стандартные» (по умолчанию) — готовые маршруты Telegram,
// YouTube, Discord, Re:filter и Telegram API карточками поверх snapshot;
// «Мои» — прежний список профилей с формой, шаблонами и экспортом.
import QtQuick
import QtQuick.Controls
import Quickshell
import qs.Commons
import qs.Commons as Commons
import "../components"

Item {
  id: root

  // Снимок агента: карточки «Стандартных» читают intent/telegram_path/health.
  property var snapshot: ({})
  // { templates: [...], profiles: [...] } — демо вместо агента.
  property var previewModel: null
  // Подвкладка: "standard" — готовые маршруты, "mine" — список профилей.
  property string view: "standard"

  // Включение/выключение профиля (в т.ч. в демо) — чтобы граф мог обновиться.
  signal profileToggled(string id, bool enabled)

  property var templates: []
  property var profiles: []
  property bool loading: false
  property string loadError: ""
  property string notice: ""

  // Действие по одной карточке (apply/remove) и его ошибка.
  property string actionId: ""
  property string actionError: ""
  property string actionErrorId: ""

  // Удаление с подтверждением — по одному за раз.
  property string pendingDelete: ""
  property bool deleteBusy: false

  // Форма «добавить/изменить»: formId === "" — создание.
  property bool formOpen: false
  property string formId: ""
  property string formName: ""
  property string formKind: "game"
  property string formPath: "direct"
  property string formDomains: ""
  property string formError: ""
  property bool formBusy: false

  property bool templatesOpen: false

  // Экспорт/импорт.
  property bool transferOpen: false
  property string exportText: ""
  property string importText: ""
  property string transferReport: ""
  property bool importBusy: false
  property var importQueue: []
  property int importAdded: 0
  property int importSkipped: 0
  property var importErrors: []

  readonly property var kinds: [
    { id: "game", label: "игра", glyph: "◈" },
    { id: "stream", label: "стрим", glyph: "▷" },
    { id: "voice", label: "голос", glyph: "◎" },
    { id: "video", label: "видео", glyph: "▣" },
    { id: "launcher", label: "лаунчер", glyph: "⌷" },
    { id: "service", label: "сервис", glyph: "⬡" },
    { id: "api", label: "API", glyph: "⟨⟩" }
  ]
  readonly property var paths: [
    { id: "direct", label: "напрямую" },
    { id: "proxy", label: "через VPN" }
  ]

  // Фильтр списка по категории; "all" — показывать всё.
  property string categoryFilter: "all"
  // Кнопки категорий: только те виды, что реально есть среди профилей.
  readonly property var categories: root.buildCategories()
  readonly property var filteredProfiles: root.buildFiltered()

  readonly property bool preview: root.previewModel !== null
    && root.previewModel !== undefined && typeof root.previewModel === "object"
  readonly property int enabledCount: root.countEnabled()
  readonly property bool actionLocked: root.actionId !== "" || root.formBusy
    || root.deleteBusy || root.importBusy

  readonly property string fontFamily: Style.font.family
  readonly property color fg: Commons.Color.foreground
  readonly property color accent: Commons.Color.accent
  readonly property color urgent: Commons.Color.urgent
  readonly property color warning: Commons.Color.warning
  readonly property color muted: Commons.Color.muted
  readonly property color dim: Qt.darker(root.fg, 1.55)
  readonly property color hairline: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.12)
  readonly property color hoverFill: Style.hoverFillFor(root.fg, root.accent)

  readonly property string summary: {
    if (root.view === "standard") return "маршруты по умолчанию · включены"
    if (root.loading) return "загружаю…"
    if (root.profiles.length === 0) return "пока пусто"
    return root.profiles.length + " " + root.plural(root.profiles.length)
      + " · включено " + root.enabledCount
  }
  readonly property string formTitle: root.formId === ""
    ? "Новый профиль" : "Правка профиля"

  implicitHeight: column.implicitHeight

  // --- встроенные элементы интерфейса -----------------------------------
  component ActionButton: Rectangle {
    id: action
    property string label: ""
    property bool primary: false
    signal activated()

    implicitWidth: Math.max(Style.space(72), actionLabel.implicitWidth + Style.space(18))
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

  component ChoiceChip: Rectangle {
    id: chip
    property string label: ""
    property bool current: false
    signal chosen()

    width: chipText.implicitWidth + Style.space(16)
    height: Style.space(23)
    radius: Style.cornerRadius > 0 ? Style.space(6) : 0
    color: chip.current
      ? Style.selectedFillFor(Commons.Color.foreground, Commons.Color.accent)
      : (chipHover.containsMouse
         ? Style.hoverFillFor(Commons.Color.foreground, Commons.Color.accent)
         : "transparent")
    border.width: 1
    border.color: chip.current
      ? Qt.rgba(Commons.Color.accent.r, Commons.Color.accent.g,
                Commons.Color.accent.b, 0.75)
      : Qt.rgba(Commons.Color.foreground.r, Commons.Color.foreground.g,
                Commons.Color.foreground.b, 0.16)

    Text {
      id: chipText
      anchors.centerIn: parent
      text: chip.label
      textFormat: Text.PlainText
      color: chip.current ? Commons.Color.accent : Commons.Color.foreground
      font.family: Style.font.family
      font.pixelSize: Style.font.caption
    }

    MouseArea {
      id: chipHover
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: chip.chosen()
    }
  }

  // --- служебные --------------------------------------------------------
  // Понятный текст отказа агента: голый код («domain_taken») пользователю
  // ничего не говорит, а профили теперь честно отказывают — занятый домен,
  // конфликт с чужими правилами, нечитаемые маршруты.
  function resultError(result, fallback) {
    if (!result) return String(fallback || "не получилось")
    var hint = String(result.hint || "")
    if (hint !== "") return hint
    var code = String(result.error || "")
    var known = {
      "domain_taken": "домен уже занят другим профилем",
      "domain_conflict": "домены заняты чужими правилами — профиль не включён",
      "route_list_unreadable": "не удалось прочитать маршруты — повторите позже",
      "route_unset_failed": "не удалось снять старый маршрут профиля",
      "profile_active": "сначала выключите профиль: его маршруты сейчас активны",
      "no_domains": "у профиля нет доменов",
      "unsupported_process_rules": "нужны процессные правила — недоступно"
    }
    if (known[code] !== undefined) return known[code]
    return code !== "" ? code : String(fallback || "профиль не изменён")
  }

  function plural(count) {
    var m10 = count % 10
    var m100 = count % 100
    if (m10 === 1 && m100 !== 11) return "профиль"
    if (m10 >= 2 && m10 <= 4 && !(m100 >= 12 && m100 <= 14)) return "профиля"
    return "профилей"
  }

  function countEnabled() {
    var count = 0
    for (let i = 0; i < root.profiles.length; i++) {
      if (root.profiles[i] && root.profiles[i].enabled === true) count += 1
    }
    return count
  }

  // Заголовочная форма вида: «Игры», «Лаунчеры», «Нейросети»…
  function categoryLabel(kind) {
    if (kind === "game") return "Игры"
    if (kind === "launcher") return "Лаунчеры"
    if (kind === "api") return "API"
    if (kind === "service") return "Сервисы"
    if (kind === "stream") return "Стримы"
    if (kind === "voice") return "Голос"
    if (kind === "video") return "Видео"
    return String(kind)
  }

  // Кнопки категорий: «Все» плюс по видам, которые есть среди профилей.
  function buildCategories() {
    var order = ["game", "launcher", "api", "service", "stream", "voice", "video"]
    var counts = {}
    for (let i = 0; i < root.profiles.length; i++) {
      const kind = String(root.profiles[i].kind || "")
      if (kind === "") continue
      counts[kind] = (counts[kind] || 0) + 1
    }
    var list = [{ id: "all", label: "Все", count: root.profiles.length }]
    for (let k = 0; k < order.length; k++) {
      if (counts[order[k]] !== undefined)
        list.push({ id: order[k], label: root.categoryLabel(order[k]), count: counts[order[k]] })
    }
    for (const extra in counts) {
      if (order.indexOf(extra) < 0)
        list.push({ id: extra, label: root.categoryLabel(extra), count: counts[extra] })
    }
    return list
  }

  function buildFiltered() {
    if (root.categoryFilter === "all") return root.profiles
    var list = []
    for (let i = 0; i < root.profiles.length; i++) {
      if (String(root.profiles[i].kind || "") === root.categoryFilter) list.push(root.profiles[i])
    }
    return list
  }

  function findProfile(id) {
    for (let i = 0; i < root.profiles.length; i++) {
      if (String(root.profiles[i].id || "") === String(id)) return root.profiles[i]
    }
    return null
  }

  function nameOf(id) {
    var item = root.findProfile(id)
    return item ? String(item.name || id) : String(id)
  }

  function withChanges(changes) {
    var list = []
    for (let i = 0; i < root.profiles.length; i++) {
      let copy = {}
      for (const key in root.profiles[i]) copy[key] = root.profiles[i][key]
      if (changes[String(copy.id)] !== undefined) {
        let patch = changes[String(copy.id)]
        for (const key in patch) copy[key] = patch[key]
      }
      list.push(copy)
    }
    return list
  }

  function parseDomains(text) {
    var parts = String(text || "").split(/[\s,;]+/)
    var result = []
    for (let i = 0; i < parts.length; i++) {
      let domain = parts[i].trim().toLowerCase().replace(/\.+$/, "")
      if (domain !== "" && result.indexOf(domain) < 0) result.push(domain)
    }
    return result
  }

  function validDomain(value) {
    return /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$/
      .test(String(value || ""))
  }

  function kindLabel(value) {
    for (let i = 0; i < root.kinds.length; i++) {
      if (root.kinds[i].id === String(value)) return root.kinds[i].label
    }
    return String(value || "профиль")
  }

  // --- загрузка ---------------------------------------------------------
  function load() {
    root.loadError = ""
    if (root.preview) {
      root.loadPreview()
      return
    }
    root.loading = true
    Backend.invoke("profile.template", {}, function(result, error) {
      if (error) root.loadError = error
      else if (result && result.ok === false) {
        root.loadError = String(result.error || "шаблоны не получены")
      } else if (result && Array.isArray(result.templates)) root.templates = result.templates
      root.loadProfiles()
    })
  }

  function loadProfiles() {
    if (root.preview) {
      root.loadPreview()
      return
    }
    root.loading = true
    Backend.invoke("profile.list", {}, function(result, error) {
      root.loading = false
      if (error) {
        root.loadError = error
        return
      }
      if (result && result.ok === false) {
        root.loadError = String(result.error || "профили не получены")
        return
      }
      root.profiles = (result && Array.isArray(result.profiles)) ? result.profiles : []
    })
  }

  function loadPreview() {
    var model = root.previewModel || ({})
    root.templates = Array.isArray(model.templates) ? model.templates : []
    root.profiles = Array.isArray(model.profiles) ? model.profiles : []
    root.loading = false
    console.log("ProfilesPage preview: profiles=" + root.profiles.length
      + " enabled=" + root.enabledCount + " templates=" + root.templates.length)
  }

  // --- тумблер (apply/remove) -------------------------------------------
  function toggleProfile(id, enabled) {
    if (root.actionLocked) return
    root.notice = ""
    root.actionError = ""
    root.actionErrorId = ""
    if (root.preview) {
      let patch = {}
      patch[String(id)] = { enabled: enabled }
      root.profiles = root.withChanges(patch)
      root.notice = enabled
        ? "«" + root.nameOf(id) + "» включён — домены уведены на его маршрут"
        : "«" + root.nameOf(id) + "» выключен — маршруты профиля сняты"
      root.profileToggled(String(id), enabled)
      return
    }
    root.actionId = String(id)
    Backend.invoke(enabled ? "profile.apply" : "profile.remove", { id: String(id) },
      function(result, error) {
        root.actionId = ""
        if (error) {
          root.actionError = error
          root.actionErrorId = String(id)
          return
        }
        if (result && result.ok === false) {
          root.actionError = root.resultError(result, "профиль не изменён")
          root.actionErrorId = String(id)
          return
        }
        var pending = !!(result && (result.pending_apply === true
                                    || result.requires_restart === true))
        root.notice = enabled
          ? "«" + root.nameOf(id) + "» включён" + (pending ? "; применится при перезапуске VPN" : "")
          : "«" + root.nameOf(id) + "» выключен" + (pending ? "; применится при перезапуске VPN" : "")
        root.profileToggled(String(id), enabled)
        root.loadProfiles()
      })
  }

  // --- шаблоны ----------------------------------------------------------
  function createFromTemplate(tpl) {
    if (root.loading || root.actionLocked) return
    var templateId = String(tpl.id || "")
    if (templateId === "") return
    root.notice = ""
    root.loadError = ""
    root.templatesOpen = false
    if (root.preview) {
      let used = {}
      for (let i = 0; i < root.profiles.length; i++) used[String(root.profiles[i].id)] = true
      let id = templateId
      let suffix = 1
      while (used[id]) {
        suffix += 1
        id = templateId + "-" + suffix
      }
      let list = root.profiles.slice()
      list.push({
        id: id,
        name: String(tpl.name || templateId),
        kind: String(tpl.kind || "game"),
        path: String(tpl.path || "direct"),
        domains: Array.isArray(tpl.domains) ? tpl.domains.slice() : [],
        process_only: tpl.process_only === true,
        builtin: true,
        enabled: false
      })
      root.profiles = list
      root.notice = "демо: профиль «" + String(tpl.name || templateId) + "» добавлен"
      return
    }
    Backend.invoke("profile.create",
      { template: templateId, name: String(tpl.name || templateId) },
      function(result, error) {
        if (error) {
          root.loadError = error
          return
        }
        if (result && result.ok === false) {
          root.loadError = root.resultError(result, "профиль не создан")
          return
        }
        var name = (result && result.profile && result.profile.name)
          ? String(result.profile.name) : String(tpl.name || templateId)
        root.notice = "профиль «" + name + "» создан — включите его тумблером"
        root.loadProfiles()
      })
  }

  // --- форма ------------------------------------------------------------
  function openCreate() {
    root.pendingDelete = ""
    root.transferOpen = false
    root.templatesOpen = false
    root.formId = ""
    root.formName = ""
    root.formKind = "game"
    root.formPath = "direct"
    root.formDomains = ""
    root.formError = ""
    root.formOpen = true
  }

  function openEdit(profile) {
    if (!profile) return
    root.pendingDelete = ""
    root.transferOpen = false
    root.formId = String(profile.id || "")
    root.formName = String(profile.name || "")
    root.formKind = String(profile.kind || "game")
    root.formPath = String(profile.path || "direct")
    root.formDomains = (Array.isArray(profile.domains) ? profile.domains : []).join(", ")
    root.formError = ""
    root.formOpen = true
  }

  function closeForm() {
    if (root.formBusy) return
    root.formOpen = false
    root.formError = ""
  }

  function uniqueId(base) {
    var used = {}
    for (let i = 0; i < root.profiles.length; i++) used[String(root.profiles[i].id)] = true
    var key = String(base || "profile")
    if (!used[key]) return key
    var suffix = 2
    while (used[key + "-" + suffix]) suffix += 1
    return key + "-" + suffix
  }

  function saveForm() {
    if (root.formBusy) return
    var name = root.formName.trim()
    if (name === "") {
      root.formError = "имя профиля не должно быть пустым"
      return
    }
    var domains = root.parseDomains(root.formDomains)
    for (let i = 0; i < domains.length; i++) {
      if (!root.validDomain(domains[i])) {
        root.formError = "домен «" + domains[i] + "» не похож на домен: нужен вид example.com"
        return
      }
    }
    root.formError = ""
    if (root.preview) {
      let list = root.profiles.slice()
      if (root.formId === "") {
        list.push({
          id: root.uniqueId(root.formKind + "-" + name.toLowerCase().replace(/\s+/g, "-")),
          name: name, kind: root.formKind, path: root.formPath, domains: domains,
          process_only: domains.length === 0, builtin: false, enabled: false
        })
      } else {
        for (let i = 0; i < list.length; i++) {
          if (String(list[i].id) !== root.formId) continue
          let copy = {}
          for (const key in list[i]) copy[key] = list[i][key]
          copy.name = name
          copy.kind = root.formKind
          copy.path = root.formPath
          copy.domains = domains
          copy.process_only = domains.length === 0
          copy.builtin = false
          list[i] = copy
        }
      }
      root.profiles = list
      root.notice = "демо: профиль «" + name + "» сохранён"
      root.formOpen = false
      return
    }
    root.formBusy = true
    var params = root.formId === ""
      ? { name: name, kind: root.formKind, path: root.formPath, domains: domains }
      : { id: root.formId, name: name, kind: root.formKind, path: root.formPath,
          domains: domains }
    Backend.invoke(root.formId === "" ? "profile.create" : "profile.update", params,
      function(result, error) {
        root.formBusy = false
        if (error) {
          root.formError = error
          return
        }
        if (result && result.ok === false) {
          let code = String(result.error || "")
          if (code === "profile_active") {
            root.formError = "сначала выключите профиль: его маршруты сейчас активны"
          } else {
            root.formError = code !== "" ? code : "профиль не сохранён"
          }
          return
        }
        root.formOpen = false
        root.notice = root.formId === ""
          ? "профиль «" + name + "» создан — включите его тумблером"
          : "профиль «" + name + "» сохранён"
        root.loadProfiles()
      })
  }

  // --- удаление ---------------------------------------------------------
  function requestDelete(id) {
    if (root.actionLocked) return
    root.formOpen = false
    root.pendingDelete = String(id)
  }

  function confirmDelete() {
    var id = root.pendingDelete
    if (id === "" || root.deleteBusy) return
    root.loadError = ""
    if (root.preview) {
      let list = []
      for (let i = 0; i < root.profiles.length; i++) {
        if (String(root.profiles[i].id) !== id) list.push(root.profiles[i])
      }
      root.profiles = list
      root.pendingDelete = ""
      root.notice = "демо: профиль «" + root.nameOf(id) + "» удалён"
      return
    }
    root.deleteBusy = true
    Backend.invoke("profile.delete", { id: id }, function(result, error) {
      root.deleteBusy = false
      if (error) {
        root.loadError = error
        return
      }
      if (result && result.ok === false) {
        root.loadError = String(result.error || "профиль не удалён")
        return
      }
      root.pendingDelete = ""
      root.notice = "профиль «" + root.nameOf(id) + "» удалён"
      if (result && (result.pending_apply === true
                     || result.requires_restart === true)) {
        root.notice += "; текущий туннель работает по прежним правилам — "
          + "изменение применится при перезапуске VPN"
      }
      root.loadProfiles()
    })
  }

  // --- экспорт/импорт ---------------------------------------------------
  function exportProfiles() {
    var list = []
    for (let i = 0; i < root.profiles.length; i++) {
      let item = root.profiles[i]
      list.push({
        name: String(item.name || ""),
        kind: String(item.kind || "game"),
        path: String(item.path || "direct"),
        domains: Array.isArray(item.domains) ? item.domains.slice() : [],
        process_only: item.process_only === true
      })
    }
    root.exportText = JSON.stringify({ version: 1, profiles: list }, null, 2)
    Quickshell.clipboardText = root.exportText
    root.transferReport = list.length === 0
      ? "профилей нет — экспорт пустой"
      : "скопировано в буфер: " + list.length + " " + root.plural(list.length)
    root.notice = root.transferReport
  }

  function copyExport() {
    if (root.exportText === "") root.exportProfiles()
    else {
      Quickshell.clipboardText = root.exportText
      root.transferReport = "JSON ещё раз скопирован в буфер"
    }
  }

  function pasteImport() {
    var text = String(Quickshell.clipboardText || "")
    if (text.trim() === "") {
      root.transferReport = "в буфере нет текста"
      return
    }
    root.importText = text
    root.transferReport = "JSON вставлен из буфера — проверьте и нажмите «Импорт»"
  }

  function parseImport(text) {
    var raw = String(text || "").trim()
    if (raw === "") return { ok: false, error: "поле пустое — вставьте JSON профилей" }
    var data = null
    try {
      data = JSON.parse(raw)
    } catch (e) {
      return { ok: false, error: "JSON не разобран: " + String(e.message || e) }
    }
    var list = Array.isArray(data) ? data
      : (data && Array.isArray(data.profiles) ? data.profiles : null)
    if (!list) {
      return { ok: false,
               error: "нужен массив профилей или объект {\"profiles\": [...]}" }
    }
    var items = []
    var bad = []
    for (let i = 0; i < list.length; i++) {
      let source = list[i]
      let line = "строка " + (i + 1)
      if (!source || typeof source !== "object" || Array.isArray(source)) {
        bad.push(line + ": не объект профиля")
        continue
      }
      let name = String(source.name || "").trim()
      if (name === "") {
        bad.push(line + ": нет имени")
        continue
      }
      let kind = String(source.kind || "game").trim().toLowerCase()
      let kindOk = false
      for (let k = 0; k < root.kinds.length; k++) {
        if (root.kinds[k].id === kind) kindOk = true
      }
      if (!kindOk) {
        bad.push(line + ": неизвестный вид «" + kind + "»")
        continue
      }
      let path = String(source.path || "direct").trim().toLowerCase()
      if (path !== "direct" && path !== "proxy") {
        bad.push(line + ": маршрут должен быть direct или proxy")
        continue
      }
      let rawDomains = source.domains === undefined ? [] : source.domains
      if (!Array.isArray(rawDomains)) {
        bad.push(line + ": domains должен быть массивом")
        continue
      }
      let domains = []
      let domainBad = ""
      for (let d = 0; d < rawDomains.length; d++) {
        let domain = String(rawDomains[d] || "").trim().toLowerCase().replace(/\.+$/, "")
        if (domain === "") continue
        if (!root.validDomain(domain)) {
          domainBad = domain
          break
        }
        if (domains.indexOf(domain) < 0) domains.push(domain)
      }
      if (domainBad !== "") {
        bad.push(line + ": домен «" + domainBad + "» не похож на домен")
        continue
      }
      items.push({ name: name, kind: kind, path: path, domains: domains })
    }
    return { ok: true, items: items, bad: bad }
  }

  function duplicateOf(item) {
    var name = String(item.name || "").trim().toLowerCase()
    var keys = {}
    for (let i = 0; i < item.domains.length; i++) keys[item.domains[i]] = true
    for (let i = 0; i < root.profiles.length; i++) {
      let existing = root.profiles[i]
      if (String(existing.name || "").trim().toLowerCase() === name) {
        return "имя уже есть"
      }
      let domains = Array.isArray(existing.domains) ? existing.domains : []
      for (let d = 0; d < domains.length; d++) {
        if (keys[String(domains[d])] === true) {
          return "домены пересекаются с «" + String(existing.name || existing.id) + "»"
        }
      }
    }
    return ""
  }

  function startImport() {
    if (root.importBusy) return
    root.transferReport = ""
    var parsed = root.parseImport(root.importText)
    if (!parsed.ok) {
      root.transferReport = parsed.error
      return
    }
    if (parsed.items.length === 0) {
      root.transferReport = "в JSON нет пригодных профилей"
        + (parsed.bad.length > 0 ? "\n" + parsed.bad.join("\n") : "")
      return
    }
    root.importAdded = 0
    root.importSkipped = 0
    root.importErrors = parsed.bad.slice()
    root.importQueue = parsed.items.slice()
    root.importBusy = true
    root.transferReport = "импортирую…"
    root.importNext()
  }

  function importNext() {
    if (root.importQueue.length === 0) {
      root.finishImport()
      return
    }
    var item = root.importQueue[0]
    root.importQueue = root.importQueue.slice(1)
    var duplicate = root.duplicateOf(item)
    if (duplicate !== "") {
      root.importSkipped += 1
      root.importErrors.push("пропущен «" + item.name + "»: " + duplicate)
      root.importNext()
      return
    }
    if (root.preview) {
      let list = root.profiles.slice()
      list.push({
        id: root.uniqueId(item.kind + "-" + item.name.toLowerCase().replace(/\s+/g, "-")),
        name: item.name, kind: item.kind, path: item.path, domains: item.domains.slice(),
        process_only: item.domains.length === 0, builtin: false, enabled: false
      })
      root.profiles = list
      root.importAdded += 1
      root.importNext()
      return
    }
    Backend.invoke("profile.create",
      { name: item.name, kind: item.kind, path: item.path, domains: item.domains },
      function(result, error) {
        if (error) {
          root.importErrors.push(item.name + ": " + error)
        } else if (result && result.ok === false) {
          root.importErrors.push(item.name + ": " + String(result.error || "не создан"))
        } else {
          root.importAdded += 1
          let created = (result && result.profile) ? result.profile : null
          if (created) root.profiles = root.profiles.concat([created])
        }
        root.importNext()
      })
  }

  function finishImport() {
    root.importBusy = false
    var parts = ["добавлено: " + root.importAdded]
    if (root.importSkipped > 0) parts.push("пропущено: " + root.importSkipped)
    if (root.importErrors.length > 0) parts.push("ошибок: " + root.importErrors.length)
    root.transferReport = parts.join(" · ")
      + (root.importErrors.length > 0 ? "\n" + root.importErrors.join("\n") : "")
    root.notice = "импорт: добавлено " + root.importAdded
      + ", пропущено " + root.importSkipped
    if (!root.preview && root.importAdded > 0) root.loadProfiles()
  }

  Component.onCompleted: root.load()

  // Агент поднимается не мгновенно: первый запрос может упасть «недоступен».
  // Как только соединение появилось — один раз перечитываем список.
  Connections {
    target: Backend

    function onConnectedChanged() {
      if (!Backend.connected || root.preview || root.loading) return
      if (root.actionLocked) return
      root.load()
    }
  }

  // --- разметка ---------------------------------------------------------
  Column {
    id: column
    width: parent.width
    spacing: Style.space(10)

    // Шапка: заголовок, сводка, действия.
    Item {
      width: parent.width
      height: Style.space(24)

      Text {
        id: heading
        anchors.left: parent.left
        anchors.verticalCenter: parent.verticalCenter
        text: "Профили"
        textFormat: Text.PlainText
        color: root.fg
        font.family: root.fontFamily
        font.pixelSize: Style.font.title
        font.bold: true
      }

      Text {
        anchors.left: heading.right
        anchors.leftMargin: Style.space(8)
        anchors.right: parent.right
        anchors.verticalCenter: parent.verticalCenter
        text: root.summary
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        horizontalAlignment: Text.AlignRight
        elide: Text.ElideRight
      }
    }

    // Подвкладки: «Стандартные» — витрина маршрутов, «Мои» — список профилей.
    Segmented {
      width: Math.min(parent.width, Style.space(260))
      height: Style.space(26)
      model: [
        { value: "standard", label: "Стандартные" },
        { value: "mine", label: "Мои" }
      ]
      value: root.view
      foreground: root.fg
      accent: root.accent
      onSelected: function(value) { root.view = String(value) }
    }

    StandardRoutes {
      width: parent.width
      visible: root.view === "standard"
      snapshot: root.snapshot
      preview: root.preview
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent
      warning: root.warning
      muted: root.muted
    }

    Row {
      width: parent.width
      spacing: Style.space(6)
      visible: root.view === "mine"

      ActionButton {
        label: "＋ Добавить"
        primary: true
        enabled: !root.actionLocked
        onActivated: root.openCreate()
      }

      ActionButton {
        label: "Экспорт/Импорт"
        enabled: !root.importBusy
        onActivated: root.transferOpen = !root.transferOpen
      }

      ActionButton {
        label: (root.templatesOpen ? "▴ " : "▾ ") + "из шаблона"
        enabled: !root.actionLocked && root.templates.length > 0
        onActivated: root.templatesOpen = !root.templatesOpen
      }
    }

    Text {
      width: parent.width
      visible: root.view === "mine" && root.loadError !== ""
      text: root.loadError
      textFormat: Text.PlainText
      color: root.urgent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    Text {
      width: parent.width
      visible: root.view === "mine" && root.notice !== ""
      text: root.notice
      textFormat: Text.PlainText
      color: root.accent
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    // --- шаблоны (компактная выпадашка) ---------------------------------
    Column {
      width: parent.width
      spacing: Style.space(5)
      visible: root.view === "mine" && root.templatesOpen

      Text {
        width: parent.width
        text: "Клик по шаблону добавляет профиль с его доменами; включается он тумблером."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      Flow {
        width: parent.width
        spacing: Style.space(5)

        Repeater {
          model: root.templates

          delegate: Rectangle {
            id: chip
            required property var modelData
            readonly property bool unsupported: chip.modelData.process_only === true
            width: chipLabel.implicitWidth + Style.space(14)
            height: Style.space(22)
            radius: Style.cornerRadius > 0 ? Style.space(6) : 0
            color: chipHover.containsMouse ? root.hoverFill : "transparent"
            border.width: 1
            border.color: chip.unsupported
              ? Qt.rgba(root.warning.r, root.warning.g, root.warning.b, 0.40)
              : root.hairline

            Text {
              id: chipLabel
              anchors.centerIn: parent
              text: "＋ " + String(chip.modelData.name || chip.modelData.id)
              textFormat: Text.PlainText
              color: chip.unsupported ? root.warning : root.fg
              font.family: root.fontFamily
              font.pixelSize: Style.font.caption
            }

            MouseArea {
              id: chipHover
              anchors.fill: parent
              hoverEnabled: true
              enabled: !root.actionLocked && !root.loading
              cursorShape: Qt.PointingHandCursor
              onClicked: root.createFromTemplate(chip.modelData)
            }
          }
        }
      }
    }

    // --- подтверждение удаления -----------------------------------------
    Card {
      width: parent.width
      visible: root.view === "mine" && root.pendingDelete !== ""
      title: "Удалить профиль?"
      icon: "!"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "«" + root.nameOf(root.pendingDelete) + "» исчезнет из списка, "
          + "а его маршруты будут сняты. Ручные правила на те же домены останутся."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(10)

        Text {
          text: root.deleteBusy ? "удаляю…" : "удалить"
          textFormat: Text.PlainText
          color: root.deleteBusy ? root.dim : root.urgent
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall
          font.bold: true

          MouseArea {
            anchors.fill: parent
            enabled: !root.deleteBusy
            cursorShape: Qt.PointingHandCursor
            onClicked: root.confirmDelete()
          }
        }

        Text {
          text: "отмена"
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.bodySmall

          MouseArea {
            anchors.fill: parent
            enabled: !root.deleteBusy
            cursorShape: Qt.PointingHandCursor
            onClicked: root.pendingDelete = ""
          }
        }
      }
    }

    // --- форма добавления/правки ----------------------------------------
    Card {
      width: parent.width
      visible: root.view === "mine" && root.formOpen
      title: root.formTitle
      icon: root.formId === "" ? "＋" : "✎"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "имя"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      TextField {
        id: nameField
        width: parent.width
        text: root.formName
        placeholderText: "Например, Twitch-стрим"
        color: root.fg
        placeholderTextColor: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        selectByMouse: true
        background: Rectangle {
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.06)
          border.width: 1
          border.color: nameField.activeFocus
            ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
        }
        onTextEdited: root.formName = nameField.text
      }

      Text {
        width: parent.width
        text: "вид"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      Flow {
        width: parent.width
        spacing: Style.space(5)

        Repeater {
          model: root.kinds

          delegate: ChoiceChip {
            required property var modelData
            label: String(modelData.glyph) + " " + String(modelData.label)
            current: root.formKind === String(modelData.id)
            onChosen: root.formKind = String(modelData.id)
          }
        }
      }

      Text {
        width: parent.width
        text: "маршрут"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      Row {
        spacing: Style.space(5)

        Repeater {
          model: root.paths

          delegate: ChoiceChip {
            required property var modelData
            label: String(modelData.label)
            current: root.formPath === String(modelData.id)
            onChosen: root.formPath = String(modelData.id)
          }
        }
      }

      Text {
        width: parent.width
        text: "домены — по одному или через запятую"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      TextArea {
        id: domainsField
        width: parent.width
        height: Style.space(62)
        text: root.formDomains
        placeholderText: "twitch.tv\nttvnw.net\njtvnw.net"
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
        background: Rectangle {
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.06)
          border.width: 1
          border.color: domainsField.activeFocus
            ? Qt.rgba(root.accent.r, root.accent.g, root.accent.b, 0.70) : root.hairline
        }
        onTextEdited: root.formDomains = domainsField.text
      }

      Text {
        width: parent.width
        text: "пусто — профиль станет «только процессные правила» и не включится "
          + "тумблером: нужен process_name в build_singbox"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      Text {
        width: parent.width
        visible: root.formError !== ""
        text: root.formError
        textFormat: Text.PlainText
        color: root.urgent
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(6)

        ActionButton {
          label: root.formBusy ? "сохраняю…"
            : (root.formId === "" ? "Создать" : "Сохранить")
          primary: true
          enabled: !root.formBusy
          onActivated: root.saveForm()
        }

        ActionButton {
          label: "Отмена"
          enabled: !root.formBusy
          onActivated: root.closeForm()
        }
      }
    }

    // --- экспорт/импорт -------------------------------------------------
    Card {
      width: parent.width
      visible: root.view === "mine" && root.transferOpen
      title: "Экспорт и импорт"
      icon: "⇅"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "Профили переносятся JSON: имя, вид, маршрут и домены. "
          + "Включённость и id не переносятся — на новом месте профиль "
          + "появится выключенным."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }

      Row {
        spacing: Style.space(6)

        ActionButton {
          label: "Экспорт в буфер"
          primary: true
          onActivated: {
            root.exportProfiles()
            root.transferOpen = true
          }
        }

        ActionButton {
          label: "Вставить из буфера"
          enabled: !root.importBusy
          onActivated: root.pasteImport()
        }
      }

      TextArea {
        id: exportArea
        width: parent.width
        height: Style.space(84)
        text: root.exportText
        placeholderText: "Здесь появится JSON профилей"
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
        background: Rectangle {
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.04)
          border.width: 1
          border.color: root.hairline
        }
        onTextChanged: {
          if (root.exportText !== text) root.exportText = text
        }
      }

      Text {
        width: parent.width
        text: "импорт: вставьте JSON"
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
      }

      TextArea {
        id: importArea
        width: parent.width
        height: Style.space(84)
        text: root.importText
        placeholderText: "{\"profiles\": [{\"name\": \"Twitch\", \"kind\": \"stream\", "
          + "\"path\": \"proxy\", \"domains\": [\"twitch.tv\"]}]}"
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
        background: Rectangle {
          radius: Style.cornerRadius > 0 ? Style.space(6) : 0
          color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.04)
          border.width: 1
          border.color: root.hairline
        }
        onTextChanged: {
          if (root.importText !== text) root.importText = text
        }
      }

      Row {
        spacing: Style.space(6)

        ActionButton {
          label: root.importBusy ? "импортирую…" : "Импорт"
          primary: true
          enabled: !root.importBusy && root.importText.trim() !== ""
          onActivated: root.startImport()
        }

        ActionButton {
          label: "Очистить"
          enabled: !root.importBusy
          onActivated: {
            root.importText = ""
            root.transferReport = ""
          }
        }
      }

      Text {
        width: parent.width
        visible: root.transferReport !== ""
        text: root.transferReport
        textFormat: Text.PlainText
        color: root.importErrors.length > 0 && !root.importBusy ? root.warning : root.accent
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: Text.WordWrap
      }
    }

    // --- категории: кнопки-фильтры --------------------------------------
    Flow {
      width: parent.width
      spacing: Style.space(5)
      visible: root.view === "mine" && root.profiles.length > 0

      Repeater {
        model: root.categories

        delegate: ActionButton {
          required property var modelData
          label: modelData.label + (modelData.count > 0 ? " · " + modelData.count : "")
          primary: root.categoryFilter === modelData.id
          onActivated: root.categoryFilter = modelData.id
        }
      }
    }

    Text {
      width: parent.width
      visible: root.view === "mine" && root.profiles.length > 0
        && root.filteredProfiles.length === 0
      text: "в категории «" + root.categoryLabel(root.categoryFilter) + "» пока пусто"
      textFormat: Text.PlainText
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.caption
      wrapMode: Text.WordWrap
    }

    // --- пустое состояние -----------------------------------------------
    Card {
      width: parent.width
      visible: root.view === "mine" && root.profiles.length === 0 && !root.loading
      title: "Профилей пока нет"
      icon: "◇"
      foreground: root.fg
      accent: root.accent
      urgent: root.urgent

      Text {
        width: parent.width
        text: "Добавьте свой профиль кнопкой «Добавить» (имя, вид, маршрут и "
          + "домены) или возьмите готовый из «из шаблона». Профиль появится "
          + "здесь и будет ждать включения тумблером."
        textFormat: Text.PlainText
        color: root.dim
        font.family: root.fontFamily
        font.pixelSize: Style.font.bodySmall
        wrapMode: Text.WordWrap
      }
    }

    Repeater {
      model: root.filteredProfiles

      delegate: ProfileCard {
        required property var modelData
        width: column.width
        visible: root.view === "mine"
        profile: modelData
        preview: root.preview
        busy: root.actionId === String(modelData.id)
        actionError: root.actionErrorId === String(modelData.id) ? root.actionError : ""
        foreground: root.fg
        accent: root.accent
        urgent: root.urgent
        warning: root.warning
        muted: root.muted
        onToggle: function(id, enabled) { root.toggleProfile(id, enabled) }
        onEdit: function(profile) { root.openEdit(profile) }
        onRemove: function(id) { root.requestDelete(id) }
      }
    }
  }
}

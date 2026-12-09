// Сетевая карта дашборда: честная схема маршрутизации.
//
// Читается слева-направо как поток: [Компьютер] -> [маршрут] -> [адресаты].
// Обычный трафик идёт «Напрямую». Остальные ветки — только для проблемных:
//   • «Через обход DPI» (zapret) — маскирует пакеты, но всё равно напрямую;
//   • «Через VPN» — трафик уходит в VPN-туннель: в режиме «tun» через
//     интерфейс omavpn0 на VPN-сервер (это и есть TUN), в режиме «proxy» —
//     через локальный SOCKS. TUN показан ВНУТРИ ветки, а не отдельным хопом;
//   • «tg-ws-proxy» — локальный мост для Telegram.
// Активные профили — это наборы доменных маршрутов; они показываются блоками
// прямо в ветке, рядом с обычными сайтами (профиль «Steam» → в «Напрямую»,
// профиль через proxy → в «VPN»). Отдельного футера профилей нет.
// Утверждений вроде «TUN выключает zapret» здесь нет: в Linux-ядре omavpn
// TUN и zapret независимы, а в Windows-версии «VPN и zapret вместе — норма».
//
// Раскладка: слева источник, справа столбец веток; высота ветки — по числу
// адресатов/профилей. Активные ветки цветные, неактивные — серые; вдоль
// активных дорожек бегут точки. Клик по тумблеру включает/выключает ветку,
// клик по сервису (▸) раскрывает его домены, по одиночному сайту
// переключает путь «напрямую ↔ VPN», по профилю — показывает его
// сервисы/домены.
import QtQuick
import Quickshell
import qs.Commons
import qs.Commons as Commons

Item {
  id: root

  property var netmap: ({})
  property var traffic: ({})
  // Явный список активных профилей (демо/превью). null — брать из netmap.
  property var profilesOverride: null
  property bool preview: false
  // Фактическое состояние Re:filter из снапшота (DashboardPage): клик по
  // «Заблокированным» листает его, а не повторяет уже включённый режим.
  property bool refilterEnabled: false
  property color foreground: Commons.Color.foreground
  property color accent: Commons.Color.accent
  property color warning: Commons.Color.warning
  property color urgent: Commons.Color.urgent
  property color muted: Commons.Color.muted

  readonly property string fontFamily: Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.55)
  readonly property color hairline: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.14)
  readonly property color boxFill: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.05)
  readonly property color tgwsColor: Qt.rgba(0.36, 0.67, 0.92, 1)
  readonly property color directColor: Qt.rgba(0.45, 0.78, 0.5, 1)
  // DPI — отдельный цвет (фиолетовый), чтобы не путать с VPN (акцент/янтарь).
  readonly property color dpiColor: Qt.rgba(0.66, 0.50, 0.92, 1)

  readonly property var targets: (root.netmap && root.netmap.targets) ? root.netmap.targets : []
  readonly property bool vpnOn: root.netmap ? root.netmap.vpn_on === true : false
  readonly property bool zapretOn: root.netmap ? root.netmap.zapret_active === true : false
  readonly property bool tgwsOn: root.netmap ? root.netmap.tgws_on === true : false
  // Мост жив, а проба прямого канала до Telegram не проходит: ветка tg-ws
  // красная и пульсирует, бегущая точка не запускается.
  readonly property bool tgwsBroken: root.tgwsOn && root.netmap
    && root.netmap.tgws_working === false
  readonly property string vpnMode: String((root.netmap && root.netmap.vpn_mode) || "tun")
  readonly property string vpnServer: String((root.netmap && root.netmap.vpn_server) || "")
  readonly property string tunIface: String((root.netmap && root.netmap.tun_iface) || "omavpn0")
  // Фактический путь клиента Telegram (аддитивное поле netmap). Ветку и клики
  // оно не меняет — только уточняет подпись: путь процесса ≠ маршрут правил.
  readonly property string telegramVia: root.netmap
    ? String(root.netmap.telegram_via || "") : ""
  readonly property string telegramViaLabel: {
    if (root.telegramVia === "tgws") return "мост"
    if (root.telegramVia === "vpn") return "VPN"
    if (root.telegramVia === "direct") return "прямо"
    return ""
  }
  // Активности: подбор стратегии (cyan) и подбор сервера VPN (violet).
  readonly property bool zapretTuning: root.netmap ? root.netmap.zapret_tuning === true : false
  readonly property bool vpnSelecting: root.netmap ? root.netmap.vpn_selecting === true : false
  readonly property color tuningColor: Qt.rgba(0.25, 0.85, 0.85, 1)
  readonly property color selectColor: Qt.rgba(0.72, 0.45, 0.95, 1)

  readonly property var profilesList: {
    if (root.profilesOverride !== null && root.profilesOverride !== undefined)
      return root.profilesOverride
    return (root.netmap && root.netmap.profiles) ? root.netmap.profiles : []
  }

  function laneActive(i) {
    if (i === 0) return true
    if (i === 1) return root.zapretOn
    if (i === 2) return root.vpnOn
    return root.tgwsOn
  }
  function targetById(id) {
    for (var i = 0; i < root.targets.length; i++)
      if (root.targets[i].id === id) return root.targets[i]
    return null
  }
  function fmtRate(v) {
    var n = Number(v || 0)
    if (!isFinite(n)) n = 0
    if (n >= 1048576) return (n / 1048576).toFixed(1) + " МиБ/с"
    return Math.round(n / 1024) + " КиБ/с"
  }
  readonly property string vpnMech: {
    var srv = root.vpnServer ? root.vpnServer : "VPN-сервер"
    if (root.vpnMode === "tun") return "TUN " + root.tunIface + " → " + srv
    return "SOCKS-прокси → " + srv
  }

  function pathColor(p, active) {
    if (!active) return root.dim
    if (p === "dpi") return root.dpiColor
    if (p === "vpn") return root.accent
    if (p === "tgws") return root.tgwsColor
    return root.directColor
  }

  // Фактический путь: сперва лёгкий инструмент (DPI или свой мост tg-ws),
  // VPN — только если он недоступен; если ничего нет — напрямую.
  function effectivePath(intended, id) {
    if (id === "telegram") {
      if (intended === "vpn") return root.vpnOn ? "vpn" : (root.zapretOn ? "dpi" : "direct")
      if (root.tgwsOn) return "tgws"
      if (root.zapretOn) return "dpi"
      return root.vpnOn ? "vpn" : "direct"
    }
    if (id === "blocked") {
      // Re:filter маршрутизирует заблокированные через VPN, а не через DPI.
      if (intended === "direct") return "direct"
      return root.vpnOn ? "vpn" : "direct"
    }
    if (intended === "direct") return "direct"
    if (intended === "dpi") return root.zapretOn ? "dpi" : (root.vpnOn ? "vpn" : "direct")
    if (intended === "vpn") return root.vpnOn ? "vpn" : (root.zapretOn ? "dpi" : "direct")
    return "direct"
  }

  readonly property real baseW: 640
  readonly property real s: width / baseW

  // Шрифт масштабируется вместе с блоками, но не ниже пола читаемости:
  // иначе на узкой панели подписи вылезают за коробки и режутся в многоточия.
  readonly property real fBody: Math.max(10, Style.font.body * root.s)
  readonly property real fBodySmall: Math.max(9, Style.font.bodySmall * root.s)
  readonly property real fCaption: Math.max(9, Style.font.caption * root.s)

  // --- действия --------------------------------------------------------
  property string note: ""
  // В превью действия не идут к агенту: просим хозяина переключить состояние.
  signal previewToggle(string kind)
  // Сохранённое намерение потока: netmap кладёт его в intended, path — лишь
  // фактический резервный путь. Клик считается по намерению, иначе при
  // выключенном zapret/VPN он повторяет то же значение и ничего не меняет.
  function intendedPath(t) {
    var value = (t && t.intended !== undefined && t.intended !== null)
      ? String(t.intended) : String((t && t.path) || "direct")
    return value === "proxy" || value === "tunnel" || value === "tun" ? "vpn" : value
  }
  // Домен для route.set: явный t.domain, иначе label — но только если это
  // домен (есть точка). Человекочитаемая подпись («Яндекс») маршрут не задаёт.
  function routeDomain(t) {
    var explicit = String((t && t.domain) || "")
    if (explicit !== "") return explicit
    var label = String((t && t.label) || "")
    return label.indexOf(".") > 0 ? label : ""
  }
  // Намерение отдельного домена: netmap держит его параллельно доменам в
  // domain_intents, потому что у одного сервиса домены бывают настроены
  // по-разному, а общий intended — только у первого. Нет списка (профиль,
  // демо, старый снапшот) — падаем на intended цели, как раньше.
  function domainIntent(item, index) {
    var list = item && item.domain_intents
    if (list && typeof list.length === "number" && typeof list[index] === "string"
        && list[index] !== "")
      return String(list[index])
    return String((item && item.intended) || "")
  }
  // Отказ агента человеческим языком: сначала совет, что именно сделать через
  // polkit (по методу), затем reason из systemctl как есть. Иначе человек при
  // отказе прав видел только текст systemctl и не понимал, что нажимать.
  function failureText(method, r) {
    // Ответ бывает не объектом (строка/undefined от RPC) — не падаем.
    var reply = (r !== null && typeof r === "object") ? r : {}
    var why = String(reply.reason || reply.error || reply.message
      || (typeof r === "string" ? r : "") || "")
    var denied = reply.error === "needs_privileges" || reply.needs_privileges === true
      || why.indexOf("Interactive authentication") >= 0
      || why.indexOf("Access denied") >= 0
    if (!denied)
      // Нет причины — значит, агент не подтвердил действие: молчать нельзя,
      // иначе пустой ответ выглядел бы успехом.
      return why !== "" ? "не выполнено: " + why
                        : "не выполнено: агент не подтвердил действие"
    var advice = "нужны права: выполните действие через polkit"
    if (String(method) === "zapret.stop")
      advice = "нужны права: остановите службу zapret через polkit"
    else if (String(method) === "zapret.start")
      advice = "нужны права: запустите службу zapret через polkit"
    // "needs_privileges" — машинный код, а не текст для человека.
    if (why !== "" && why !== "needs_privileges")
      advice += " (" + why + ")"
    return advice
  }
  // Текст успеха передаёт caller: callback приходит синхронно, и присваивание
  // note после invoke() затирало бы сообщение об ошибке. noChangeNote — для
  // ответов с changed=false: обещать применение при перезапуске VPN там нечего.
  function invoke(method, args, successNote, noChangeNote) {
    if (root.preview) { root.note = "preview: " + method; return }
    Backend.invoke(method, args || {}, function (r, e) {
      if (e) { root.note = String(e); return }
      // Подтверждением считается только объект с ok === true: null или строка
      // от RPC иначе превращались в «успех» без единого доказательства.
      if (!r || typeof r !== "object" || r.ok !== true) {
        root.note = root.failureText(method, r)
        return
      }
      root.note = (r.changed === false)
        ? String(noChangeNote || "изменений нет — команда выполнена без изменений")
        : String(successNote || "")
    })
  }
  function cycleTarget(t) {
    // route.set принимает только proxy|direct: цикл по сайту бинарный
    // «напрямую ↔ VPN», «обход DPI» включается/выключается тумблером ветки.
    // Настройки применяются при следующем on/restart VPN — приписка честная.
    var restart = "; применится при перезапуске VPN"
    if (t.id === "youtube") {
      var ytVpn = root.intendedPath(t) !== "vpn"
      root.invoke("youtube.via_vpn", { value: ytVpn },
        "клик: YouTube → " + (ytVpn ? "VPN" : "обход DPI") + restart)
      return
    }
    if (t.id === "discord") {
      var dcNext = root.intendedPath(t) === "vpn" ? "zapret" : "vpn"
      root.invoke("discord.via", { value: dcNext },
        "клик: Discord → " + (dcNext === "vpn" ? "VPN" : "обход DPI") + restart)
      return
    }
    if (t.id === "telegram") {
      var tgNext = root.intendedPath(t) === "vpn" ? "direct" : "proxy"
      // CLI `telegram <mode>` пишет ручной оверрайд всегда: changed=false здесь
      // значит лишь «действующее правило sing-box не изменилось», а настройка
      // сохранена. Обещать «уже так» нельзя — она и правда поменялась.
      root.invoke("telegram.mode", { mode: tgNext },
        "клик: Telegram → " + (tgNext === "proxy" ? "VPN" : "напрямую") + restart,
        "клик: Telegram — настройка сохранена; действующее правило не изменилось")
      return
    }
    if (t.id === "blocked") {
      // Re:filter — единственный выключатель «Заблокированных», состояние
      // берём из снапшота. Пока он включён, клик выключает, а не шлёт
      // refilter.on повторно (это перезапускало VPN без смены состояния).
      if (root.refilterEnabled === true) {
        root.invoke("refilter.off", {}, "Re:filter выключен")
        return
      }
      root.invoke("refilter.on", {}, "Re:filter включён")
      return
    }
    var next = root.intendedPath(t) === "vpn" ? "direct" : "proxy"
    var domain = root.routeDomain(t)
    // У цели без домена маршрут задаёт профиль, а не route.set: подпись
    // («Яндекс») доменом не является, отправлять её агенту нельзя.
    if (domain === "") {
      root.note = String(t.label || "поток")
        + ": у потока нет домена — маршрут меняется профилем"
      return
    }
    root.invoke("route.set", { domain: domain, path: next },
      "клик: " + t.label + " → " + (next === "proxy" ? "VPN" : "напрямую")
      + ", применится при перезапуске VPN",
      "клик: " + t.label + " — уже так, изменений нет")
  }
  // Тумблеры: агент отвечает сразу, а снапшот (и видимое состояние) — позже.
  function toggleZapret() {
    if (root.preview) { root.previewToggle("zapret"); return }
    root.invoke(root.zapretOn ? "zapret.stop" : "zapret.start", {},
      "команда отправлена — состояние обновится со следующим снапшотом")
  }
  function toggleVpn() {
    if (root.preview) { root.previewToggle("vpn"); return }
    root.invoke(root.vpnOn ? "vpn.off" : "vpn.on", {},
      "команда отправлена — состояние обновится со следующим снапшотом")
  }
  function toggleTgws() {
    if (root.preview) { root.previewToggle("tgws"); return }
    root.invoke(root.tgwsOn ? "tgws.stop" : "tgws.start", {},
      "команда отправлена — состояние обновится со следующим снапшотом")
  }

  // --- раскрытие категорий --------------------------------------------
  // Адресаты сгруппированы по категориям (YouTube, Яндекс, …); конкретные
  // домены показываются по клику. Состояние локально: ключ «ветка:категория».
  property var expanded: ({})
  // «Показать все» для ветки: снимает свёртку в «+N ещё».
  property var showAll: ({})
  function toggleShowAll(lanePath) {
    if (root.showAll[lanePath] === true) return
    var next = {}
    for (var k in root.showAll) next[k] = root.showAll[k]
    next[lanePath] = true
    root.showAll = next
  }
  function expandKey(lanePath, id) { return String(lanePath) + ":" + String(id) }
  function isExpanded(lanePath, id) {
    return root.expanded[root.expandKey(lanePath, id)] === true
  }
  function toggleExpanded(lanePath, id) {
    var key = root.expandKey(lanePath, id)
    // Новый объект: биндинг destItems (и высота ветки) должен пересчитаться.
    var next = {}
    for (var k in root.expanded) next[k] = root.expanded[k]
    next[key] = root.expanded[key] !== true
    root.expanded = next
  }
  // Клик по строке домена внутри раскрытой категории: бинарный цикл
  // «напрямую ↔ VPN», как у одиночного сайта (route.set знает только proxy|direct).
  function cycleDomainRow(row) {
    var tr = row.targetRef
    var id = tr ? String(tr.id || "") : ""
    if (id === "youtube" || id === "discord" || id === "telegram" || id === "blocked") {
      if (tr) root.cycleTarget(tr)
      return
    }
    // Строка домена несёт настоящий домен в label; без точки — это не домен,
    // и route.set такой аргумент не примет.
    var label = String(row.label || "")
    if (label.indexOf(".") <= 0) {
      root.note = label + ": не домен"
      return
    }
    // Следующий путь — по сохранённому намерению строки, а не по фактическому
    // row.path: иначе при выключенном VPN клик повторял бы «proxy».
    var base = { intended: row.intended, path: row.path }
    var next = root.intendedPath(base) === "vpn" ? "direct" : "proxy"
    root.invoke("route.set", { domain: label, path: next },
      "клик: " + label + " → " + (next === "proxy" ? "VPN" : "напрямую")
      + ", применится при перезапуске VPN",
      "клик: " + label + " — уже так, изменений нет")
  }

  // --- геометрия -------------------------------------------------------
  readonly property real srcRight: 140
  readonly property real chipLeft: 168
  readonly property real chipRight: 284
  readonly property real nodeLeft: 304
  readonly property real nodeRight: 454
  readonly property real destLeft: 470
  readonly property real minLaneH: 58
  readonly property real itemH: 16
  readonly property real itemGap: 3
  readonly property real lanePad: 7

  // --- ветки -----------------------------------------------------------
  Column {
    id: lanesColumn
    x: 0; y: 8 * root.s
    width: root.width
    spacing: 8 * root.s

    Lane { idx: 0; pathName: "direct"; title: "Напрямую"; chipLabel: "Прямо"
           chipEnabled: false; tone: root.directColor; on: true
           sub: "↓ " + root.fmtRate(root.traffic.rx) + "  ↑ " + root.fmtRate(root.traffic.tx) }
    Lane { idx: 1; pathName: "dpi"; title: "Обход DPI"
           chipLabel: root.zapretOn ? "Обход вкл" : "Обход выкл"
           tone: root.zapretTuning ? root.tuningColor : root.dpiColor
           pulse: root.zapretTuning; pulseColor: root.tuningColor
           on: root.zapretOn || root.zapretTuning
           sub: root.zapretTuning ? "подбор стратегии…"
                : (root.zapretOn ? "включён" : "выключен")
           onChipTapped: root.toggleZapret() }
    Lane { idx: 2; pathName: "vpn"; title: "VPN"
           chipLabel: root.vpnOn ? "VPN вкл" : "VPN выкл"
           tone: root.vpnSelecting ? root.selectColor : root.accent
           pulse: root.vpnSelecting; pulseColor: root.selectColor
           on: root.vpnOn || root.vpnSelecting
           sub: root.vpnSelecting ? "подбор сервера…"
                : (root.vpnOn ? (root.vpnMode === "tun" ? "туннель TUN" : "прокси")
                              : "не подключён")
           onChipTapped: root.toggleVpn() }
    Lane { idx: 3; pathName: "tgws"; title: "tg-ws"
           chipLabel: root.tgwsBroken ? "tg-ws сломан"
                      : (root.tgwsOn ? "tg-ws вкл" : "tg-ws выкл")
           // Тревожный тон только по факту пробы; None (неизвестно) — как раньше.
           tone: root.tgwsBroken ? root.urgent : root.tgwsColor
           pulse: root.tgwsBroken; pulseColor: root.urgent
           flow: !root.tgwsBroken
           broken: root.tgwsBroken
           on: root.tgwsOn
           sub: root.tgwsBroken ? "мост не работает"
                : (root.tgwsOn ? "локальный мост" : "выключен")
           onChipTapped: root.toggleTgws() }
  }

  // --- источник --------------------------------------------------------
  Rectangle {
    id: source
    x: 8 * root.s; y: lanesColumn.y
    width: (root.srcRight - 8) * root.s; height: lanesColumn.height
    radius: Style.cornerRadius > 0 ? Style.space(10) : 0
    color: root.boxFill; border.width: 1
    border.color: Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.22)
    Column {
      anchors.left: parent.left; anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      anchors.margins: Style.space(11); spacing: Style.space(3)
      Row { spacing: Style.space(6)
        Rectangle { width: 8 * root.s; height: 8 * root.s; radius: width / 2
                    anchors.verticalCenter: parent.verticalCenter; color: root.directColor }
        Text { text: "Компьютер"; color: root.foreground; font.bold: true
               font.family: root.fontFamily; font.pixelSize: root.fBody
               anchors.verticalCenter: parent.verticalCenter }
      }
      Text { width: parent.width; text: "весь исходящий трафик"; color: root.dim
             font.family: root.fontFamily; font.pixelSize: root.fCaption
             wrapMode: Text.WordWrap }
      Text { width: parent.width; text: "маршрут по умолчанию"; color: root.dim
             font.family: root.fontFamily; font.pixelSize: root.fCaption
             wrapMode: Text.WordWrap }
    }
  }

  // --- цветовая легенда путей + заметка по клику -----------------------
  Column {
    id: footer
    x: 8 * root.s
    y: lanesColumn.y + lanesColumn.height + 12 * root.s
    width: (root.baseW - 16) * root.s
    spacing: 7 * root.s

    Row {
      spacing: 12 * root.s
      Repeater {
        model: [ { p: "direct", t: "напрямую" }, { p: "dpi", t: "обход DPI" },
                 { p: "vpn", t: "VPN" }, { p: "tgws", t: "tg-ws" } ]
        delegate: Row {
          required property var modelData
          spacing: 5 * root.s
          Rectangle { width: 8 * root.s; height: 8 * root.s; radius: width / 2
                      anchors.verticalCenter: parent.verticalCenter
                      color: root.pathColor(modelData.p, true) }
          Text { text: modelData.t; color: root.dim; font.family: root.fontFamily
                 font.pixelSize: root.fCaption; anchors.verticalCenter: parent.verticalCenter }
        }
      }
    }

    Text { width: parent.width; text: root.note; color: root.dim; visible: text !== ""
           font.family: root.fontFamily; font.pixelSize: root.fCaption; wrapMode: Text.WordWrap }
  }

  implicitHeight: footer.y + footer.implicitHeight + 6 * root.s

  // --- компонент ветки -------------------------------------------------
  component Lane: Item {
    id: lane
    property int idx: 0
    property string pathName: "direct"
    property string chipLabel: ""
    property string title: ""
    property string sub: ""
    property color tone: root.foreground
    property bool on: true
    property bool chipEnabled: true
    property bool pulse: false
    property color pulseColor: root.foreground
    // Бегущая точка вдоль дорожки: у сломанной ветки движения нет — только пульс.
    property bool flow: true
    // Сломанная ветка: подпись в узле переносится на две строки — ветке нужен
    // чуть больший отступ по высоте, иначе текст вылезает за блок.
    property bool broken: false
    signal chipTapped()
    x: 0; width: root.width
    height: Math.max(root.minLaneH + (lane.broken ? root.itemH * 2 : 0),
                     root.lanePad * 2 + destItems.length * root.itemH
                     + Math.max(0, destItems.length - 1) * root.itemGap) * root.s

    // адресаты ветки: сервисы/листы по её пути + активные профили.
    // Сервис несёт список domains; раскрытый добавляет строки доменов прямо
    // в destItems — высота ветки считается по его длине. Профиль раскрывается
    // в строки сервисов (Steam · 3), а если сервис в нём один — сразу в домены.
    readonly property var destItems: {
      var top = []
      for (var i = 0; i < root.targets.length; i++) {
        var t = root.targets[i]
        var ti = (t.intended !== undefined) ? String(t.intended) : String(t.path || "direct")
        var p = root.effectivePath(ti, String(t.id || ""))
        if (p !== lane.pathName) continue
        var doms = (t.domains && t.domains.length > 0) ? t.domains : []
        // У Telegram фактический путь клиента может отличаться от маршрута
        // правил — уточняем подпись, клик и ветку не трогаем.
        var label = String(t.label || t.id || "")
        if (String(t.id || "") === "telegram" && root.telegramViaLabel !== "")
          label += " · " + root.telegramViaLabel
        top.push({ label: label, count: Number(t.count || 0),
                   path: p, intended: ti, domains: doms, id: String(t.id || ""),
                   // Намерение домена — из списка цели: общий intended у группы
                   // смешанного намерения принадлежит только первому домену.
                   domain_intents: Array.isArray(t.domain_intents) ? t.domain_intents : [],
                   isProfile: false, services: [], targetRef: t })
      }
      for (var j = 0; j < root.profilesList.length; j++) {
        var pr = root.profilesList[j]
        var pi = (pr.intended !== undefined) ? String(pr.intended) : String(pr.path || "direct")
        var pp = root.effectivePath(pi, "profile:" + String(pr.id || ""))
        if (pp !== lane.pathName) continue
        top.push({ label: String(pr.name || pr.id || ""), count: Number(pr.count || 0),
                   path: pp, intended: pi, domains: pr.domains || [], id: String(pr.id || ""),
                   // У профиля своего списка обычно нет — пустой безопасен,
                   // domainIntent упадёт на intended; клик по профилю заблокирован.
                   domain_intents: Array.isArray(pr.domain_intents) ? pr.domain_intents : [],
                   isProfile: true, services: pr.services || [], targetRef: pr })
      }
      // Не раздуваем ветку: показываем первые MAXI, остальное — «+N ещё»
      // (свёрнутые сервисы; раскрываются по клику).
      var MAXI = root.showAll[lane.pathName] === true ? top.length : 7
      var capped = top
      if (top.length > MAXI) {
        var hidden = top.length - (MAXI - 1)
        capped = top.slice(0, MAXI - 1)
        capped.push({ label: "+" + hidden + " ещё", count: 0, path: lane.pathName,
                      domains: [], id: "", isProfile: false, services: [], summary: true,
                      targetRef: null })
      }
      // Раскрытая строка вставляет участников сразу под собой. Ключ раскрытия
      // с префиксом типа: id сервиса и id профиля могут совпасть (twitch).
      var out = []
      for (var k = 0; k < capped.length; k++) {
        var it = capped[k]
        var key = it.isProfile ? "prof:" + it.id : "cat:" + it.id
        it.expandId = it.summary ? "" : key
        it.expanded = !it.summary && it.domains.length > 0
                      && root.isExpanded(lane.pathName, key)
        out.push(it)
        if (!it.expanded) continue
        // Профиль из нескольких сервисов: строка на сервис, домены — по клику.
        // Один сервис не оборачиваем: профиль и так одна строка.
        if (it.isProfile && it.services.length > 1) {
          for (var s = 0; s < it.services.length; s++) {
            var sv = it.services[s]
            var svDoms = sv.domains || []
            // Одиночный домен сервиса — та же строка домена, без обёртки.
            // intent — по индексу этого домена в общем списке цели.
            if (Number(sv.count || 0) <= 1) {
              var oneIdx = (svDoms.length > 0 && it.domains) ? it.domains.indexOf(svDoms[0]) : -1
              out.push({ label: String(svDoms[0] || sv.label || sv.id), count: 0,
                         path: it.path, intended: root.domainIntent(it, oneIdx), domains: [],
                         id: it.id + ":svc:" + String(sv.id || ""),
                         isProfile: false, summary: false, isDomainRow: true,
                         level: 1, fromProfile: true, targetRef: null })
              continue
            }
            var svKey = "svc:" + it.id + ":" + String(sv.id || "")
            var svRow = { label: String(sv.label || sv.id || ""),
                          count: Number(sv.count || 0), path: it.path,
                          intended: it.intended, domains: svDoms, id: String(sv.id || ""),
                          isProfile: false, summary: false, services: [],
                          expandId: svKey, targetRef: null,
                          expanded: root.isExpanded(lane.pathName, svKey) }
            out.push(svRow)
            if (!svRow.expanded) continue
            for (var q = 0; q < svDoms.length; q++) {
              var qIdx = it.domains ? it.domains.indexOf(svDoms[q]) : -1
              out.push({ label: String(svDoms[q]), count: 0, path: it.path,
                         intended: root.domainIntent(it, qIdx), domains: [],
                         id: svKey + ":" + String(svDoms[q]),
                         isProfile: false, summary: false, isDomainRow: true,
                         level: 2, fromProfile: true, targetRef: null })
            }
          }
          continue
        }
        for (var d = 0; d < it.domains.length; d++) {
          out.push({ label: String(it.domains[d]), count: 0, path: it.path,
                     intended: root.domainIntent(it, d), domains: [],
                     id: it.id + ":" + String(it.domains[d]),
                     isProfile: false, summary: false, isDomainRow: true, level: 1,
                     fromProfile: it.isProfile === true,
                     targetRef: it.isProfile === true ? null : it.targetRef })
        }
      }
      return out
    }

    // связи ветки (в её локальных координатах)
    Canvas {
      id: edges
      anchors.fill: parent
      onPaint: {
        var ctx = getContext("2d"); ctx.reset(); var s = root.s
        var cy = lane.height / 2
        var col = (lane.pathName === "tgws" && root.tgwsBroken)
          ? root.urgent
          : root.pathColor(lane.pathName === "tgws" ? "tgws" : lane.pathName, lane.on)
        function dash(x0, x1) {
          ctx.strokeStyle = col; ctx.lineWidth = 1.3 * s; ctx.setLineDash([4 * s, 4 * s])
          ctx.beginPath(); ctx.moveTo(x0 * s, cy); ctx.lineTo(x1 * s, cy); ctx.stroke()
          ctx.setLineDash([])
        }
        function arrow(x0, x1) {
          ctx.strokeStyle = col; ctx.lineWidth = 1.5 * s; ctx.beginPath()
          ctx.moveTo(x0 * s, cy); ctx.lineTo(x1 * s, cy); ctx.stroke()
          var a = 6
          ctx.fillStyle = col; ctx.beginPath()
          ctx.moveTo(x1 * s, cy)
          ctx.lineTo((x1 - a) * s, cy - a * s)
          ctx.lineTo((x1 - a) * s, cy + a * s)
          ctx.closePath(); ctx.fill()
        }
        // Сломанный мост никуда не ведёт: вместо стрелки к адресатам — крест.
        function cross(x) {
          var a = 5 * s
          ctx.strokeStyle = col; ctx.lineWidth = 1.7 * s; ctx.lineCap = "round"
          ctx.beginPath(); ctx.moveTo(x - a, cy - a); ctx.lineTo(x + a, cy + a); ctx.stroke()
          ctx.beginPath(); ctx.moveTo(x + a, cy - a); ctx.lineTo(x - a, cy + a); ctx.stroke()
          ctx.lineCap = "butt"
        }
        dash(root.srcRight, root.chipLeft)
        if (lane.idx > 0 && !lane.on) return
        arrow(root.chipRight, root.nodeLeft)
        if (lane.broken) {
          cross((root.nodeRight + root.destLeft) / 2 * s)
        } else {
          arrow(root.nodeRight, root.destLeft)
        }
      }
    }
    Connections { target: lane; function onHeightChanged() { edges.requestPaint() } }
    Connections { target: lane; function onOnChanged() { edges.requestPaint() } }
    Connections { target: root; function onWidthChanged() { edges.requestPaint() } }

    // бегущая точка вдоль дорожки
    Item {
      id: mover
      width: 10; height: 10
      y: lane.height / 2 - height / 2
      visible: lane.on && lane.flow && lane.destItems.length > 0
      property real t: 0
      x: (root.srcRight + (root.destLeft - root.srcRight) * mover.t) * root.s - width / 2
      Rectangle { anchors.centerIn: parent; width: 6 * root.s; height: 6 * root.s
                  radius: width / 2
                  color: root.pathColor(lane.pathName === "tgws" ? "tgws" : lane.pathName, lane.on) }
      // Строгое сравнение: lane.on/flow приходят из снапшота и бывают не bool,
      // а running объявлен bool — иначе QML ругался «Unable to assign».
      NumberAnimation on t {
        from: 0; to: 1; duration: 1400; loops: Animation.Infinite
        running: lane.on === true && lane.flow === true && lane.destItems.length > 0
      }
    }

    // тумблер
    Rectangle {
      id: chip
      x: root.chipLeft * root.s; y: (lane.height - height) / 2
      width: (root.chipRight - root.chipLeft) * root.s; height: 30 * root.s
      radius: height / 2
      color: lane.on ? Qt.rgba(lane.tone.r, lane.tone.g, lane.tone.b, 0.16)
                    : Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.04)
      border.width: 1
      border.color: lane.on ? Qt.rgba(lane.tone.r, lane.tone.g, lane.tone.b, 0.6) : root.hairline
      Text { anchors.centerIn: parent; width: parent.width - 10 * root.s
             text: lane.chipLabel; color: lane.on ? lane.tone : root.dim
             font.family: root.fontFamily; font.pixelSize: root.fCaption
             elide: Text.ElideRight; horizontalAlignment: Text.AlignHCenter }
      MouseArea { anchors.fill: parent; enabled: lane.chipEnabled; cursorShape: Qt.PointingHandCursor
                  onClicked: lane.chipTapped() }
    }

    // узел маршрута
    Rectangle {
      x: root.nodeLeft * root.s; y: 0
      width: (root.nodeRight - root.nodeLeft) * root.s; height: lane.height
      radius: Style.cornerRadius > 0 ? Style.space(9) : 0
      color: root.boxFill
      border.width: 1
      border.color: lane.on ? Qt.rgba(lane.tone.r, lane.tone.g, lane.tone.b, 0.6) : root.hairline
      Column {
        anchors.left: parent.left; anchors.right: parent.right
        anchors.verticalCenter: parent.verticalCenter
        anchors.margins: Style.space(9); spacing: Style.space(1)
        Row { width: parent.width; spacing: Style.space(6)
          Rectangle { width: 8 * root.s; height: 8 * root.s; radius: width / 2
                      anchors.verticalCenter: parent.verticalCenter
                      color: lane.on ? lane.tone : root.dim }
          Text { text: lane.title; color: lane.on ? root.foreground : root.dim
                 font.bold: true; font.family: root.fontFamily; font.pixelSize: root.fBodySmall
                 anchors.verticalCenter: parent.verticalCenter; elide: Text.ElideRight
                 width: parent.width - 8 * root.s - parent.spacing }
        }
        Text { width: parent.width; text: lane.sub; visible: text !== ""
               color: root.dim; font.family: root.fontFamily
               font.pixelSize: root.fCaption
               wrapMode: Text.WordWrap; maximumLineCount: 2
               elide: Text.ElideRight }
      }
    }

    // адресаты + профили ветки
    Rectangle {
      x: root.destLeft * root.s; y: 0
      // Сломанный мост никуда не ведёт — пустой блок адресатов не показываем.
      visible: !lane.broken
      width: (root.baseW - root.destLeft - 8) * root.s; height: lane.height
      radius: Style.cornerRadius > 0 ? Style.space(9) : 0
      color: root.boxFill
      border.width: 1
      border.color: lane.on ? root.hairline : Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.07)
      Column {
        anchors.left: parent.left; anchors.right: parent.right
        anchors.verticalCenter: parent.verticalCenter
        // Отступы тоже поджимаются вместе с коробкой, чтобы тексту осталось место.
        anchors.leftMargin: Math.max(4, 9 * root.s)
        anchors.rightMargin: Math.max(3, 6 * root.s)
        spacing: root.itemGap * root.s
        Repeater {
          model: lane.destItems
          delegate: Item {
            id: destRow
            required property var modelData
            readonly property bool isDomainRow: modelData.isDomainRow === true
            // Раскрывается только строка с участниками: сервис, профиль.
            readonly property bool canExpand: !isDomainRow
                                              && String(modelData.expandId || "") !== ""
                                              && modelData.domains !== undefined
                                              && modelData.domains.length > 0
            readonly property bool hasBadge: !isDomainRow && Number(modelData.count || 0) > 0
            // Уровень вложенности: 0 — адресат, 1 — сервис/домен профиля,
            // 2 — домен внутри сервиса профиля.
            readonly property int level: modelData.level !== undefined ? Number(modelData.level)
                                           : (isDomainRow ? 1 : 0)
            readonly property real indent: level * 12 * root.s
            readonly property real dotW: (isDomainRow ? 6 : 7) * root.s
            // Слот под маркер: цветная точка пути или «▣» профиля.
            readonly property real glyphW: modelData.isProfile === true
                                           ? Math.max(dotW, root.fCaption) : dotW
            readonly property real gap: 4 * root.s
            width: parent ? parent.width : 0
            height: root.itemH * root.s

            Rectangle { visible: modelData.isProfile !== true
                        x: destRow.indent
                        width: destRow.dotW; height: width; radius: width / 2
                        anchors.verticalCenter: parent.verticalCenter
                        color: root.pathColor(String(modelData.path || "direct"), lane.on) }
            Text { visible: modelData.isProfile === true; text: "▣"
                   x: destRow.indent; width: destRow.glyphW
                   color: root.pathColor(String(modelData.path || "direct"), lane.on)
                   font.family: root.fontFamily; font.pixelSize: root.fCaption
                   anchors.verticalCenter: parent.verticalCenter
                   elide: Text.ElideRight }
            // Шеврон раскрытия — крайний справа.
            Text { id: chevron; visible: destRow.canExpand
                   text: modelData.expanded === true ? "▾" : "▸"
                   color: root.dim
                   font.family: root.fontFamily; font.pixelSize: root.fCaption
                   anchors.right: parent.right; anchors.verticalCenter: parent.verticalCenter }
            // Счётчик — отдельный бейдж, а не «Label · 12» внутри строки.
            Rectangle {
              id: badge
              visible: destRow.hasBadge
              anchors.right: chevron.visible ? chevron.left : parent.right
              anchors.rightMargin: (chevron.visible ? destRow.gap : 0) + 2 * root.s
              anchors.verticalCenter: parent.verticalCenter
              width: badgeText.implicitWidth + 6 * root.s
              height: Math.max(10 * root.s, root.fCaption + 3)
              radius: height / 2
              color: lane.on ? Qt.rgba(lane.tone.r, lane.tone.g, lane.tone.b, 0.16)
                             : Qt.rgba(root.foreground.r, root.foreground.g, root.foreground.b, 0.08)
              Text { id: badgeText; anchors.centerIn: parent
                     text: String(Number(modelData.count || 0))
                     color: lane.on ? lane.tone : root.dim
                     font.family: root.fontFamily; font.pixelSize: root.fCaption }
            }
            // Подпись занимает ровно остаток строки: между маркером и бейджем/шевроном.
            Text {
              x: destRow.indent + destRow.glyphW + destRow.gap
              width: Math.max(0, parent.width - x
                              - (badge.visible ? badge.width + destRow.gap : 0)
                              - (chevron.visible ? chevron.implicitWidth + destRow.gap : 0))
              text: String(modelData.label || "")
              color: destRow.isDomainRow ? root.dim : (lane.on ? root.foreground : root.dim)
              font.bold: modelData.isProfile === true
              font.family: root.fontFamily; font.pixelSize: root.fCaption
              anchors.verticalCenter: parent.verticalCenter
              elide: Text.ElideRight
            }
            MouseArea {
              anchors.fill: parent; cursorShape: Qt.PointingHandCursor
              onClicked: {
                if (modelData.summary) {
                  root.toggleShowAll(lane.pathName)
                  return
                }
                if (destRow.isDomainRow) {
                  // Домен внутри профиля задаётся профилем — здесь только подпись.
                  if (modelData.fromProfile === true)
                    root.note = modelData.label + " — домен профиля, меняется профилем"
                  else
                    root.cycleDomainRow(modelData)
                  return
                }
                if (destRow.canExpand) {
                  root.toggleExpanded(lane.pathName, modelData.expandId)
                  return
                }
                if (modelData.targetRef) root.cycleTarget(modelData.targetRef)
              }
            }
          }
        }
        Text { visible: lane.destItems.length === 0; text: "—"; color: root.dim
               font.family: root.fontFamily; font.pixelSize: root.fCaption }
      }
    }

    // Пульс активности (подбор стратегии/сервера): подсветка узла маршрута
    // своим цветом — cyan для стратегии, violet для подбора сервера.
    Rectangle {
      visible: lane.pulse
      x: root.nodeLeft * root.s; y: 0
      width: (root.nodeRight - root.nodeLeft) * root.s; height: lane.height
      radius: Style.cornerRadius > 0 ? Style.space(9) : 0
      color: "transparent"
      border.width: 2 * root.s
      border.color: lane.pulseColor
      opacity: 0.25
      SequentialAnimation on opacity {
        running: lane.pulse; loops: Animation.Infinite
        NumberAnimation { to: 0.75; duration: 700; easing.type: Easing.InOutQuad }
        NumberAnimation { to: 0.20; duration: 700; easing.type: Easing.InOutQuad }
      }
    }
  }
}

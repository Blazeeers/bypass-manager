pragma ComponentBehavior: Bound

// Демо-конфиг Quickshell для Ф1b-1: показывает каркас панели без живой
// оболочки. Как spike/, внутри demo/ лежат симлинки components и pages:
// Quickshell не резолвит импорт вне корня конфига.
//
// Запуск (из корня репозитория):
//   QML_IMPORT_PATH=/tmp/opencode/qmlmods \
//   OMAVPN_CTL=/bin/false \
//     timeout 15s qs -p "$PWD/shell-plugin/bypass-status/demo"
//
// QML_IMPORT_PATH нужен для qs.Commons (Style/Color из /usr/share/omarchy/shell);
// OMAVPN_CTL=/bin/false не даёт Backend поднять настоящий omavpnctl, пока
// агента нет. Через ~5 с печатает значения и выходит.
import QtQuick
import Quickshell
import Quickshell.Wayland
import qs.Commons
import qs.Commons as Commons
import "components"
import "pages"

ShellRoot {
  id: root

  readonly property var tabs: [
    { id: "dashboard", label: "Главная" },
    { id: "traffic", label: "Трафик" },
    { id: "profiles", label: "Профили" },
    { id: "history", label: "История" },
    { id: "settings", label: "Настройки" }
  ]
  property int currentIndex: 0
  property int ticks: 0
  property bool wizardOpen: false

  // Пока агента нет, показываем правдоподобный снимок: демо должно проверять
  // вёрстку, а не ждать systemd-юнит.
  function mkTraffic() {
    var series = []
    var base = 1765000000
    for (var i = 0; i < 60; i++) {
      var rx = Math.round(400000 + 900000 * Math.abs(Math.sin(i / 7))
                          + 250000 * Math.abs(Math.cos(i / 3)))
      var tx = Math.round(120000 + 300000 * Math.abs(Math.sin(i / 9 + 1)))
      series.push([base + i, rx, tx])
    }
    var last = series[series.length - 1]
    return {
      rx: last[1], tx: last[2], rx_total: 987654321, tx_total: 123456789,
      series: series, iface: "omavpn0", updated: last[0]
    }
  }

  readonly property var sample: ({
    rev: 1841,
    updated: 1765000000,
    // Намерение и пути сервисов: карточки «Стандартных» в «Профилях» читают
    // их, чтобы быть активными без живого агента.
    intent: {
      desired: "on", autoconnect: true, autoheal: true, quiet: false,
      theme: "auto", youtube_via_vpn: false, discord_via: "zapret",
      blocked_list_enabled: true
    },
    telegram_path: {
      setting: "auto", now: "direct", direct_ok: true, probed: true,
      ts: 1764999900, source: "tgws", usage: "tgws", client: "tgws"
    },
    icon: { level: "ok", busy: false },
    vpn: {
      installed: true, state: "on", mode: "tun", stack: "gvisor",
      uptime: 4200, profile_index: 0, profile_name: "Автоматический выбор",
      node_index: 2, node_name: "proxy-11",
      socks_port: 10808, http_port: 10809, caps_ok: true, last_error: ""
    },
    health: {
      checked: Math.floor(Date.now()/1000) - 120, stale: false, level: "ok", verdict: "ok",
      summary: "всё работает",
      items: [
        { id: "youtube", name: "YouTube", state: "ok", detail: "страница + видео 1.2 МБ", ms: 840 },
        { id: "discord", name: "Discord", state: "ok", detail: "обход DPI", ms: 120 },
        { id: "deepseek", name: "DeepSeek", state: "warn", detail: "медленно", ms: 2400 },
        { id: "telegram", name: "Telegram", state: "ok", detail: "WS 0 ошибок", ms: 60 },
        { id: "telegram_api", name: "Telegram API (VPN)", state: "ok",
          detail: "HTTP 200 · 0.2 с", ms: 200 }
      ]
    },
    netmap: {
      vpn_on: true, zapret_active: true, tgws_on: true, telegram_via: "tgws",
      vpn_mode: "tun", vpn_server: "Германия · auto", tun_iface: "omavpn0",
      targets: [
        { id: "youtube", label: "YouTube", path: "vpn", reason: "youtube_via_vpn",
          count: 12, domains: ["googlevideo.com", "youtu.be", "youtube-nocookie.com",
            "youtube.com", "youtube.googleapis.com", "youtubeeducation.com",
            "youtubegaming.com", "youtubei.googleapis.com", "youtubekids.com",
            "youtubemusic.com", "ytimg.com", "ytstatic.com"] },
        { id: "discord", label: "Discord", path: "dpi", reason: "discord_via=zapret",
          count: 0, domains: [] },
        { id: "telegram", label: "Telegram", path: "direct", reason: "локальный прокси",
          count: 0, domains: [] },
        { id: "blocked", label: "Заблокированные", path: "vpn", reason: "Re:filter", count: 1284,
          domains: [] },
        { id: "svc:yandex", label: "Яндекс", path: "direct", reason: "российский сервис",
          count: 7, domains: ["webdav.yandex.ru", "ya.ru", "yandex-team.ru", "yandex.com",
            "yandex.net", "yandex.ru", "yastatic.net"] },
        { id: "svc:deepseek", label: "DeepSeek", path: "direct", reason: "российский сервис",
          count: 2, domains: ["deepseek.ai", "deepseek.com"] },
        { id: "svc:tailscale", label: "Tailscale", path: "direct", reason: "свой меш",
          count: 3, domains: ["tailscale.com", "tailscale.io", "ts.net"] },
        { id: "svc:max", label: "MAX", path: "direct", reason: "российский сервис",
          count: 1, domains: ["max.ru"] }
      ],
      paths: {}
    },
    traffic: root.mkTraffic(),
    updates: {
      checked: 1764990000, outdated: ["zapret"], error: "", cached: true,
      components: {
        zapret: { installed: "1.2", latest: "1.3", outdated: true },
        tgws: { installed: "1.0", latest: "1.0", outdated: false },
        "xray-core": { installed: "25.9.11", latest: "25.9.11", outdated: false }
      },
      program: { label: "omavpn", installed: "4.0.0", latest: "4.0.0", outdated: false }
    },
    activity: [
      { ts: 1764999700, kind: "heal", text: "поднят tg-ws-proxy" },
      { ts: 1764999000, kind: "audit", text: "маршрут youtube.com → proxy" }
    ],
    diagnose: {
      level: "degraded",
      items: [
        { id: "health_down", severity: "error", title: "VPN не отвечает",
          detail: "проверка Telegram упала дважды подряд",
          fix_action: "vpn.restart", fix_label: "Перезапустить VPN",
          facts: ["health=down", "uptime 4200 с"] },
        { id: "zapret_inactive", severity: "warn", title: "Обход DPI выключен",
          detail: "YouTube идёт через VPN, тратится трафик",
          fix_action: "zapret.start", fix_label: "Поднять zapret",
          facts: ["zapret.service=masked"] }
      ]
    }
  })
  readonly property bool agentLive: Backend.snapshot !== null && Backend.snapshot !== undefined
    && Number(Backend.snapshot.rev || 0) > 0
  readonly property var shown: root.agentLive ? Backend.snapshot : root.sample

  // Демо-данные VPN: VpnCard в режиме previewModel не зовёт Backend, поэтому
  // раскрытие «Регионы и серверы» и клики работают без агента и без VPN.
  readonly property var vpnPreviewModel: ({
    profiles: [
      { index: 0, name: "Автовыбор", servers: 6 },
      { index: 1, name: "Нидерланды", servers: 4 },
      { index: 2, name: "США", servers: 3 }
    ],
    nodes: [
      { index: 0, name: "proxy-04", delay: 214, alive: true },
      { index: 1, name: "proxy-07", delay: 486, alive: true },
      { index: 2, name: "proxy-11", delay: 92, alive: true },
      { index: 3, name: "proxy-13", delay: 1120, alive: true },
      { index: 4, name: "proxy-14", delay: 0, alive: false }
    ],
    best: { profile_index: 0, node_index: 2, name: "proxy-11", delay: 92 }
  })

  // Профили (Ф3b): демо-набор; и граф, и страница «Профили» читают ОДИН
  // список, поэтому включение профиля сразу видно в графе. Есть и кастомный
  // профиль «Мой сервер» со своими доменами.
  property var demoProfiles: [
    { id: "twitch", name: "Twitch-стрим", kind: "stream", path: "proxy",
      domains: ["twitch.tv", "ttvnw.net", "jtvnw.net", "twitchcdn.net",
                "ext-twitch.tv", "twitchsvc.net", "twitchvideo.com"],
      process_only: false, builtin: true, enabled: true },
    { id: "steam-downloads", name: "Steam-загрузки", kind: "launcher", path: "direct",
      domains: ["steamcontent.com", "steamstatic.com", "steamcdn-a.akamaihd.net"],
      process_only: false, builtin: true, enabled: true },
    { id: "steam-remoteplay", name: "Steam Remote Play", kind: "stream", path: "direct",
      domains: ["steampowered.com", "steamcommunity.com", "steamusercontent.com"],
      process_only: false, builtin: true, enabled: true },
    { id: "roblox", name: "Roblox", kind: "game", path: "proxy",
      domains: ["roblox.com", "rbxcdn.com", "robloxlabs.com"],
      process_only: false, builtin: true, enabled: false },
    { id: "obs", name: "OBS", kind: "video", path: "direct", domains: [],
      process_only: true, builtin: true, enabled: false },
    { id: "my-site", name: "Мой сервер", kind: "custom", path: "direct",
      domains: ["rtmp.example.ru", "vault.example.ru"],
      process_only: false, builtin: false, enabled: true }
  ]
  readonly property var profilesPreview: ({
    templates: [
      { id: "cs2", name: "CS2", kind: "game", path: "direct", domains: [], process_only: true },
      { id: "dota2", name: "Dota 2", kind: "game", path: "direct",
        domains: ["dota2.com", "valvesoftware.com"], process_only: false },
      { id: "roblox", name: "Roblox", kind: "game", path: "proxy",
        domains: ["roblox.com", "rbxcdn.com", "robloxlabs.com"], process_only: false },
      { id: "twitch", name: "Twitch-стрим", kind: "stream", path: "proxy",
        domains: ["twitch.tv", "ttvnw.net", "jtvnw.net", "twitchcdn.net", "ext-twitch.tv"],
        process_only: false },
      { id: "steam-downloads", name: "Steam-загрузки", kind: "launcher", path: "direct",
        domains: ["steamcontent.com", "steamstatic.com", "steamcdn-a.akamaihd.net"],
        process_only: false },
      { id: "steam-remoteplay", name: "Steam Remote Play", kind: "stream", path: "direct",
        domains: ["steampowered.com", "steamcommunity.com", "steamusercontent.com"],
        process_only: false },
      { id: "obs", name: "OBS", kind: "video", path: "direct", domains: [], process_only: true },
      { id: "discord-voice", name: "Голос Discord", kind: "voice", path: "direct",
        domains: [], process_only: true }
    ],
    profiles: root.demoProfiles
  })

  // Активные профили для графа: включённые и с доменами (proxy → vpn).
  readonly property var netmapProfiles: {
    var out = []
    for (var i = 0; i < root.demoProfiles.length; i++) {
      var p = root.demoProfiles[i]
      if (p.enabled !== true || !p.domains || p.domains.length === 0) continue
      out.push({ id: p.id, name: p.name, kind: p.kind,
                 path: String(p.path) === "proxy" ? "vpn" : "direct",
                 domains: p.domains, count: p.domains.length })
    }
    return out
  }
  function onDemoProfileToggled(id, enabled) {
    var next = []
    for (var i = 0; i < root.demoProfiles.length; i++) {
      var p = root.demoProfiles[i]
      var copy = ({})
      for (var k in p) copy[k] = p[k]
      if (String(p.id) === String(id)) copy.enabled = enabled
      next.push(copy)
    }
    root.demoProfiles = next
  }

  // Переключаемые в превью ветки графа (VPN / DPI / tg-ws).
  property bool demoVpn: true
  property bool demoZapret: true
  property bool demoTgws: true
  readonly property var netmapOverride: {
    var base = root.sample.netmap
    var out = ({})
    for (var k in base) out[k] = base[k]
    out.vpn_on = root.demoVpn
    out.zapret_active = root.demoZapret
    out.tgws_on = root.demoTgws
    out.telegram_via = root.demoTgws ? "tgws" : (root.demoVpn ? "vpn" : "direct")
    return out
  }
  function onDemoToggle(kind) {
    if (kind === "vpn") root.demoVpn = !root.demoVpn
    else if (kind === "zapret") root.demoZapret = !root.demoZapret
    else if (kind === "tgws") root.demoTgws = !root.demoTgws
  }

  readonly property int previewProcessOnly: {
    var count = 0
    var list = root.profilesPreview.profiles
    for (var i = 0; i < list.length; i++) if (list[i].process_only === true) count += 1
    return count
  }

  readonly property int previewEnabled: {
    var count = 0
    var list = root.profilesPreview.profiles
    for (var i = 0; i < list.length; i++) if (list[i].enabled === true) count += 1
    return count
  }

  // Настройки (Ф5b): два сценария и мастер на шаге «Стратегия».
  // SettingsPage в preview ничего не зовёт и не пишет.
  readonly property var settingsPreview: ({
    presets: [
      { id: "just", title: "Просто работает",
        hint: "Проблемное — через обход DPI и tg-ws, VPN только как резерв. YouTube — через DPI.",
        values: { routing_mode: "normal", youtube_via_vpn: false,
                  blocked_list_enabled: true, discord_via: "zapret", strict_route: false } },
      { id: "max", title: "Максимум",
        hint: "Весь трафик через VPN, Discord тоже, строгая маршрутизация (kill switch).",
        values: { routing_mode: "all", youtube_via_vpn: true,
                  blocked_list_enabled: true, discord_via: "vpn", strict_route: true } }
    ],
    active: {
      id: "just", active: true, changed: false,
      changed_keys: [],
      values: { routing_mode: "normal", youtube_via_vpn: false,
                blocked_list_enabled: true, discord_via: "zapret", strict_route: false }
    },
    settings: {
      autoconnect: true, autoheal: true, quiet: false, theme: "auto",
      youtube_via_vpn: false, discord_via: "zapret",
      routing_mode: "normal", blocked_list_enabled: true
    },
    checks: [
      { id: "cf", name: "Cloudflare", kind: "tcp", target: "1.1.1.1:443",
        important: true, route: "auto", order: 1 },
      { id: "gh", name: "GitHub", kind: "https", target: "https://api.github.com",
        expect_status: 200, important: false, route: "proxy", order: 2 }
    ],
    uninstall: {
      ok: true, remove_settings: false,
      settings_dir: "/home/user/.config/omavpn",
      files: [
        "/home/user/.local/bin/omavpn",
        "/home/user/.local/bin/omavpn-guard",
        "/home/user/.local/bin/bypass-status",
        "/home/user/.local/bin/omavpn-updater",
        "/home/user/.config/omarchy/plugins/io.github.blazeeers.omavpn",
        "/home/user/.config/systemd/user/omavpn-guard.service",
        "/home/user/.config/systemd/user/omavpn-updates.timer"
      ]
    },
    updates: { checked: 1764990000, outdated: [],
               program: { installed: "4.0.0-dev", latest: "", outdated: false },
               components: {} },
    telegram: root.telegramPreview,
    wizard: {
      ok: true, step: "strategy", index: 5, total: 8,
      steps: ["transfer", "components", "vpn", "telegram",
              "profiles", "strategy", "verify", "autostart"],
      done: ["transfer", "components", "vpn", "telegram", "profiles"],
      skipped: [], needed: true, finished: false
    }
  })

  // История (Ф6b): сводка и несколько переходов для графика и ленты.
  readonly property var historyPreview: ({
    summary: {
      uptime: 92, failures: 2, switches: 1, heals: 1,
      checks: 48, window: 24
    },
    rows: [
      { at: 1764990000, level: "ok", verdict: "ok", vpn: "on", node: "proxy-11" },
      { at: 1764991800, level: "ok", verdict: "ok", vpn: "on", node: "proxy-11" },
      { at: 1764993600, level: "degraded", verdict: "degraded", vpn: "on", node: "proxy-11" },
      { at: 1764994200, level: "ok", verdict: "ok", vpn: "on", node: "proxy-13" },
      { at: 1764996000, level: "down", verdict: "down", vpn: "on", node: "proxy-13" },
      { at: 1764996600, level: "ok", verdict: "ok", vpn: "on", node: "proxy-13" },
      { at: 1764998400, level: "ok", verdict: "ok", vpn: "on", node: "proxy-13" }
    ]
  })

  // Telegram (Ф7b): SOCKS5 Xray, ссылка без секрета, вход Bot API и
  // фактический путь клиента. Секрет не выводится: его отдаёт только
  // telegram.secret по кнопке.
  readonly property var telegramPreview: ({
    ok: true, mode: "xray", client: "socks5",
    socks_host: "127.0.0.1", socks_port: 10808,
    socks_url: "tg://socks?server=127.0.0.1&port=10808",
    tg_host: "127.0.0.1", tg_port: 1443,
    tg_url: "tg://proxy?server=127.0.0.1&port=1443&secret=dd1f…",
    mtproto_url: "tg://proxy?server=127.0.0.1&port=1443&secret=dd1f…",
    api_proxy: "http://127.0.0.1:10810",
    api_env: "HTTPS_PROXY=http://127.0.0.1:10810",
    auto_switch_hint: "В Telegram Desktop добавьте оба прокси: MTProto 1443 "
      + "первым, SOCKS5 10808 вторым, и включите автопереключение",
    secret_configured: true, tgws_running: false,
    instructions: [
      "Откройте Telegram Desktop → Настройки → Продвинутые → Тип подключения.",
      "Выберите SOCKS5, сервер 127.0.0.1, порт 10808; логин и пароль не нужны.",
      "SOCKS5 появится, когда VPN поднят: прокси слушает только при запущенном Xray.",
      "Если фото и видео не грузятся, очистите поле DC→IP в настройках прокси."
    ]
  })

  // Аварийное выключение (Ф7b): честный отчёт, zapret без прав — skipped.
  readonly property var panicPreview: ({
    ok: true,
    steps: [
      { name: "vpn", result: "done", reason: "sing-box остановлен, TUN снят" },
      { name: "tgws", result: "done", reason: "tg-ws-proxy.service остановлена" },
      { name: "zapret", result: "skipped",
        reason: "системная служба zapret требует прав: остановите её через polkit" },
      { name: "settings", result: "done", reason: "autoconnect выключен" },
      { name: "internet", result: "done", reason: "прямой интернет есть" }
    ]
  })

  // Отчёт updates.update_all для демо: клики показывают этот образец.
  readonly property var updatesPreviewResult: ({
    ok: true, updated: ["zapret"], failed: [], rolled_back: [], errors: {}
  })

  readonly property var pages: [root.dashboardPage, root.trafficPage, root.profilesPage, root.historyPage, root.settingsPage]
  readonly property Component dashboardPage: Component {
    DashboardPage {
      snapshot: root.shown
      panicPreview: root.panicPreview
      presetsPreview: ({ presets: root.settingsPreview.presets,
                        active: root.settingsPreview.active })
      profilesOverride: root.netmapProfiles
      netmapOverride: root.netmapOverride
      onPreviewToggle: root.onDemoToggle(kind)
      preview: !root.agentLive
    }
  }
  readonly property Component trafficPage: Component {
    TrafficPage { snapshot: root.shown }
  }
  readonly property Component profilesPage: Component {
    ProfilesPage {
      snapshot: root.shown
      previewModel: root.profilesPreview
      onProfileToggled: root.onDemoProfileToggled(id, enabled)
    }
  }
  readonly property Component historyPage: Component {
    HistoryPage { previewModel: root.historyPreview }
  }
  readonly property Component settingsPage: Component {
    SettingsPage { snapshot: root.shown; previewModel: root.settingsPreview; vpnPreview: root.vpnPreviewModel }
  }

  PanelWindow {
    id: win
    visible: true
    anchors { top: true; bottom: true; left: true; right: true }
    color: "transparent"
    exclusionMode: ExclusionMode.Ignore
    WlrLayershell.namespace: "omavpn-v4-demo"
    WlrLayershell.layer: WlrLayer.Overlay
    WlrLayershell.keyboardFocus: WlrKeyboardFocus.OnDemand

    Item {
      anchors.fill: parent
      focus: true
      Keys.onEscapePressed: Qt.exit(0)
    }

    // Карточка как в KeyboardPanel: тот же радиус, фон и рамка темы.
    Rectangle {
      id: card
      width: Math.min(660, parent.width - Style.space(48))
      height: parent.height - Style.space(48)
      anchors.centerIn: parent
      radius: Style.cornerRadius > 0 ? Style.space(12) : 0
      color: Commons.Color.background
      border.width: Math.max(1, Style.space(1))
      border.color: Commons.Color.accent

      Column {
        anchors.fill: parent
        anchors.margins: Style.spacing.popupPadding
        spacing: Style.space(10)

        Header {
          id: header
          width: parent.width
          snapshot: root.shown
          foreground: Commons.Color.foreground
          accent: Commons.Color.accent
          urgent: Commons.Color.urgent
        }

        TabStrip {
          id: strip
          width: parent.width
          model: root.tabs
          currentIndex: root.currentIndex
          foreground: Commons.Color.foreground
          accent: Commons.Color.accent
          onActivated: function(index) { root.currentIndex = index }
        }

        Flickable {
          width: parent.width
          height: Math.max(0, parent.height - header.implicitHeight
                           - strip.implicitHeight - parent.spacing * 2)
          contentWidth: width
          contentHeight: view.implicitHeight
          clip: true
          boundsBehavior: Flickable.StopAtBounds
          interactive: contentHeight > height

          TabView {
            id: view
            width: parent.width
            model: root.pages
            currentIndex: root.currentIndex
          }
        }
      }

      // Мастер (Ф5b): демонстрируется поверх настроек на шаге «Стратегия».
      // preview: true — переходы локальны, wizard.* у агента не зовутся.
      Wizard {
        id: wizardDemo
        anchors.fill: parent
        opened: root.wizardOpen
        preview: true
        previewModel: root.settingsPreview.wizard
        onClosed: root.wizardOpen = false
      }
    }
  }

  Component.onCompleted: {
    console.log("DEMO start", JSON.stringify({
      socket: Backend.socketPath,
      ctl: Backend.ctlPath,
      tabs: root.tabs.length
    }))
  }

  Connections {
    target: Backend

    function onSnapshotChanged() {
      var snap = Backend.snapshot || {}
      if (Number(snap.rev || 0) <= 0) return
      console.log("DEMO agent state rev=" + snap.rev
        + " level=" + (snap.icon ? snap.icon.level : "?"))
    }

    function onLastErrorChanged() {
      if (Backend.lastError !== "") console.log("DEMO backend note:", Backend.lastError)
    }
  }

  Timer {
    interval: 1000
    repeat: true
    running: true
    onTriggered: {
      root.ticks += 1
      if (root.ticks === 2) {
        console.log("DEMO values", JSON.stringify({
          source: root.agentLive ? "agent" : "sample",
          rev: root.shown.rev,
          level: root.shown.icon.level,
          tabs: strip.model.length,
          profiles: root.vpnPreviewModel.profiles.length,
          servers: root.vpnPreviewModel.nodes.length,
          profileCards: root.profilesPreview.profiles.length,
          processOnly: root.previewProcessOnly,
          templates: root.profilesPreview.templates.length,
          preset: String(root.settingsPreview.active.id),
          presetChanged: root.settingsPreview.active.changed === true,
          wizardStep: wizardDemo.step,
          wizardProgress: (wizardDemo.stepIndex + 1) + "/" + wizardDemo.total,
          telegramMode: root.telegramPreview.mode,
          telegramSocks: root.telegramPreview.socks_host + ":"
            + root.telegramPreview.socks_port,
          panicSteps: root.panicPreview.steps.length,
          panicSkipped: root.panicPreview.steps.filter(function(step) {
            return step.result === "skipped"
          }).length,
          uninstallFiles: root.settingsPreview.uninstall.files.length,
          updateRows: Object.keys(root.sample.updates.components).length + 1,
          connected: Backend.connected
        }))
        console.log("profiles=" + root.profilesPreview.profiles.length
          + ", enabled=" + root.previewEnabled
          + ", hasProcessOnly=" + (root.previewProcessOnly > 0))
      }
      if (root.ticks === 3) {
        // Гасим мастер, чтобы был виден экран настроек под ним.
        root.wizardOpen = false
        console.log("DEMO settings visible: wizard closed, section rows rendered")
      }
      if (root.ticks === 5 && Quickshell.env("OMAVPN_DEMO_KEEP") !== "1") {
        console.log("DEMO done")
        Qt.exit(0)
      }
    }
  }
}

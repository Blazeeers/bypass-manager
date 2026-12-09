pragma ComponentBehavior: Bound

// Всплывающая панель v4: фиксированная шапка, вкладки и прокручиваемое тело.
//
// Наследует qs.Ui.KeyboardPanel — ту же базу, что рабочая Panel.qml: карточка
// сама позиционируется у иконки бара, закрывается кликом вне и умеет
// клавиатуру. Здесь только содержимое: Header + TabStrip + Flickable/TabView.
//
// Никаких таймеров лечения здесь нет: панель рисует переданный snapshot и
// отдаёт наружу сигналы closed/settingsRequested.
import QtQuick
import QtQuick.Controls
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "../pages"

KeyboardPanel {
  id: root

  // Снимок состояния агента (Backend.snapshot); страницы читают его отсюда.
  property var snapshot: ({})
  property int currentIndex: 0

  // Демо-данные профилей: если заданы, вкладка «Профили» работает без агента.
  property var profilesPreview: null
  // Демо-данные истории: { rows, summary, history_summary }.
  property var historyPreview: null
  // Демо-данные настроек: { presets, active, settings } вместо preset.state.
  property var settingsPreview: null
  // Мастер: автоматически поверх панели, если агент считает нужным, или по
  // кнопке «Пройти заново» из настроек.
  property bool wizardOpen: false
  property bool wizardDismissed: false

  signal settingsRequested()

  readonly property int settingsIndex: 4
  readonly property var wizardState: (root.snapshot !== null
    && root.snapshot !== undefined && root.snapshot.wizard
    && typeof root.snapshot.wizard === "object") ? root.snapshot.wizard : ({})
  // suggested — решение агента с учётом настроенного профиля и «Позже».
  // Старый агент поля не знает: тогда ведём себя как раньше, по needed.
  readonly property bool wizardSuggested: typeof root.wizardState.suggested === "boolean"
    ? root.wizardState.suggested === true
    : root.wizardState.needed === true
  readonly property var tabs: [
    { id: "dashboard", label: "Главная" },
    { id: "traffic", label: "Трафик" },
    { id: "profiles", label: "Профили" },
    { id: "history", label: "История" },
    { id: "settings", label: "Настройки" }
  ]
  readonly property var pages: [root.dashboardPage, root.trafficPage, root.profilesPage,
                                root.historyPage, root.settingsPage]
  readonly property Component dashboardPage: Component {
    DashboardPage {
      snapshot: root.snapshot
      onSettingsRequested: root.selectTab(root.settingsIndex)
    }
  }
  readonly property Component trafficPage: Component {
    TrafficPage { snapshot: root.snapshot }
  }
  readonly property Component profilesPage: Component {
    ProfilesPage {
      snapshot: root.snapshot
      previewModel: root.profilesPreview
    }
  }
  readonly property Component historyPage: Component {
    HistoryPage { snapshot: root.snapshot; previewModel: root.historyPreview }
  }
  readonly property Component settingsPage: Component {
    SettingsPage {
      snapshot: root.snapshot
      previewModel: root.settingsPreview
      onWizardRequested: {
        root.wizardDismissed = false
        root.wizardOpen = true
      }
    }
  }

  // Ширина панели и высота от рабочей области: fittedContentHeight учитывает
  // панель бара, отступы темы и предел экрана.
  contentWidth: root.fittedContentWidth(Style.space(440))
  contentHeight: root.fittedContentHeight(root.desiredHeight, Style.space(640))
  // +16 px запаса: «Главная» упиралась в край и включала полосу прокрутки
  // из-за долей пикселя. При реальном переполнении Flickable по-прежнему
  // сам включает прокрутку (contentHeight > height), лишний запас её не глушит.
  readonly property real desiredHeight: header.implicitHeight + strip.implicitHeight
    + view.implicitHeight + column.spacing * 2 + Style.space(16)

  function selectTab(index) {
    if (index >= 0 && index < root.tabs.length) root.currentIndex = index
  }

  focusTarget: keyCatcher

  PanelKeyCatcher {
    id: keyCatcher
    anchors.fill: parent
    onCloseRequested: root.closed()
    onTabRequested: function(direction) {
      root.selectTab((root.currentIndex + direction + root.tabs.length) % root.tabs.length)
    }
    onTextKey: function(text) {
      if (text === "1") root.selectTab(0)
      else if (text === "2") root.selectTab(1)
      else if (text === "3") root.selectTab(2)
      else if (text === "4") root.selectTab(3)
      else if (text === "5") root.selectTab(root.settingsIndex)
    }
  }

  Item {
    id: reveal
    anchors.fill: parent
    opacity: root.open ? 1 : 0
    Behavior on opacity {
      NumberAnimation { duration: Style.duration(140) }
    }

    Column {
      id: column
      width: parent.width
      spacing: Style.space(10)

      Header {
        id: header
        width: parent.width
        snapshot: root.snapshot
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
        onActivated: function(index) { root.selectTab(index) }
      }

      Flickable {
        id: flick
        width: parent.width
        // Остаток карточки после шапки и вкладок; при переполнении — скролл.
        height: Math.max(Style.space(60),
                         root.contentHeight - root.verticalContentInset
                         - header.implicitHeight - strip.implicitHeight
                         - column.spacing * 2)
        contentWidth: width
        contentHeight: view.implicitHeight
        boundsBehavior: Flickable.StopAtBounds
        flickableDirection: Flickable.VerticalFlick
        clip: true
        interactive: contentHeight > height
        ScrollBar.vertical: ScrollBar { policy: ScrollBar.AsNeeded }

        TabView {
          id: view
          width: flick.width
          model: root.pages
          currentIndex: root.currentIndex
        }
      }
    }

    // Мастер первого запуска — поверх содержимого панели. Открыт, пока агент
    // предлагает настройку, или по кнопке «Пройти заново» из настроек.
    Wizard {
      id: wizard
      anchors.fill: parent
      opened: root.wizardOpen || (root.wizardSuggested && !root.wizardDismissed)
      onClosed: {
        root.wizardOpen = false
        root.wizardDismissed = true
      }
    }
  }
}

pragma ComponentBehavior: Bound

// Контейнер страниц панели. model — список Component, currentIndex — видимая.
//
// Все страницы создаются один раз и дальше только прячутся: состояние
// скролла/черновика формы переживает переключение вкладки, окно не
// пересоздаётся. Высота контейнера — по видимой странице.
import QtQuick

Item {
  id: root

  property var model: []
  property int currentIndex: 0

  implicitHeight: pages.implicitHeight

  Column {
    id: pages
    width: parent.width

    Repeater {
      model: root.model

      delegate: Loader {
        id: page
        required property var modelData
        required property int index
        width: pages.width
        height: implicitHeight
        visible: index === root.currentIndex
        sourceComponent: modelData
      }
    }
  }
}

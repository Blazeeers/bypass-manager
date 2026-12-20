package daemon

// Настройки модулей (P2: modules.settings.*): типизированные поля на модуль,
// ревизия для проверки конфликтов, атомарная запись. Секретные значения не
// хранятся и не возвращаются (схема полей проверяет адаптер сервиса).

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type moduleSettingsEntry struct {
	Revision int            `json:"revision"`
	Fields   map[string]any `json:"fields"`
}

type moduleSettingsStore struct {
	mu   sync.Mutex
	path string
	data map[string]moduleSettingsEntry
}

func newModuleSettingsStore(dataDir string) *moduleSettingsStore {
	m := &moduleSettingsStore{
		path: filepath.Join(dataDir, "module-settings.json"),
		data: map[string]moduleSettingsEntry{},
	}
	m.load()
	return m
}

func (m *moduleSettingsStore) load() {
	raw, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	var data map[string]moduleSettingsEntry
	if json.Unmarshal(raw, &data) == nil {
		m.data = data
	}
}

// Get — поля и ревизия настроек модуля (nil/0 — нет записанных настроек).
func (m *moduleSettingsStore) Get(id string) (map[string]any, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.data[id]
	return e.Fields, e.Revision
}

// Update — запись полей с проверкой ревизии (конфликт — ErrSettingsRevision).
// Возвращает новую ревизию. Атомарная замена (временный файл + rename).
func (m *moduleSettingsStore) Update(id string, fields map[string]any, expectedRev int) (int, error) {
	if expectedRev < 0 {
		return 0, errors.New("ревизия должна быть неотрицательной")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.data[id].Revision
	if expectedRev != cur {
		return 0, fmt.Errorf("%w: текущая %d, запрошена %d", ErrSettingsRevision, cur, expectedRev)
	}
	rev := cur + 1
	prev, exists := m.data[id]
	m.data[id] = moduleSettingsEntry{Revision: rev, Fields: fields}
	if err := m.writeLocked(); err != nil {
		if exists {
			m.data[id] = prev
		} else {
			delete(m.data, id)
		}
		return 0, err
	}
	return rev, nil
}

func (m *moduleSettingsStore) writeLocked() error {
	raw, err := json.Marshal(m.data)
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

// ErrSettingsRevision — конфликт ревизии настроек (устаревший клиент).
var ErrSettingsRevision = errors.New("ревизия настроек устарела")

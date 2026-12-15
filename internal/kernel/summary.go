package kernel

import (
	"context"
	"fmt"
	"sync"
)

// ProfileSummary — сводка профиля (ленивый модуль C04).
type ProfileSummary struct {
	ProfileID string
	Revision  int64
	Nodes     int
}

// SummaryStore — порт хранилища для модуля сводки. Инъецируется в модуль,
// не импортируется (граница kernel: хранилище — через порт, ARCHITECTURE §6).
type SummaryStore interface {
	Summary() (ProfileSummary, error)
}

// SummaryModule — ленивый внутренний модуль сводки профиля на синтетических
// данных (карточка C04). Фабрика не трогает сеть и диск до первого Acquire.
type SummaryModule struct {
	store SummaryStore

	mu       sync.Mutex
	initRuns int
	inited   bool
}

// NewSummaryModule создаёт модуль сводки с инъецированным хранилищем.
func NewSummaryModule(store SummaryStore) *SummaryModule {
	return &SummaryModule{store: store}
}

// Name — имя модуля.
func (m *SummaryModule) Name() string { return "profile-summary" }

// Capabilities — возможность, объявляемая модулем.
func (m *SummaryModule) Capabilities() []string { return []string{"state.read"} }

// Init — ленивая инициализация: проверяет хранилище, считает запуск.
func (m *SummaryModule) Init(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initRuns++
	if m.store == nil {
		return fmt.Errorf("profile-summary: хранилище не инъецировано")
	}
	m.inited = true
	return nil
}

// Summary — сводка из инъецированного хранилища (после инициализации).
func (m *SummaryModule) Summary() (ProfileSummary, error) {
	m.mu.Lock()
	inited := m.inited
	m.mu.Unlock()
	if !inited {
		return ProfileSummary{}, fmt.Errorf("profile-summary: не инициализирован")
	}
	return m.store.Summary()
}

// InitRuns — счётчик запусков инициализации (для тестов-счётчиков C04.3).
func (m *SummaryModule) InitRuns() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.initRuns
}

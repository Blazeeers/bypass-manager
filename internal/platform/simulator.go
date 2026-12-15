package platform

import (
	"errors"
	"sync"
)

// errSimFailure — инжектированный отказ операции (F3-02).
var errSimFailure = errors.New("отказ симулятора")

// SimPort — имитатор порта в памяти (офлайн контрактные тесты H01):
// без системных вызовов; семантика — как у настоящих адаптеров (отказ прав,
// чужой ресурс, сохранение прежнего состояния). SetFailure — инъекция отказа
// до действия, во время действия и при восстановлении (F3-02).
type SimPort struct {
	resource  string
	privilege Privilege
	foreign   bool // ресурс принадлежит другой программе

	failRead    bool
	failApply   bool
	failRestore bool

	mu    sync.Mutex
	state State
}

// NewSimPort — имитатор ресурса: привилегия и начальное состояние;
// foreign — ресурс чужой (Apply/Cancel/Restore отказывают).
func NewSimPort(resource string, privilege Privilege, initial State, foreign bool) *SimPort {
	return &SimPort{resource: resource, privilege: privilege, state: initial, foreign: foreign}
}

// SetFailure — включить отказ операции (стадии: "read", "apply", "restore");
// отказ не изменяет состояние порта.
func (p *SimPort) SetFailure(stage string, fail bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch stage {
	case "read":
		p.failRead = fail
	case "apply":
		p.failApply = fail
	case "restore":
		p.failRestore = fail
	}
}

func (p *SimPort) Resource() string { return p.resource }

func (p *SimPort) Read() (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failRead {
		return State{}, errSimFailure
	}
	return p.state, nil
}

func (p *SimPort) Verify() (State, error) { return p.Read() }

func (p *SimPort) Apply(desired State, initiator Initiator) (Result, error) {
	if err := initiator.CanPerform(p.privilege); err != nil {
		return Result{Denied: true, Reason: err.Error()}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.foreign {
		return Result{Foreign: true, Reason: ErrForeignResource.Error()}, nil
	}
	if p.failApply {
		return Result{}, errSimFailure
	}
	result := Result{OK: true, Previous: p.state}
	p.state = desired
	return result, nil
}

func (p *SimPort) Cancel(initiator Initiator) (Result, error) {
	if err := initiator.CanPerform(p.privilege); err != nil {
		return Result{Denied: true, Reason: err.Error()}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.foreign {
		return Result{Foreign: true, Reason: ErrForeignResource.Error()}, nil
	}
	if p.failApply {
		return Result{}, errSimFailure
	}
	result := Result{OK: true, Previous: p.state}
	p.state.Enabled = false
	return result, nil
}

func (p *SimPort) Restore(previous State, initiator Initiator) (Result, error) {
	if err := initiator.CanPerform(p.privilege); err != nil {
		return Result{Denied: true, Reason: err.Error()}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.foreign {
		return Result{Foreign: true, Reason: ErrForeignResource.Error()}, nil
	}
	if p.failRestore {
		return Result{}, errSimFailure
	}
	result := Result{OK: true}
	p.state = previous
	return result, nil
}

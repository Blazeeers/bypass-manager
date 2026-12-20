//go:build windows

package main

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
)

// fakeWinBackend — фейковый Windows Backend для теста конвертации
// (офлайн: без системных эффектов).
type fakeWinBackend struct {
	state   windows.ProxyState
	refresh int
}

func (f *fakeWinBackend) ProxyGet() (windows.ProxyState, error) { return f.state, nil }
func (f *fakeWinBackend) ProxySet(s windows.ProxyState) error   { f.state = s; return nil }
func (f *fakeWinBackend) AutostartGet() (string, error)         { return "", nil }
func (f *fakeWinBackend) AutostartSet(cmd string) error         { return nil }
func (f *fakeWinBackend) TUNList() ([]string, error)            { return nil, nil }
func (f *fakeWinBackend) TUNRemove(name string) error           { return nil }
func (f *fakeWinBackend) ServiceState(name string) (string, error) {
	return "inactive", nil
}
func (f *fakeWinBackend) ServiceControl(name, cmd string) error { return nil }
func (f *fakeWinBackend) RefreshWinINet() error                 { f.refresh++; return nil }

// TestSysProxyPortConvert — конвертация платформенного состояния в порт
// демона: Read/Apply/Restore сохраняют поля (Server/Bypass/Owner).
func TestSysProxyPortConvert(t *testing.T) {
	f := &fakeWinBackend{state: windows.ProxyState{Enabled: true, Server: "http=127.0.0.1:10818", Bypass: "<local>", OwnerTag: windows.MarkerTag}}
	p := sysProxyPort{proxy: windows.NewSystemProxy(f)}
	view, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.Server != "http=127.0.0.1:10818" || view.Bypass != "<local>" || view.Owner != windows.MarkerTag {
		t.Errorf("Read: %+v", view)
	}
	out, err := p.Apply(daemon.SystemProxyView{Enabled: true, Server: "http=127.0.0.1:10818", Bypass: "<local>;example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.OK {
		t.Fatalf("Apply: %+v", out)
	}
	if f.state.Bypass != "<local>;example.com" {
		t.Errorf("ProxySet Bypass: %+v", f.state)
	}
	if f.refresh != 1 {
		t.Errorf("refreshCalls = %d, хотим 1", f.refresh)
	}
	if out.Previous.Bypass != "<local>" {
		t.Errorf("Previous: %+v", out.Previous)
	}
	res, err := p.Restore(out.Previous)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || f.state.Bypass != "<local>" {
		t.Errorf("Restore: %+v, %+v", res, f.state)
	}
}

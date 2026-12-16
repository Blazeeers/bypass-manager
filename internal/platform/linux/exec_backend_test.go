package linux

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/platform"
)

type fakeRunner struct {
	cmds  [][]string
	reply func(name string, args []string) CmdResult
	err   error
}

func (f *fakeRunner) Run(env []string, name string, args ...string) (CmdResult, error) {
	f.cmds = append(f.cmds, append([]string{name}, args...))
	if f.err != nil {
		return CmdResult{}, f.err
	}
	return f.reply(name, args), nil
}

func TestExecBackendProxyOwnershipAndApply(t *testing.T) {
	home := t.TempDir()
	var mode, host, port string
	fr := &fakeRunner{}
	fr.reply = func(name string, args []string) CmdResult {
		if name == "gsettings" && len(args) >= 3 {
			switch {
			case args[0] == "set" && args[1] == "org.gnome.system.proxy" && args[2] == "mode":
				mode = args[3]
			case args[0] == "set" && args[2] == "host":
				host = args[3]
			case args[0] == "set" && args[2] == "port":
				port = args[3]
			case args[0] == "get" && args[1] == "org.gnome.system.proxy" && args[2] == "mode":
				return CmdResult{Stdout: "'" + mode + "'\n"}
			case args[0] == "get" && args[2] == "host":
				return CmdResult{Stdout: "'" + host + "'\n"}
			case args[0] == "get" && args[2] == "port":
				return CmdResult{Stdout: port + "\n"}
			}
		}
		return CmdResult{}
	}
	b := &ExecBackend{Runner: fr, Home: home, Sudo: true}
	// Чужой ручной прокси (без нашей метки) распознаётся как foreign.
	mode, host, port = "manual", "10.0.0.1", "3128"
	st, err := b.ProxyGet()
	if err != nil || !st.Enabled || st.OwnerTag != "foreign" || st.Host != "10.0.0.1" || st.Port != 3128 {
		t.Fatalf("foreign proxy = %+v err=%v", st, err)
	}
	adapter := NewAdapter(b)
	sess := platform.Initiator{Owner: platform.OwnerSession, Name: "tray"}
	res, err := adapter.SystemProxy().Apply(platform.State{Enabled: true}, sess)
	if err != nil || !res.Foreign || res.OK {
		t.Fatalf("чужой прокси не отклонён: %+v %v", res, err)
	}
	// Чистое состояние: применяем свой прокси и проверяем gsettings.
	mode, host, port = "none", "", "0"
	res, err = adapter.SystemProxy().Apply(platform.State{Enabled: true}, sess)
	if err != nil || !res.OK || res.Foreign || res.Previous.Enabled {
		t.Fatalf("Apply proxy: %+v %v", res, err)
	}
	if mode != "manual" || host != "127.0.0.1" || port != "1080" {
		t.Fatalf("gsettings после Apply: mode=%q host=%q port=%q", mode, host, port)
	}
	got, err := adapter.SystemProxy().Verify()
	if err != nil || !got.Enabled || got.OwnerTag != MarkerTag {
		t.Fatalf("Verify после Apply: %+v %v", got, err)
	}
	// Отмена возвращает none и снимает метку владельца.
	res, err = adapter.SystemProxy().Cancel(sess)
	if err != nil || !res.OK {
		t.Fatalf("Cancel: %+v %v", res, err)
	}
	if mode != "none" {
		t.Fatalf("mode после Cancel = %q", mode)
	}
	if _, err := os.Stat(filepath.Join(home, proxyOwnerFile)); !os.IsNotExist(err) {
		t.Fatalf("метка владельца не удалена: %v", err)
	}
	if got, _ := adapter.SystemProxy().Read(); got.Enabled {
		t.Fatalf("прокси остался включён: %+v", got)
	}
}

func TestExecBackendAutostart(t *testing.T) {
	home := t.TempDir()
	b := &ExecBackend{Runner: &fakeRunner{reply: func(string, []string) CmdResult { return CmdResult{} }}, Home: home}
	if cmd, err := b.AutostartGet(); err != nil || cmd != "" {
		t.Fatalf("пустой автозапуск: %q %v", cmd, err)
	}
	adapter := NewAdapter(b)
	sess := platform.Initiator{Owner: platform.OwnerSession, Name: "tray"}
	res, err := adapter.Autostart().Apply(platform.State{Enabled: true}, sess)
	if err != nil || !res.OK {
		t.Fatalf("Apply autostart: %+v %v", res, err)
	}
	data, err := os.ReadFile(filepath.Join(home, autostartRel))
	if err != nil || !strings.Contains(string(data), "Exec=bypass-manager serve") {
		t.Fatalf("desktop-файл: %v %q", err, data)
	}
	if got, _ := adapter.Autostart().Read(); !got.Enabled {
		t.Fatalf("Read после Apply: %+v", got)
	}
	res, err = adapter.Autostart().Restore(res.Previous, sess)
	if err != nil || !res.OK {
		t.Fatalf("Restore autostart: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(home, autostartRel)); !os.IsNotExist(err) {
		t.Fatalf("desktop-файл не удалён при откате: %v", err)
	}
}

func TestExecBackendTUN(t *testing.T) {
	fr := &fakeRunner{}
	removed := []string{}
	fr.reply = func(name string, args []string) CmdResult {
		if name == "ip" && len(args) >= 3 && args[0] == "-o" && args[1] == "link" {
			return CmdResult{Stdout: "5: tun0: <POINTOPOINT,MULTICAST,NOARP,UP> mtu 1500 qdisc fq_codel state UNKNOWN\n7: tun1@NONE: <POINTOPOINT> mtu 1400\n"}
		}
		if name == "sudo" && len(args) >= 5 && args[1] == "ip" && args[2] == "link" && args[3] == "delete" {
			removed = append(removed, args[5])
			return CmdResult{}
		}
		return CmdResult{}
	}
	b := &ExecBackend{Runner: fr, Home: t.TempDir(), Sudo: true}
	names, err := b.TUNList()
	if err != nil || len(names) != 2 || names[0] != "tun0" || names[1] != "tun1" {
		t.Fatalf("TUNList = %v %v", names, err)
	}
	adapter := NewAdapter(b)
	// Сеансу запрещено трогать TUN (повышенные права) — Denied без команд.
	if res, err := adapter.TUN().Apply(platform.State{Enabled: false}, platform.Initiator{Owner: platform.OwnerSession, Name: "tray"}); err != nil || !res.Denied {
		t.Fatalf("TUN session Apply = %+v %v", res, err)
	}
	svc := platform.Initiator{Owner: platform.OwnerService, Name: "helper"}
	res, err := adapter.TUN().Apply(platform.State{Enabled: false}, svc)
	if err != nil || !res.OK || !res.Previous.Enabled {
		t.Fatalf("TUN service Apply = %+v %v", res, err)
	}
	if len(removed) != 2 || removed[0] != "tun0" || removed[1] != "tun1" {
		t.Fatalf("удалены не те интерфейсы: %v", removed)
	}
	// Защита от подстановки флагов в имя интерфейса.
	if err := b.TUNRemove("--force"); err == nil {
		t.Fatal("недопустимое имя интерфейса принято")
	}
}

func TestExecBackendService(t *testing.T) {
	state := "inactive"
	fr := &fakeRunner{}
	fr.reply = func(name string, args []string) CmdResult {
		if name == "systemctl" && len(args) >= 3 && args[0] == "--user" {
			switch args[1] {
			case "is-active":
				return CmdResult{Stdout: state + "\n", ExitCode: 3}
			case "start":
				state = "active"
			case "stop":
				state = "inactive"
			}
		}
		return CmdResult{}
	}
	b := &ExecBackend{Runner: fr, Home: t.TempDir(), Env: []string{"XDG_RUNTIME_DIR=/run/user/1000"}}
	adapter := NewAdapter(b)
	svc := platform.Initiator{Owner: platform.OwnerService, Name: "helper"}
	res, err := adapter.Service().Apply(platform.State{Enabled: true}, svc)
	if err != nil || !res.OK || res.Previous.Enabled {
		t.Fatalf("Service Apply start: %+v %v", res, err)
	}
	if got, _ := adapter.Service().Verify(); !got.Enabled {
		t.Fatalf("Service Verify после start: %+v", got)
	}
	// Неподтверждённый итог: команда вернула 0, но состояние не изменилось.
	fr.reply = func(name string, args []string) CmdResult {
		if name == "systemctl" && len(args) >= 3 && args[0] == "--user" {
			if args[1] == "is-active" {
				return CmdResult{Stdout: "inactive\n", ExitCode: 3}
			}
			return CmdResult{}
		}
		return CmdResult{}
	}
	if err := b.ServiceControl("ghost.service", "start"); err == nil || !strings.Contains(err.Error(), "не активна") {
		t.Fatalf("неподтверждённый start не отклонён: %v", err)
	}
	if err := b.ServiceControl("ghost.service", "delete"); err == nil {
		t.Fatal("недопустимое действие службы принято")
	}
	// Ошибка запуска команды (нет systemctl) — явная ошибка, не тихий успех.
	b.Runner = &fakeRunner{err: fmt.Errorf("exec: systemctl: not found")}
	if _, err := b.ServiceState("x.service"); err == nil {
		t.Fatal("отсутствие systemctl не отражено")
	}
}

//go:build linux && liveguest

package linux

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/platform"
)

// TestLiveTUNAndServiceRoundTrip — реальные TUN (ip tuntap add через sudo -n)
// и пользовательская systemd-служба: применение, независимая проверка,
// отмена и итоговое состояние ресурсов ОС.
func TestLiveTUNAndServiceRoundTrip(t *testing.T) {
	b := NewExecBackend()
	adapter := NewAdapterWithService(b, "bypass-live-test.service")
	svc := platform.Initiator{Owner: platform.OwnerService, Name: "live-test"}
	// TUN: создаём тестовый интерфейс, адаптер должен его увидеть и удалить.
	tunName := "bypass-t0"
	if out, err := exec.Command("sudo", "-n", "ip", "tuntap", "add", "dev", tunName, "mode", "tun").CombinedOutput(); err != nil {
		t.Fatalf("ip tuntap add: %v: %s", err, out)
	}
	defer exec.Command("sudo", "-n", "ip", "link", "delete", "dev", tunName).Run()
	names, err := b.TUNList()
	if err != nil {
		t.Fatalf("TUNList: %v", err)
	}
	found := false
	for _, n := range names {
		if n == tunName {
			found = true
		}
	}
	if !found {
		t.Fatalf("TUNList = %v, нет %s", names, tunName)
	}
	tres, err := adapter.TUN().Apply(platform.State{Enabled: false}, svc)
	if err != nil || !tres.OK || !tres.Previous.Enabled {
		t.Fatalf("TUN Apply: %+v %v", tres, err)
	}
	after, _ := adapter.TUN().Verify()
	if after.Enabled {
		t.Fatalf("TUN остался включён: %+v", after)
	}
	// Пользовательская служба: временный unit, старт адаптером, проверка, стоп.
	home, _ := os.UserHomeDir()
	unitDir := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(unitDir, 0700); err != nil {
		t.Fatal(err)
	}
	unitPath := filepath.Join(unitDir, "bypass-live-test.service")
	unit := "[Unit]\nDescription=bypass live test\n[Service]\nExecStart=/bin/sleep 120\n"
	if err := os.WriteFile(unitPath, []byte(unit), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		exec.Command("systemctl", "--user", "stop", "bypass-live-test.service").Run()
		os.Remove(unitPath)
		exec.Command("systemctl", "--user", "daemon-reload").Run()
	}()
	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		t.Fatalf("daemon-reload: %v: %s", err, out)
	}
	sres, err := adapter.Service().Apply(platform.State{Enabled: true}, svc)
	if err != nil || !sres.OK || sres.Denied {
		t.Fatalf("Service Apply start: %+v %v", sres, err)
	}
	if st, _ := adapter.Service().Verify(); !st.Enabled {
		t.Fatalf("служба не активна после start: %+v", st)
	}
	// Сеансу (не сервису) повышение прав запрещено.
	if denied, _ := adapter.Service().Apply(platform.State{Enabled: false}, platform.Initiator{Owner: platform.OwnerSession, Name: "tray"}); !denied.Denied {
		t.Fatalf("сеансу разрешено управление службой: %+v", denied)
	}
	stop, err := adapter.Service().Cancel(svc)
	if err != nil || !stop.OK {
		t.Fatalf("Service Cancel: %+v %v", stop, err)
	}
	if st, _ := adapter.Service().Verify(); st.Enabled {
		t.Fatalf("служба осталась активна после stop: %+v", st)
	}
	_ = b
}

// TestLiveProxyAutostartRoundTrip выполняется только в живой гостевой
// Linux/Omarchy-сессии (тег liveguest): реальные gsettings и .desktop
// автозапуска, с возвратом исходного состояния.
func TestLiveProxyAutostartRoundTrip(t *testing.T) {
	b := NewExecBackend()
	adapter := NewAdapter(b)
	sess := platform.Initiator{Owner: platform.OwnerSession, Name: "live-test"}
	before, err := adapter.SystemProxy().Read()
	if err != nil {
		t.Fatalf("proxy read before: %v", err)
	}
	res, err := adapter.SystemProxy().Apply(platform.State{Enabled: true}, sess)
	if err != nil || !res.OK || res.Foreign || res.Denied {
		t.Fatalf("proxy apply: %+v %v", res, err)
	}
	got, err := adapter.SystemProxy().Verify()
	if err != nil || !got.Enabled || got.OwnerTag != MarkerTag {
		t.Fatalf("proxy verify: %+v %v", got, err)
	}
	rst, err := adapter.SystemProxy().Restore(res.Previous, sess)
	if err != nil || !rst.OK || rst.Foreign {
		t.Fatalf("proxy restore: %+v %v", rst, err)
	}
	after, err := adapter.SystemProxy().Read()
	if err != nil || after.Enabled != before.Enabled || after.OwnerTag != before.OwnerTag {
		t.Fatalf("proxy not restored: before=%+v after=%+v err=%v", before, after, err)
	}
	// Автозапуск: применить, проверить файл, вернуть исходное состояние.
	pre, err := adapter.Autostart().Read()
	if err != nil {
		t.Fatalf("autostart read: %v", err)
	}
	ares, err := adapter.Autostart().Apply(platform.State{Enabled: true}, sess)
	if err != nil || !ares.OK {
		t.Fatalf("autostart apply: %+v %v", ares, err)
	}
	if agot, err := adapter.Autostart().Read(); err != nil || !agot.Enabled {
		t.Fatalf("autostart verify: %+v %v", agot, err)
	}
	if _, err := b.AutostartGet(); err != nil {
		t.Fatalf("autostart get: %v", err)
	}
	if ar, err := adapter.Autostart().Restore(pre, sess); err != nil || !ar.OK {
		t.Fatalf("autostart restore: %+v %v", ar, err)
	}
	if apost, err := adapter.Autostart().Read(); err != nil || apost.Enabled != pre.Enabled {
		t.Fatalf("autostart not restored: pre=%+v post=%+v err=%v", pre, apost, err)
	}
	// TUN: чтение списка реальных интерфейсов.
	if _, err := b.TUNList(); err != nil {
		t.Fatalf("tun list: %v", err)
	}
	// Пользовательская служба: чтение состояния реальной systemd --user службы.
	state, err := b.ServiceState("dbus-broker.service")
	if err != nil {
		t.Fatalf("service state: %v", err)
	}
	if state != "active" {
		t.Fatalf("dbus-broker.service state = %q, хотим active", state)
	}
}

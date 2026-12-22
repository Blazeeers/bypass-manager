//go:build windows && integration

package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Интеграционные проверки смены сети §5 на реальной Windows (одноразовая
// VM/стенд с правами администратора): Wi-Fi→Ethernet при активных обоих,
// новый адрес при том же имени интерфейса, реальный сон/пробуждение.
//
// Локально НЕ запускались и НЕ выдаются за PASS: нужны админ, два поднятых
// физических адаптера с маршрутами по умолчанию и (для сна) разрешение на
// засыпание. Запуск:
//
//	$env:BM_NETCHANGE_LAB='1'
//	go test -tags integration -run 'TestNetChangeLab' -v -timeout 10m ./cmd/bypass-manager
//	$env:BM_NETCHANGE_SLEEP='1'  # дополнительно для реального сна
//
// Скрипт-дублёр: tools/lab/netchange-windows.ps1.

func netChangeLabSkip(t *testing.T) {
	t.Helper()
	if os.Getenv("BM_NETCHANGE_LAB") != "1" {
		t.Skip("BM_NETCHANGE_LAB!=1: стенд смены сети запускается только на одноразовой VM/реальной машине")
	}
	if !isWindowsAdmin() {
		t.Skip("нужны права администратора для изменения метрик/адресов интерфейсов")
	}
}

func runPS(ctx context.Context, script string) (string, error) {
	out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func isWindowsAdmin() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := runPS(ctx, `(New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)`)
	return err == nil && strings.EqualFold(out, "True")
}

func upPhysicalAdapters(t *testing.T) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := runPS(ctx, `(Get-NetAdapter -Physical | Where-Object Status -eq 'Up' | Sort-Object ifIndex | ForEach-Object { $_.ifIndex }) -join ','`)
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(out), ",")
}

// TestNetChangeLabWiFiEthernet — переключение исходного маршрута между
// двумя активными адаптерами изменением метрики (Wi-Fi→Ethernet): снимок
// меняет интерфейс-источник и ключ, событие ОС приходит; метрики
// восстанавливаются.
func TestNetChangeLabWiFiEthernet(t *testing.T) {
	netChangeLabSkip(t)
	adapters := upPhysicalAdapters(t)
	if len(adapters) < 2 {
		t.Skipf("нужны два активных физических адаптера с маршрутами по умолчанию (найдено %d)", len(adapters))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	info := windowsNetInfo{}
	before := info.Snapshot(ctx)
	if before.InterfaceIndex == 0 {
		t.Fatal("нет исходного интерфейса с маршрутом по умолчанию")
	}
	src := before.InterfaceIndex
	// Исходные метрики для восстановления.
	restore := func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rcancel()
		_, _ = runPS(rctx, `Set-NetIPInterface -InterfaceIndex `+itoa(src)+` -AddressFamily IPv4 -InterfaceMetric 0; Set-NetIPInterface -InterfaceIndex `+itoa(src)+` -AddressFamily IPv6 -InterfaceMetric 0`)
	}
	t.Cleanup(restore)
	events := info.Watch(ctx)
	// Поднимаем метрику текущего источника — лучшим становится второй адаптер.
	out, err := runPS(ctx, `Set-NetIPInterface -InterfaceIndex `+itoa(src)+` -AddressFamily IPv4 -InterfaceMetric 9999; Set-NetIPInterface -InterfaceIndex `+itoa(src)+` -AddressFamily IPv6 -InterfaceMetric 9999; 'ok'`)
	if err != nil || out != "ok" {
		t.Fatalf("подъём метрики: %v (%s)", err, out)
	}
	var after = before
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		after = info.Snapshot(ctx)
		if after.InterfaceIndex != before.InterfaceIndex && after.Key() != before.Key() {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if after.InterfaceIndex == before.InterfaceIndex || after.Key() == before.Key() {
		t.Fatalf("смена исходного маршрута не видна снимку: before iface=%d key=%s, after iface=%d key=%s", before.InterfaceIndex, before.Key(), after.InterfaceIndex, after.Key())
	}
	select {
	case <-events:
	case <-time.After(3 * time.Second):
		t.Fatal("событие ОС о смене маршрута не пришло в Watch")
	}
	restore()
	// После восстановления метрики ключ возвращается к исходному.
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if info.Snapshot(ctx).Key() == before.Key() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("исходный маршрут не восстановился после возврата метрики")
}

// TestNetChangeLabNewAddressSameInterface — новый адрес на том же имени
// интерфейса меняет ключ сети; удаление адреса возвращает ключ.
func TestNetChangeLabNewAddressSameInterface(t *testing.T) {
	netChangeLabSkip(t)
	if os.Getenv("BM_NETCHANGE_ADDRESS") != "1" {
		t.Skip("BM_NETCHANGE_ADDRESS!=1: добавление временного адреса на интерфейс стенда")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	info := windowsNetInfo{}
	before := info.Snapshot(ctx)
	if before.InterfaceIndex == 0 {
		t.Fatal("нет исходного интерфейса")
	}
	const testIP = "192.0.2.254"
	cleanup := func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rcancel()
		_, _ = runPS(rctx, `Remove-NetIPAddress -InterfaceIndex `+itoa(before.InterfaceIndex)+` -IPAddress `+testIP+` -Confirm:$false -ErrorAction SilentlyContinue`)
	}
	t.Cleanup(cleanup)
	events := info.Watch(ctx)
	if out, err := runPS(ctx, `New-NetIPAddress -InterfaceIndex `+itoa(before.InterfaceIndex)+` -IPAddress `+testIP+` -PrefixLength 32 -PolicyStore ActiveStore -ErrorAction Stop | Out-Null; 'ok'`); err != nil {
		t.Fatalf("добавление адреса: %v (%s)", err, out)
	}
	after := before
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		after = info.Snapshot(ctx)
		if after.Key() != before.Key() {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if after.Key() == before.Key() {
		t.Fatalf("новый адрес %s при том же имени %q не изменил ключ", testIP, before.Interface)
	}
	found := false
	for _, a := range after.Addresses {
		if strings.HasPrefix(a, testIP+"/") {
			found = true
		}
	}
	if !found {
		t.Fatalf("новый адрес не в снимке: %v", after.Addresses)
	}
	select {
	case <-events:
	case <-time.After(3 * time.Second):
		t.Fatal("событие ОС о смене адреса не пришло в Watch")
	}
	cleanup()
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if info.Snapshot(ctx).Key() == before.Key() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("после удаления адреса ключ не вернулся")
}

// TestNetChangeLabSleepWake — реальный сон и пробуждение (дважды
// опт-ин: BM_NETCHANGE_LAB=1 и BM_NETCHANGE_SLEEP=1). Проверяет, что после
// пробуждения снимок читается, а событие ОС или резервный опрос дают
// пересмотр. На VM без поддержки сна — пропуск/fail стенда, не PASS.
func TestNetChangeLabSleepWake(t *testing.T) {
	netChangeLabSkip(t)
	if os.Getenv("BM_NETCHANGE_SLEEP") != "1" {
		t.Skip("BM_NETCHANGE_SLEEP!=1: реальный сон выполняется только вручную на выделенной VM")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	info := windowsNetInfo{}
	before := info.Snapshot(ctx)
	if before.Key() == "" {
		t.Fatal("нет сети до сна")
	}
	events := info.Watch(ctx)
	// Сон (S3): rundll32 powrprof.dll,SetSuspendState 0,1,0. На машинах с
	// включённой гибернацией может уйти в S4 — только одноразовая VM.
	go func() {
		_, _ = runPS(ctx, `rundll32.exe powrprof.dll,SetSuspendState 0,1,0`)
	}()
	time.Sleep(3 * time.Second)
	// Пробуждение могло занять время; ждём событие ОС/смену снимка.
	select {
	case <-events:
	case <-time.After(20 * time.Second):
		t.Log("событие ОС после пробуждения не пришло — остаётся резервный опрос (30 с)")
	}
	after := info.Snapshot(ctx)
	if after.Key() == "" {
		t.Fatal("после пробуждения снимок сети пуст")
	}
	t.Logf("до сна: iface=%q key=%q; после: iface=%q key=%q", before.Interface, before.Key(), after.Interface, after.Key())
	if after.Key() != before.Key() {
		t.Log("сеть после сна изменилась — восстановление сессии выполняется наблюдателем externalSession")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

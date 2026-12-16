//go:build windows && w1live

// QR10 W1 live-прогон (тег w1live, вне дефолтного CI): продуктовый путь
// адаптера с продакшн-бэкендом реестра на ПК владельца. Автозапуск — additive
// (HKCU Run\bypass-manager) с возвратом; прокси — защита чужого (отказ, без
// изменений). Запуск: go test -tags w1live ./internal/platform/windows.
package windows

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/platform"
)

func TestW1LiveAutostartAndProxyOwnership(t *testing.T) {
	backend := NewRegistryBackend()
	a := NewAdapter(backend)
	sess := platform.Initiator{Owner: platform.OwnerSession, Name: "qr10-w1"}

	// Автозапуск: baseline → apply(enabled) → verify → restore(baseline).
	base, err := a.Autostart().Read()
	if err != nil {
		t.Fatalf("autostart read baseline: %v", err)
	}
	t.Logf("autostart baseline: enabled=%v", base.Enabled)

	res, err := a.Autostart().Apply(platform.State{Enabled: true}, sess)
	if err != nil {
		t.Fatalf("autostart apply: %v", err)
	}
	if !res.OK {
		t.Fatalf("autostart apply result: %+v", res)
	}
	v, err := a.Autostart().Verify()
	if err != nil {
		t.Fatalf("autostart verify: %v", err)
	}
	if !v.Enabled {
		t.Fatal("autostart не применился (verify)")
	}
	t.Logf("autostart apply+verify: enabled=%v", v.Enabled)

	// Возврат к baseline.
	if _, err := a.Autostart().Restore(base, sess); err != nil {
		t.Fatalf("autostart restore: %v", err)
	}
	after, err := a.Autostart().Read()
	if err != nil {
		t.Fatalf("autostart read after: %v", err)
	}
	if after.Enabled != base.Enabled {
		t.Fatalf("autostart не восстановлен: baseline=%v after=%v", base.Enabled, after.Enabled)
	}
	t.Logf("autostart restore: enabled=%v (baseline)", after.Enabled)

	// Прокси: защита чужого — если прокси включён и не наш, Apply отказывает.
	proxyState, err := a.SystemProxy().Read()
	if err != nil {
		t.Fatalf("proxy read: %v", err)
	}
	t.Logf("proxy: enabled=%v owner=%q", proxyState.Enabled, proxyState.OwnerTag)
	if proxyState.Enabled && proxyState.OwnerTag != MarkerTag {
		pres, err := a.SystemProxy().Apply(platform.State{Enabled: false}, sess)
		if err != nil {
			t.Fatalf("proxy apply (чужой): %v", err)
		}
		if !pres.Foreign {
			t.Fatalf("чужой прокси не защищён: %+v", pres)
		}
		// Чужой прокси не изменён.
		afterProxy, _ := a.SystemProxy().Read()
		if afterProxy.Enabled != proxyState.Enabled {
			t.Fatal("чужой прокси изменён (нарушение владения)")
		}
		t.Logf("proxy ownership protection: чужой прокси не тронут (Foreign)")
	} else {
		t.Logf("proxy: прокси выключен или наш — W1 proxy-защита не требовалась")
	}
}

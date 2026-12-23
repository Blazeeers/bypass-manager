package component

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEngineVersion(t *testing.T) {
	cases := []struct{ engine, goos, want string }{
		{"xray", "windows", "26.11.9"},
		{"xray", "linux", "26.11.9"},
		{"sing-box", "windows", "1.14.9"},
		{"sing-box", "linux", "1.14.9"},
		{"xray", "darwin", "26.11.9"},
		{"unknown", "windows", ""},
	}
	for _, tc := range cases {
		if got := EngineVersion(tc.engine, tc.goos); got != tc.want {
			t.Errorf("EngineVersion(%q, %q) = %q, хотим %q", tc.engine, tc.goos, got, tc.want)
		}
	}
}

func TestBuiltinCapabilitiesEvaluate(t *testing.T) {
	cases := []struct {
		name    string
		engine  string
		version string
		goos    string
		tr      Transport
		cap     Capability
		want    SupportState
		needs   bool
	}{
		{"xray win split", "xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateCompatibility, true},
		{"xray win full", "xray", "26.11.9", "windows", TransportTunFull, CapabilityTunUDPv6Bridge, StateCompatibility, true},
		{"xray linux split", "xray", "26.11.9", "linux", TransportTunSplit, CapabilityTunUDPv6Bridge, StateCompatibility, true},
		{"xray linux full", "xray", "26.11.9", "linux", TransportTunFull, CapabilityTunUDPv6Bridge, StateCompatibility, true},
		{"sing-box win split", "sing-box", "1.14.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, false},
		{"sing-box win full", "sing-box", "1.14.9", "windows", TransportTunFull, CapabilityTunUDPv6Bridge, StateSupported, false},
		{"sing-box linux split", "sing-box", "1.14.9", "linux", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, false},
		{"sing-box linux full", "sing-box", "1.14.9", "linux", TransportTunFull, CapabilityTunUDPv6Bridge, StateSupported, false},
		{"xray 26.12.0 unknown", "xray", "26.12.0", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateUnknown, true},
		{"sing-box 2.0.0 unknown", "sing-box", "2.0.0", "linux", TransportTunFull, CapabilityTunUDPv6Bridge, StateUnknown, true},
		{"xray win tun_host", "xray", "26.11.9", "windows", TransportTunHost, CapabilityTunUDPv6Bridge, StateCompatibility, true},
		{"xray linux tun_host", "xray", "26.11.9", "linux", TransportTunHost, CapabilityTunUDPv6Bridge, StateCompatibility, true},
		{"sing-box win tun_host", "sing-box", "1.14.9", "windows", TransportTunHost, CapabilityTunUDPv6Bridge, StateSupported, false},
		{"sing-box linux tun_host", "sing-box", "1.14.9", "linux", TransportTunHost, CapabilityTunUDPv6Bridge, StateSupported, false},
		{"xray darwin unknown", "xray", "26.11.9", "darwin", TransportTunSplit, CapabilityTunUDPv6Bridge, StateUnknown, true},
		{"xray socks tcp_v4", "xray", "26.11.9", "windows", TransportSocks, CapabilityTCPv4, StateSupported, false},
		{"xray socks udp_v4", "xray", "26.11.9", "linux", TransportSocks, CapabilityUDPv4, StateSupported, false},
		{"xray socks udp v6", "xray", "26.11.9", "windows", TransportSocks, CapabilitySocksUDPv6, StateSupported, false},
		{"sing-box socks tcp_v4", "sing-box", "1.14.9", "linux", TransportSocks, CapabilityTCPv4, StateSupported, false},
		{"sing-box socks udp v6", "sing-box", "1.14.9", "windows", TransportSocks, CapabilitySocksUDPv6, StateSupported, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := Evaluate(tc.engine, tc.version, tc.goos, tc.tr, tc.cap, nil)
			if rec.State != tc.want {
				t.Fatalf("Evaluate state = %q, хотим %q", rec.State, tc.want)
			}
			if rec.Engine != tc.engine || rec.Version != tc.version || rec.OS != tc.goos || rec.Transport != tc.tr || rec.Capability != tc.cap {
				t.Fatalf("Evaluate вернул чужие ключи: %+v", rec)
			}
			if tc.cap == CapabilityTunUDPv6Bridge {
				if got := NeedsUDPCompatibilityAdapter(tc.engine, tc.version, tc.goos, tc.tr, nil); got != tc.needs {
					t.Fatalf("NeedsUDPCompatibilityAdapter = %v, хотим %v", got, tc.needs)
				}
			}
		})
	}
}

func TestCapabilitiesOverride(t *testing.T) {
	rec := func(engine, version, goos string, tr Transport, cap Capability, state SupportState, source string, at time.Time) CapabilityRecord {
		return CapabilityRecord{Engine: engine, Version: version, OS: goos, Transport: tr, Capability: cap, State: state, Source: source, CheckedAt: at}
	}
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("selfcheck supported отключает адаптер", func(t *testing.T) {
		overrides := []CapabilityRecord{rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", now)}
		if NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("selfcheck supported должен отключать адаптер")
		}
		ev := Evaluate("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, overrides)
		if ev.State != StateSupported || ev.Source != "selfcheck" {
			t.Fatalf("Evaluate = %+v, хотим selfcheck supported", ev)
		}
	})

	t.Run("другая версия игнорируется", func(t *testing.T) {
		overrides := []CapabilityRecord{rec("xray", "26.12.0", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", now)}
		if !NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("override для 26.12.0 не должен влиять на 26.11.9")
		}
	})

	t.Run("другая ОС транспорт и возможность игнорируются", func(t *testing.T) {
		overrides := []CapabilityRecord{
			rec("xray", "26.11.9", "linux", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", now),
			rec("xray", "26.11.9", "windows", TransportTunFull, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", now),
			rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilitySocksUDPv6, StateSupported, "selfcheck", now),
		}
		if !NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("override с другими ключами не должен срабатывать")
		}
	})

	t.Run("не-selfcheck игнорируется", func(t *testing.T) {
		overrides := []CapabilityRecord{rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "manual", now)}
		if !NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("запись не из selfcheck должна игнорироваться")
		}
	})

	t.Run("самый свежий CheckedAt побеждает", func(t *testing.T) {
		overrides := []CapabilityRecord{
			rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", now),
			rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateCompatibility, "selfcheck", now.Add(time.Minute)),
		}
		if !NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("более свежий compatibility должен победить supported")
		}
		newerSupported := []CapabilityRecord{
			overrides[1],
			rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", now.Add(2*time.Minute)),
		}
		if NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, newerSupported) {
			t.Fatal("более свежий supported должен победить compatibility")
		}
	})

	t.Run("невалидное состояние игнорируется", func(t *testing.T) {
		overrides := []CapabilityRecord{rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, SupportState("bogus"), "selfcheck", now)}
		if !NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("невалидное состояние должно игнорироваться")
		}
	})

	t.Run("нулевой CheckedAt игнорируется — побеждает builtin", func(t *testing.T) {
		overrides := []CapabilityRecord{rec("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, StateSupported, "selfcheck", time.Time{})}
		ev := Evaluate("xray", "26.11.9", "windows", TransportTunSplit, CapabilityTunUDPv6Bridge, overrides)
		if ev.State != StateCompatibility || ev.Source != "builtin" {
			t.Fatalf("Evaluate = %+v, хотим builtin compatibility (zero CheckedAt игнорируется)", ev)
		}
		if !NeedsUDPCompatibilityAdapter("xray", "26.11.9", "windows", TransportTunSplit, overrides) {
			t.Fatal("нулевой CheckedAt не должен отключать адаптер")
		}
	})
}

func TestCapabilityOverridesFile(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	records := []CapabilityRecord{
		{Engine: "xray", Version: "26.11.9", OS: "windows", Transport: TransportTunSplit, Capability: CapabilityTunUDPv6Bridge, State: StateSupported, Source: "selfcheck", CheckedAt: now, Evidence: "selfcheck pass"},
		{Engine: "sing-box", Version: "1.14.9", OS: "linux", Transport: TransportTunFull, Capability: CapabilityTunUDPv6Bridge, State: StateUnknown, Source: "selfcheck", CheckedAt: now.Add(-time.Hour)},
	}
	if err := WriteCapabilityOverrides(dir, records); err != nil {
		t.Fatal(err)
	}
	got := ReadCapabilityOverrides(dir)
	if len(got) != len(records) {
		t.Fatalf("прочитано %d записей, хотим %d", len(got), len(records))
	}
	if got[0].Engine != "xray" || got[0].State != StateSupported || got[0].Transport != TransportTunSplit || !got[0].CheckedAt.Equal(now) || got[0].Evidence != "selfcheck pass" {
		t.Fatalf("round-trip записи искажён: %+v", got[0])
	}
	if got[1].Engine != "sing-box" || got[1].OS != "linux" || got[1].Transport != TransportTunFull {
		t.Fatalf("round-trip второй записи искажён: %+v", got[1])
	}
	// Перезапись существующего файла.
	if err := WriteCapabilityOverrides(dir, records[:1]); err != nil {
		t.Fatalf("перезапись: %v", err)
	}
	if got := ReadCapabilityOverrides(dir); len(got) != 1 {
		t.Fatalf("после перезаписи %d записей, хотим 1", len(got))
	}
	// Битой JSON — пусто, без паники.
	if err := os.WriteFile(filepath.Join(dir, capabilityOverridesFile), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ReadCapabilityOverrides(dir); len(got) != 0 {
		t.Fatalf("битый JSON дал %d записей, хотим 0", len(got))
	}
	// Недоступный/отсутствующий каталог — пусто, без ошибки.
	if got := ReadCapabilityOverrides(filepath.Join(dir, "missing")); len(got) != 0 {
		t.Fatalf("отсутствующий каталог дал %d записей", len(got))
	}
	if got := ReadCapabilityOverrides(""); len(got) != 0 {
		t.Fatalf("пустой каталог дал %d записей", len(got))
	}
	if err := WriteCapabilityOverrides("", records); err == nil {
		t.Fatal("Write с пустым каталогом должна вернуть ошибку")
	}
}

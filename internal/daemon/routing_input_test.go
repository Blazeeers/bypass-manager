package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// TestBuildRoutingInputTable — таблица «настройки → поля Input» (P0.3.1).
func TestBuildRoutingInputTable(t *testing.T) {
	cases := []struct {
		name  string
		patch map[string]any
		want  func(t *testing.T, in *config.Input)
	}{
		{
			name:  "дефолты",
			patch: nil,
			want: func(t *testing.T, in *config.Input) {
				if in.RoutingMode != "blocked" {
					t.Errorf("RoutingMode = %q", in.RoutingMode)
				}
				if in.StreamViaProxy || in.DiscordViaProxy {
					t.Errorf("StreamViaProxy/DiscordViaProxy = %v/%v", in.StreamViaProxy, in.DiscordViaProxy)
				}
				if in.DiscordVia != "zapret" {
					t.Errorf("DiscordVia = %q", in.DiscordVia)
				}
				if !in.StreamFallback {
					t.Errorf("StreamFallback = %v, хотим true (дефолт)", in.StreamFallback)
				}
				if in.XrayStatsPort != 10085 || in.DroutePort != config.DefaultDroutePort {
					t.Errorf("порты: stats=%d droute=%d", in.XrayStatsPort, in.DroutePort)
				}
				if in.TunEnabled {
					t.Errorf("TunEnabled = %v, хотим false", in.TunEnabled)
				}
				if len(in.UserRoutes) != 0 {
					t.Errorf("UserRoutes = %v", in.UserRoutes)
				}
				if in.Port != 0 || in.Server.Name != "" || len(in.Servers) != 0 || in.CurrentServer != nil {
					t.Errorf("Port/Server/Servers/CurrentServer должен быть нулевым (заполняет cmd)")
				}
			},
		},
		{
			name:  "youtube_via_vpn → StreamViaProxy",
			patch: map[string]any{"youtube_via_vpn": true},
			want: func(t *testing.T, in *config.Input) {
				if !in.StreamViaProxy {
					t.Errorf("StreamViaProxy = %v, хотим true", in.StreamViaProxy)
				}
				if in.DiscordViaProxy {
					t.Errorf("DiscordViaProxy = %v, хотим false", in.DiscordViaProxy)
				}
			},
		},
		{
			name:  "discord_via=vpn → StreamViaProxy + DiscordViaProxy",
			patch: map[string]any{"discord_via": "vpn"},
			want: func(t *testing.T, in *config.Input) {
				if !in.StreamViaProxy || !in.DiscordViaProxy {
					t.Errorf("StreamViaProxy/DiscordViaProxy = %v/%v", in.StreamViaProxy, in.DiscordViaProxy)
				}
				if in.DiscordVia != "vpn" {
					t.Errorf("DiscordVia = %q", in.DiscordVia)
				}
			},
		},
		{
			name:  "xray_routes → UserRoutes",
			patch: map[string]any{"xray_routes": map[string]any{"youtube.com": "proxy", "example.org": "direct"}},
			want: func(t *testing.T, in *config.Input) {
				if !reflect.DeepEqual(in.UserRoutes, map[string]any{"youtube.com": "proxy", "example.org": "direct"}) {
					t.Errorf("UserRoutes = %v", in.UserRoutes)
				}
			},
		},
		{
			name:  "routing_mode=all",
			patch: map[string]any{"routing_mode": "all", "xray_stats_port": 10086},
			want: func(t *testing.T, in *config.Input) {
				if in.RoutingMode != "all" {
					t.Errorf("RoutingMode = %q", in.RoutingMode)
				}
				if in.XrayStatsPort != 10086 {
					t.Errorf("XrayStatsPort = %d", in.XrayStatsPort)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if tc.patch != nil {
				if _, e := s.dispatch("settings.patch", map[string]any{
					"operation_id":        "op-routing-input",
					"patch":               tc.patch,
					"expected_config_rev": json.Number("0"),
				}); e != nil {
					t.Fatal(e)
				}
			}
			st, err := s.store.Load()
			if err != nil {
				t.Fatal(err)
			}
			in, err := s.buildRoutingInput(st, defaultEffective(st))
			if err != nil {
				t.Fatal(err)
			}
			tc.want(t, in)
		})
	}
}

// TestBuildRoutingInputGolden — buildRoutingInput + BuildConfig совпадает
// с голденами domain/config: basic (fallback выключен), all (режим all),
// fallback (дефолты). Port/Server заполняет cmd — в тесте подставляем
// фикстуру голден-теста.
func TestBuildRoutingInputGolden(t *testing.T) {
	server := config.Server{
		Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}},
	}
	dir := filepath.Join("..", "..", "testdata", "domain", "expected", "xray")
	cases := []struct {
		golden string
		patch  map[string]any
	}{
		{"xray-basic", map[string]any{"xray_stream_fallback": false}},
		{"xray-all", map[string]any{"routing_mode": "all", "xray_stream_fallback": false}},
		{"xray-fallback", nil}, // дефолты: StreamFallback=true
	}
	for _, tc := range cases {
		t.Run(tc.golden, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if tc.patch != nil {
				if _, e := s.dispatch("settings.patch", map[string]any{
					"operation_id":        "op-routing-golden",
					"patch":               tc.patch,
					"expected_config_rev": json.Number("0"),
				}); e != nil {
					t.Fatal(e)
				}
			}
			st, err := s.store.Load()
			if err != nil {
				t.Fatal(err)
			}
			in, err := s.buildRoutingInput(st, defaultEffective(st))
			if err != nil {
				t.Fatal(err)
			}
			// cmd заполняет порт и сервер (внешний исполнитель).
			in.Port = 10810
			in.Server = server
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, tc.golden+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			gotBytes, err := json.Marshal(built.Config)
			if err != nil {
				t.Fatal(err)
			}
			var got any
			if err := json.Unmarshal(gotBytes, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: структура расходится с эталонным JSON", tc.golden)
			}
		})
	}
}


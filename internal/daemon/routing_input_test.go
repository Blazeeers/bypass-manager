package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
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
			name:  "discord_via=vpn → только DiscordViaProxy",
			patch: map[string]any{"discord_via": "vpn"},
			want: func(t *testing.T, in *config.Input) {
				if in.StreamViaProxy || !in.DiscordViaProxy {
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

// TestBuildRoutingInputLayers — слои решений (P1.1.2): effective-записи
// вне user-правил раскладываются в DirectDomains/PriorityProxyDomains и
// попадают в правила BuildConfig; user-маршрут сильнее слоя.
func TestBuildRoutingInputLayers(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.saveLayers(routing.Layers{
		User:       map[string]routing.Path{"user.example": routing.PathDirect},
		Audit:      []routing.Override{{Domain: "direct.example", Path: routing.PathDirect, Source: routing.SourceAudit}},
		Escalation: []routing.Override{{Domain: "prio.example", Path: routing.PathProxy, Source: routing.SourceEscalation}},
	})
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, defaultEffective(st))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in.DirectDomains, []string{"direct.example"}) {
		t.Errorf("DirectDomains = %v", in.DirectDomains)
	}
	if !reflect.DeepEqual(in.PriorityProxyDomains, []string{"prio.example"}) {
		t.Errorf("PriorityProxyDomains = %v", in.PriorityProxyDomains)
	}
	// BuildConfig: direct-правило аудита присутствует.
	in.Port = 10810
	in.Server = config.Server{Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	routingSection, _ := built.Config["routing"].(map[string]any)
	rules, _ := routingSection["rules"].([]map[string]any)
	for _, obj := range rules {
		if obj["outboundTag"] != "direct" {
			continue
		}
		domains, ok := obj["domain"].([]string)
		if !ok {
			continue
		}
		for _, d := range domains {
			if d == "domain:direct.example" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("правило domain:direct.example → direct не найдено: %v", rules)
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
		{"xray-basic", nil}, // fallback разрешён, но ещё не активен
		{"xray-fallback", map[string]any{"youtube_via_vpn": true, "discord_via": "vpn", "droute_game_enabled": true}},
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

func TestRoutingCompiledStreams(t *testing.T) {
	for _, tc := range []struct {
		yt, dc           bool
		youtube, discord string
	}{
		{false, false, "direct", "direct"}, {true, false, "proxy", "direct"}, {false, true, "direct", "proxy"}, {true, true, "proxy", "proxy"},
	} {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		st, err := s.store.Load()
		if err != nil {
			t.Fatal(err)
		}
		st.Data["xray_stream_fallback"] = true
		st.Data["xray_routes"] = map[string]any{"example.org": map[string]any{"route": "proxy", "server": "B"}}
		s.routingAdv.candidate = &EffectiveRouting{YouTubeViaVPN: tc.yt, DiscordViaVPN: tc.dc}
		in, err := s.buildRoutingInput(st, s.executorRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		if in.UserRoutes["example.org"].(map[string]any)["server"] != "B" {
			t.Fatal("server lost")
		}
		in.Port = 10810
		in.Server = config.Server{Name: "A", Outbound: map[string]any{"protocol": "vless"}}
		built, err := config.BuildConfig(*in)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"domain:youtube.com": tc.youtube, "domain:googlevideo.com": tc.youtube, "domain:discord.com": tc.discord}
		for _, rule := range built.Config["routing"].(map[string]any)["rules"].([]map[string]any) {
			domains, _ := rule["domain"].([]string)
			for _, domain := range domains {
				if tag, ok := want[domain]; ok {
					if rule["outboundTag"] != tag {
						t.Errorf("%+v %s: got %v want %s", tc, domain, rule["outboundTag"], tag)
					}
					delete(want, domain)
				}
			}
		}
		if len(want) > 0 {
			t.Fatal(want)
		}
	}
}

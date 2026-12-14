package kernel

import (
	"reflect"
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

func TestNegotiateHello_Success(t *testing.T) {
	caps := []string{"state.read", "events", "jobs"}
	r := NegotiateHello(HelloParams{
		Client: "tray", ClientVersion: "2.0", APIVersions: []int{1},
		Required: []string{"state.read"}, Channel: protocol.ChannelCommands,
	}, caps, protocol.APIVersion, "dev", "")
	if r.Rejected {
		t.Fatalf("отказ: %s", r.Reason)
	}
	if r.Mode != "ready" || r.APIVersion != 1 {
		t.Errorf("mode=%s api=%d", r.Mode, r.APIVersion)
	}
	if !reflect.DeepEqual(r.Capabilities, caps) {
		t.Errorf("capabilities = %v, хотим %v", r.Capabilities, caps)
	}
	if len(r.Missing) != 0 {
		t.Errorf("missing = %v", r.Missing)
	}
}

// Устаревший клиент (нет общей версии API) — объяснимый отказ.
func TestNegotiateHello_OutdatedClient(t *testing.T) {
	r := NegotiateHello(HelloParams{
		APIVersions: []int{99}, Channel: protocol.ChannelCommands,
	}, []string{"state.read"}, protocol.APIVersion, "dev", "")
	if !r.Rejected || r.Kind != protocol.KindAPIIncompatible {
		t.Fatalf("устаревший клиент = %+v", r)
	}
	if r.Reason == "" {
		t.Error("отказ без объяснения")
	}
}

// Отсутствие обязательной возможности фиксируется в результате.
func TestNegotiateHello_MissingRequired(t *testing.T) {
	r := NegotiateHello(HelloParams{
		APIVersions: []int{1}, Required: []string{"state.read", "update"},
		Channel: protocol.ChannelCommands,
	}, []string{"state.read", "events"}, protocol.APIVersion, "dev", "")
	if !r.Rejected {
		t.Fatal("ожидался отказ при недостающей возможности")
	}
	if !reflect.DeepEqual(r.Missing, []string{"update"}) {
		t.Errorf("missing = %v, хотим [update]", r.Missing)
	}
	if r.Kind != protocol.KindAPIIncompatible {
		t.Errorf("kind = %s", r.Kind)
	}
}

func TestNegotiateHello_TokenMismatch(t *testing.T) {
	r := NegotiateHello(HelloParams{
		APIVersions: []int{1}, Channel: protocol.ChannelCommands, Token: "wrong",
	}, []string{"state.read"}, protocol.APIVersion, "dev", "secret")
	if !r.Rejected || r.Kind != protocol.KindPermissionDenied {
		t.Errorf("несовпадение токена = %+v", r)
	}
}

func TestNegotiateHello_BadChannel(t *testing.T) {
	r := NegotiateHello(HelloParams{
		APIVersions: []int{1}, Channel: "unknown",
	}, []string{"state.read"}, protocol.APIVersion, "dev", "")
	if !r.Rejected || r.Kind != protocol.KindInvalidParams {
		t.Errorf("неизвестный канал = %+v", r)
	}
}

// Единый набор возможностей для сборки и платформы: capabilities реестра
// (статические, сборка) совпадают с объявленными в hello.
func TestNegotiateHello_ConsistentWithRegistry(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeModule{name: "m", caps: []string{"state.read", "events"}})
	registryCaps := r.Capabilities() // статические возможности сборки
	hello := NegotiateHello(HelloParams{
		APIVersions: []int{1}, Channel: protocol.ChannelCommands,
	}, registryCaps, protocol.APIVersion, "dev", "")
	if !reflect.DeepEqual(hello.Capabilities, registryCaps) {
		t.Errorf("hello capabilities %v != реестр %v", hello.Capabilities, registryCaps)
	}
}

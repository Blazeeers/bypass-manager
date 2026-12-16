package secrets

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactLink_Vless(t *testing.T) {
	link := "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=reality&pbk=TESTPUBLICKEY&sid=ab12#myserver"
	got := RedactLink(link)
	if strings.Contains(got, "11111111-2222-3333-4444-555555555555") {
		t.Errorf("UUID не замаскирован: %s", got)
	}
	if strings.Contains(got, "TESTPUBLICKEY") || strings.Contains(got, "ab12") {
		t.Errorf("pbk/sid не замаскированы: %s", got)
	}
	// Схема, хост и имя сохраняются.
	if !strings.Contains(got, "vless://") || !strings.Contains(got, "example.invalid") || !strings.Contains(got, "#myserver") {
		t.Errorf("схема/хост/имя потеряны: %s", got)
	}
}

func TestRedactLink_Vmess(t *testing.T) {
	payload := map[string]any{"add": "example.invalid", "port": 443, "id": "11111111-2222-3333-4444-555555555555", "ps": "srv"}
	b, _ := json.Marshal(payload)
	link := "vmess://" + base64.StdEncoding.EncodeToString(b)
	got := RedactLink(link)
	if strings.Contains(got, "11111111-2222-3333-4444-555555555555") {
		t.Errorf("id не замаскирован: %s", got)
	}
	if !strings.Contains(got, "vmess://") || !strings.Contains(got, "example.invalid") {
		t.Errorf("хост потерян: %s", got)
	}
}

func TestRedactLink_SS(t *testing.T) {
	cred := base64.StdEncoding.EncodeToString([]byte("chacha20-ietf-poly1305:secretpass"))
	link := "ss://" + cred + "@example.invalid:8388#ss"
	got := RedactLink(link)
	if strings.Contains(got, "secretpass") {
		t.Errorf("пароль не замаскирован: %s", got)
	}
	if !strings.Contains(got, "ss://") || !strings.Contains(got, "example.invalid") {
		t.Errorf("хост потерян: %s", got)
	}
}

func TestRedactURL(t *testing.T) {
	got := RedactURL("https://example.com/path?token=abc123secret&safe=1")
	if strings.Contains(got, "abc123secret") {
		t.Errorf("секретный параметр не замаскирован: %s", got)
	}
	if !strings.Contains(got, "example.com/path") || !strings.Contains(got, "safe=1") {
		t.Errorf("схема/путь/безопасный параметр потеряны: %s", got)
	}
	got = RedactURL("http://user:pass@example.com/x")
	if strings.Contains(got, "pass") {
		t.Errorf("userinfo не замаскирован: %s", got)
	}
	if got = RedactURL("не-ссылка"); got == "" {
		t.Error("пустой результат")
	}
	if got = RedactURL("vless://11111111-2222-3333-4444-555555555555@example.invalid"); strings.Contains(got, "11111111") {
		t.Errorf("прочая схема не передана в RedactText: %s", got)
	}
}

func TestRedactText(t *testing.T) {
	text := "see vless://11111111-2222-3333-4444-555555555555@example.invalid:443?pbk=ABCDEF1234567890#srv and uuid 22222222-3333-4444-5555-666666666666 here"
	got := RedactText(text)
	if strings.Contains(got, "11111111-2222-3333-4444-555555555555") || strings.Contains(got, "22222222-3333-4444-5555-666666666666") {
		t.Errorf("UUID не замаскированы: %s", got)
	}
	// Идемпотентность.
	if RedactText(got) != got {
		t.Errorf("не идемпотентно: %s -> %s", got, RedactText(got))
	}
}

func TestRedactObj(t *testing.T) {
	obj := map[string]any{
		"name":     "profile-1",
		"password": "supersecretpassword123",
		"uuid":     "11111111-2222-3333-4444-555555555555",
		"id":       "zapret", // неоднозначный ключ, значение — не секрет
		"nested":   map[string]any{"token": "abc123def456ghi789jkl012"},
		"port":     443,
	}
	got := RedactObj(obj).(map[string]any)
	if got["password"] != Mask {
		t.Errorf("password не замаскирован: %v", got["password"])
	}
	if got["uuid"] != Mask {
		t.Errorf("uuid не замаскирован: %v", got["uuid"])
	}
	if got["id"] != "zapret" {
		t.Errorf("неоднозначный ключ id=zapret замаскирован: %v", got["id"])
	}
	if got["name"] != "profile-1" || got["port"] != 443 {
		t.Errorf("нечувствительные данные изменены: %v", got)
	}
	nested := got["nested"].(map[string]any)
	if nested["token"] != Mask {
		t.Errorf("вложенный token не замаскирован: %v", nested["token"])
	}
}

func TestLooksSecret(t *testing.T) {
	notSecret := []any{nil, true, false, 443, 3.14, "", "zapret", "wlan", "direct", "noauth", "short"}
	for _, v := range notSecret {
		if looksSecret(v) {
			t.Errorf("looksSecret(%v) = true, хотим false", v)
		}
	}
	secret := []any{"11111111-2222-3333-4444-555555555555", strings.Repeat("a", 20), "TOKCOLON99", strings.Repeat("x", 8) + "1"}
	for _, v := range secret {
		if !looksSecret(v) {
			t.Errorf("looksSecret(%q) = false, хотим true", v)
		}
	}
}

func TestNormKey(t *testing.T) {
	if normKey("publicKey") != "publickey" || normKey("API-Key") != "apikey" || normKey("obfs_password") != "obfspassword" {
		t.Error("normKey")
	}
}

package storage

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReachabilityCacheRoundtrip(t *testing.T) {
	dir := t.TempDir()
	key := []byte("0123456789abcdef0123456789abcdef")
	c := NewReachabilityCache(dir, key)
	now := time.Now()
	data := &ReachabilityCacheData{
		Version: ReachabilityCacheVersion,
		Entries: []ReachabilityCacheEntry{
			{KeyHMAC: c.KeyHMAC("n|p|s|tcp|name|game.example:10830"), State: "direct_ok", Preferred: "direct", LastGoodMS: now.UnixMilli(), TTLMs: 300000},
		},
	}
	if err := c.Save(data); err != nil {
		t.Fatal(err)
	}
	loaded, err := c.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Entries) != 1 || loaded.Entries[0].State != "direct_ok" {
		t.Errorf("кеш не сохранился: %+v", loaded)
	}
	// Ключ на диске — HMAC, не открытый адрес.
	raw, _ := os.ReadFile(c.Path())
	if strings.Contains(string(raw), "game.example") {
		t.Error("открытый адрес не должен попадать в кеш")
	}
}

func TestReachabilityCacheNoSecretRAMOnly(t *testing.T) {
	dir := t.TempDir()
	c := NewReachabilityCache(dir, nil)
	if c.KeyHMAC("anything") != "" {
		t.Error("без секрета HMAC должен быть пустым (только RAM)")
	}
}

func TestReachabilityCacheDropsFutureAndStale(t *testing.T) {
	dir := t.TempDir()
	c := NewReachabilityCache(dir, []byte("k"))
	now := time.Now() // относительное время: кеш сверяет с time.Now
	// Записываем будущую и слишком старую записи напрямую в файл.
	entries := []ReachabilityCacheEntry{
		{KeyHMAC: "a", State: "direct_ok", LastGoodMS: now.Add(time.Hour).UnixMilli()},           // будущее
		{KeyHMAC: "b", State: "direct_ok", LastGoodMS: now.Add(-8 * 24 * time.Hour).UnixMilli()}, // старше 7 дней
		{KeyHMAC: "c", State: "proxy_ok", LastGoodMS: now.UnixMilli()},                           // валидная
	}
	blob, _ := json.Marshal(&ReachabilityCacheData{Version: ReachabilityCacheVersion, Entries: entries})
	os.WriteFile(c.Path(), blob, 0o600)
	loaded, err := c.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Entries) != 1 || loaded.Entries[0].KeyHMAC != "c" {
		t.Errorf("ожидалась только валидная запись, получено %+v", loaded.Entries)
	}
}

func TestReachabilityCacheUnknownVersionNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	c := NewReachabilityCache(dir, []byte("k"))
	blob, _ := json.Marshal(map[string]any{"version": 999, "entries": []any{}})
	os.WriteFile(c.Path(), blob, 0o600)
	_, err := c.Load()
	if err == nil {
		t.Error("неизвестная версия должна давать ошибку")
	}
	// Файл не перетёрт.
	raw, _ := os.ReadFile(c.Path())
	if !strings.Contains(string(raw), "999") {
		t.Error("файл неизвестной версии не должен перезаписываться при чтении")
	}
}

func TestReachabilityCacheCorruptDropped(t *testing.T) {
	dir := t.TempDir()
	c := NewReachabilityCache(dir, []byte("k"))
	os.WriteFile(c.Path(), []byte("{битый json"), 0o600)
	if _, err := c.Load(); err == nil {
		t.Error("битый файл должен давать ошибку")
	}
}

func TestReachabilityCacheDelete(t *testing.T) {
	dir := t.TempDir()
	c := NewReachabilityCache(dir, []byte("k"))
	if err := c.Save(&ReachabilityCacheData{Version: ReachabilityCacheVersion}); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Path()); !os.IsNotExist(err) {
		t.Error("файл должен быть удалён")
	}
	// Повторное удаление — успех.
	if err := c.Delete(); err != nil {
		t.Errorf("повторное удаление: %v", err)
	}
}

func TestReachabilityCacheSizeLimit(t *testing.T) {
	dir := t.TempDir()
	c := NewReachabilityCache(dir, []byte("k"))
	now := time.Now()
	// Много записей — файл не должен превысить 8 МиБ.
	var entries []ReachabilityCacheEntry
	for i := 0; i < 200000; i++ {
		entries = append(entries, ReachabilityCacheEntry{KeyHMAC: string(rune('a'+i%26)) + string(rune('0'+i%10)), State: "direct_ok", LastGoodMS: now.Add(-time.Duration(i) * time.Millisecond).UnixMilli()})
	}
	if err := c.Save(&ReachabilityCacheData{Version: ReachabilityCacheVersion, Entries: entries}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(c.Path())
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > reachabilityCacheMaxBytes {
		t.Errorf("файл %d превышает лимит %d", info.Size(), reachabilityCacheMaxBytes)
	}
}

package storage

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ReachabilityCacheVersion — версия формата кеша reachability.
const ReachabilityCacheVersion = 1

// reachabilityCacheMaxBytes — жёсткий предел файла кеша (8 МиБ).
const reachabilityCacheMaxBytes = 8 << 20

// reachabilityCacheMaxAge — срок удаления записей без использования (7 дней).
const reachabilityCacheMaxAge = 7 * 24 * time.Hour

// ReachabilityCacheEntry — запись кеша: HMAC канонического ключа (не открытый
// адрес), состояние и метки времени. Активные потоки, пароли, PID, пути к
// программам и открытые адреса не сериализуются.
type ReachabilityCacheEntry struct {
	KeyHMAC    string `json:"key_hmac"`
	State      string `json:"state"`
	Preferred  string `json:"preferred,omitempty"`
	LastGoodMS int64  `json:"last_good_ms,omitempty"`
	// TTLMs — относительный интервал с ограничением TTL (не абсолютное
	// будущее время: будущее время в сохранённой записи недостоверно).
	TTLMs int64 `json:"ttl_ms,omitempty"`
}

// ReachabilityCacheData — содержимое файла кеша.
type ReachabilityCacheData struct {
	Version   int                      `json:"version"`
	UpdatedAt time.Time                `json:"updated_at"`
	Entries   []ReachabilityCacheEntry `json:"entries"`
}

// ReachabilityCache — атомарный кеш reachability в каталоге профиля, отдельно
// от state.json. Не трогает config_rev и журнал пользовательских операций.
type ReachabilityCache struct {
	path    string
	hmacKey []byte // локальный секрет для HMAC ключей (nil — только RAM)
	nowFn   func() time.Time
}

// NewReachabilityCache создаёт кеш в каталоге dir. hmacKey — локальный
// случайный ключ для HMAC канонических ключей; nil — кеш работает только в
// RAM (ключи не сохраняются на диск).
func NewReachabilityCache(dir string, hmacKey []byte) *ReachabilityCache {
	return &ReachabilityCache{
		path:    filepath.Join(dir, "reachability.v1.json"),
		hmacKey: hmacKey,
		nowFn:   time.Now,
	}
}

// Path — путь файла кеша.
func (c *ReachabilityCache) Path() string { return c.path }

// KeyHMAC — HMAC канонического ключа локальным секретом (для поиска по
// известному ключу на диске без открытого адреса). Пустая строка, если секрет
// недоступен.
func (c *ReachabilityCache) KeyHMAC(canonicalKey string) string {
	if len(c.hmacKey) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, c.hmacKey)
	m.Write([]byte(canonicalKey))
	return hex.EncodeToString(m.Sum(nil))
}

// Load читает кеш. Повреждённые, будущие и несовместимые записи отбрасываются;
// при неизвестной версии файл не перетирается молча (возвращается ошибка
// версии). Отсутствующий файл — пустой кеш. Ошибка диска — пустой кеш и
// ошибка (ядро продолжает работать в памяти).
func (c *ReachabilityCache) Load() (*ReachabilityCacheData, error) {
	f, err := os.Open(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ReachabilityCacheData{Version: ReachabilityCacheVersion, Entries: []ReachabilityCacheEntry{}}, nil
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, reachabilityCacheMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > reachabilityCacheMaxBytes {
		return nil, fmt.Errorf("reachability cache too large")
	}
	var parsed struct {
		Version   int                      `json:"version"`
		UpdatedAt time.Time                `json:"updated_at"`
		Entries   []ReachabilityCacheEntry `json:"entries"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("битый кеш reachability: %w", err)
	}
	if parsed.Version != ReachabilityCacheVersion {
		return nil, fmt.Errorf("неизвестная версия кеша reachability: %d", parsed.Version)
	}
	now := c.nowFn()
	kept := make([]ReachabilityCacheEntry, 0, len(parsed.Entries))
	for _, e := range parsed.Entries {
		// Будущее время и записи без меток отбрасываются.
		if e.LastGoodMS > now.UnixMilli() {
			continue
		}
		// Записи без использования дольше срока — отбрасываются.
		if e.LastGoodMS > 0 && now.UnixMilli()-e.LastGoodMS > reachabilityCacheMaxAge.Milliseconds() {
			continue
		}
		kept = append(kept, e)
	}
	return &ReachabilityCacheData{Version: parsed.Version, UpdatedAt: parsed.UpdatedAt, Entries: kept}, nil
}

// Save атомарно записывает кеш (временный файл + rename), один writer. При
// превышении жёсткого предела сохраняются самые свежие подтверждённые решения.
func (c *ReachabilityCache) Save(data *ReachabilityCacheData) error {
	if data.Version != ReachabilityCacheVersion {
		return fmt.Errorf("несовместимая версия кеша: %d", data.Version)
	}
	data.UpdatedAt = c.nowFn().UTC()
	// Ограничение размера: самые свежие подтверждения первыми. Бинарный поиск
	// наибольшего префикса, помещающегося в лимит (O(log n) маршаллингов).
	entries := data.Entries
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].LastGoodMS > entries[j].LastGoodMS })
	blob, err := json.Marshal(&ReachabilityCacheData{Version: data.Version, UpdatedAt: data.UpdatedAt, Entries: entries})
	if err != nil {
		return err
	}
	if len(blob) <= reachabilityCacheMaxBytes {
		return c.writeAtomic(blob)
	}
	// Весь префикс не помещается: бинарный поиск наибольшего помещающегося.
	lo, hi := 0, len(entries)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		blob, err = json.Marshal(&ReachabilityCacheData{Version: data.Version, UpdatedAt: data.UpdatedAt, Entries: entries[:mid]})
		if err != nil {
			return err
		}
		if len(blob) <= reachabilityCacheMaxBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	blob, err = json.Marshal(&ReachabilityCacheData{Version: data.Version, UpdatedAt: data.UpdatedAt, Entries: entries[:lo]})
	if err != nil {
		return err
	}
	if lo == 0 {
		blob, err = json.Marshal(&ReachabilityCacheData{Version: data.Version, UpdatedAt: data.UpdatedAt, Entries: []ReachabilityCacheEntry{}})
		if err != nil {
			return err
		}
	}
	return c.writeAtomic(blob)
}

func (c *ReachabilityCache) writeAtomic(blob []byte) error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "reachability.v1.json.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(blob); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, c.path)
}

// Delete удаляет кеш (persist=false: прежний кеш удаляется после успешного
// применения настройки). Отсутствующий файл — успех.
func (c *ReachabilityCache) Delete() error {
	if err := os.Remove(c.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

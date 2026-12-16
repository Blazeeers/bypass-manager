package protocol

import "testing"

// Регрессия: строки внутри массива — значения, а не ключи объемлющего
// объекта. Раньше элемент массива, совпавший с именем соседнего поля
// (например, "session" в completed:["worker_supervisor","session"]), давал
// ложный PARSE_ERROR «дублирующий ключ».
func TestScanDuplicateKeysArraysOfStrings(t *testing.T) {
	valid := []string{
		`{"session":"stopped","completed":["worker_supervisor","session"]}`,
		`{"a":"x","list":["a","b","a","x"],"nested":[{"k":1},{"k":2}]}`,
		`{"capabilities":["checks","connection.read","events"],"result":{"x":["result"]}}`,
	}
	for _, raw := range valid {
		if _, perr := ParseMessage([]byte(raw)); perr != nil {
			t.Errorf("валидное сообщение отклонено: %s → %v", raw, perr)
		}
	}
	invalid := []string{
		`{"a":1,"a":2}`,
		`{"a":{"k":1,"k":2}}`,
		`{"a":[{"k":1,"k":2}]}`,
	}
	for _, raw := range invalid {
		if _, perr := ParseMessage([]byte(raw)); perr == nil || perr.Kind != KindParseError {
			t.Errorf("дубль ключа не отклонён: %s → %v", raw, perr)
		}
	}
}

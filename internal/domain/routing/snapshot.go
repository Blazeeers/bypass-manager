package routing

// Snapshot — снимок слоёв до изменения (откат).
type Snapshot struct {
	AtMS   int64
	Layers Layers
	Reason string
}

// PushSnapshot — добавить снимок, храня не более max последних.
func PushSnapshot(list []Snapshot, s Snapshot, max int) []Snapshot {
	list = append(list, s)
	if max > 0 && len(list) > max {
		list = list[len(list)-max:]
	}
	return list
}

// RollbackLast — вернуть слои последнего снимка и удалить его.
func RollbackLast(list []Snapshot) (Layers, []Snapshot, bool) {
	if len(list) == 0 {
		return Layers{}, list, false
	}
	last := list[len(list)-1]
	return last.Layers, list[:len(list)-1], true
}

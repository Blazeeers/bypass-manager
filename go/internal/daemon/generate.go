//go:build ignore

// Копия нужна для go:embed, так как основной контракт находится вне модуля.
package main

import (
	"encoding/json"
	"os"
)

func main() {
	raw, err := os.ReadFile("../../../contracts/ipc/v1/registry.json")
	if err != nil {
		panic(err)
	}
	if !json.Valid(raw) {
		panic("invalid IPC registry")
	}
	if err = os.WriteFile("registry.v1.json", raw, 0644); err != nil {
		panic(err)
	}
}

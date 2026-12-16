//go:build !windows

package main

import (
	"fmt"
	"io"
)

// runHelper — повышенная роль хэлпера доступна на Windows (UAC). На других
// ОС elevated-операции идут через платформенный механизм (sudo/systemd), не
// через эту роль; явный отказ, без тихого суррогата.
func runHelper(args []string, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "bypass-manager helper: повышенный хэлпер доступен на Windows (UAC); на этой ОС — платформенный механизм")
	return 1
}

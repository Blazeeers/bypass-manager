package zapret2

import (
	"encoding/binary"
	"fmt"
	"os"
)

// Разрядность PE-сборки (machine-поле заголовка PE).
const (
	peMachineI386  uint16 = 0x014c
	peMachineAmd64 uint16 = 0x8664
	peMachineArm64 uint16 = 0xaa64
)

// peMachine — machine-поле заголовка PE файла (winws2.exe). Чтение только
// заголовка; ошибка — файл не является валидным PE.
func peMachine(path string) (uint16, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var mz [2]byte
	if _, err := f.ReadAt(mz[:], 0); err != nil {
		return 0, fmt.Errorf("PE: чтение MZ: %w", err)
	}
	if mz[0] != 'M' || mz[1] != 'Z' {
		return 0, fmt.Errorf("PE: нет сигнатуры MZ")
	}
	var off [4]byte
	if _, err := f.ReadAt(off[:], 0x3c); err != nil {
		return 0, fmt.Errorf("PE: чтение e_lfanew: %w", err)
	}
	peOff := int(binary.LittleEndian.Uint32(off[:]))
	if peOff <= 0 || peOff > 1<<24 {
		return 0, fmt.Errorf("PE: недопустимое смещение %d", peOff)
	}
	var sig [4]byte
	if _, err := f.ReadAt(sig[:], int64(peOff)); err != nil {
		return 0, fmt.Errorf("PE: чтение сигнатуры: %w", err)
	}
	if sig[0] != 'P' || sig[1] != 'E' || sig[2] != 0 || sig[3] != 0 {
		return 0, fmt.Errorf("PE: нет сигнатуры PE")
	}
	var machine [2]byte
	if _, err := f.ReadAt(machine[:], int64(peOff)+4); err != nil {
		return 0, fmt.Errorf("PE: чтение machine: %w", err)
	}
	return binary.LittleEndian.Uint16(machine[:]), nil
}

// peMachineName — человекочитаемое имя разрядности.
func peMachineName(m uint16) string {
	switch m {
	case peMachineI386:
		return "x86"
	case peMachineAmd64:
		return "x64"
	case peMachineArm64:
		return "ARM64"
	}
	return fmt.Sprintf("0x%04x", m)
}

// winws2MachineOK — совместима ли сборка winws2 с хостом. По manual.en.md
// (zapret2 b2be05b): на Windows 11 ARM64 используется x86_64-сборка (Cygwin
// не поддерживает ARM); x86-сборка — только 32-битные хосты.
func winws2MachineOK(machine uint16, hostGOArch string) bool {
	switch hostGOArch {
	case "amd64":
		return machine == peMachineAmd64
	case "arm64":
		return machine == peMachineAmd64 // x64-сборка на ARM64 ( Cygwin x64)
	case "386":
		return machine == peMachineI386
	}
	return false
}

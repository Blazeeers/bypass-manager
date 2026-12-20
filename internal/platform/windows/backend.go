//go:build windows

package windows

import (
	"syscall"
	"unsafe"
)

// Продакшн-бэкенд (H03/QR10): реальные вызовы реестра HKCU через advapi32
// (stdlib syscall, без внешних зависимостей). Демон остаётся непривилегированным:
// только пользовательские ветки HKCU (Internet Settings, Run). TUN — повышенные
// права (помощник), для сессии не вызывается (адаптер отсекает привилегией).
//
// Правило владения: любой уже включённый прокси, не помеченный нами, считается
// чужим — Adapter его не трогает (ActiveProxyPreserved). Это защищает действующий
// прокси владельца от перезаписи.

var (
	advapi32             = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW = advapi32.NewProc("RegQueryValueExW")
	procRegSetValueExW   = advapi32.NewProc("RegSetValueExW")
	procRegCreateKeyExW  = advapi32.NewProc("RegCreateKeyExW")
	procRegDeleteValueW  = advapi32.NewProc("RegDeleteValueW")
	procRegCloseKey      = advapi32.NewProc("RegCloseKey")

	wininet                = syscall.NewLazyDLL("wininet.dll")
	procInternetSetOptionW = wininet.NewProc("InternetSetOptionW")
)

const (
	hkeyCurrentUser = syscall.HKEY_CURRENT_USER
	keyRead         = 0x20019 // KEY_READ
	keyWrite        = 0x20006 // KEY_WRITE
	regSz           = 1       // REG_SZ
	regDword        = 4       // REG_DWORD

	keyInternetSettings = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	keyRun              = `Software\Microsoft\Windows\CurrentVersion\Run`
	valProxyEnable      = "ProxyEnable"
	valProxyServer      = "ProxyServer"
	valProxyOverride    = "ProxyOverride"
	valAutoConfigURL    = "AutoConfigURL"
	valAutostart        = "bypass-manager"
	// valMarker — отдельное значение-метка владельца (Windows игнорирует
	// неизвестные значения; формат ProxyServer/ProxyOverride не трогаем).
	valMarker = "BypassManagerOwned"
)

// registryBackend — бэкенд реестра HKCU.
type registryBackend struct{}

// NewRegistryBackend — продакшн-бэкенд (подключение через cmd, QR10).
func NewRegistryBackend() Backend { return registryBackend{} }

func openKey(path string, desired uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var h syscall.Handle
	r, _, _ := procRegOpenKeyExW.Call(
		uintptr(hkeyCurrentUser), uintptr(unsafe.Pointer(p)), 0,
		uintptr(desired), uintptr(unsafe.Pointer(&h)),
	)
	if r != 0 {
		return 0, errReg(r)
	}
	return h, nil
}

func createKey(path string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var h syscall.Handle
	r, _, _ := procRegCreateKeyExW.Call(
		uintptr(hkeyCurrentUser), uintptr(unsafe.Pointer(p)), 0, 0, 0,
		uintptr(keyWrite), 0, uintptr(unsafe.Pointer(&h)), 0,
	)
	if r != 0 {
		return 0, errReg(r)
	}
	return h, nil
}

func closeKey(h syscall.Handle) {
	procRegCloseKey.Call(uintptr(h))
}

// queryStr читает строковое значение (REG_SZ); отсутствие — пустая строка.
func queryStr(h syscall.Handle, name string) (string, error) {
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return "", err
	}
	var typ uint32
	size := uint32(0)
	r, _, _ := procRegQueryValueExW.Call(
		uintptr(h), uintptr(unsafe.Pointer(np)), 0, uintptr(unsafe.Pointer(&typ)),
		0, uintptr(unsafe.Pointer(&size)),
	)
	if r != 0 {
		if r == uintptr(syscall.ERROR_FILE_NOT_FOUND) {
			return "", nil
		}
		return "", errReg(r)
	}
	if typ != regSz || size == 0 {
		return "", nil
	}
	buf := make([]uint16, size/2)
	r, _, _ = procRegQueryValueExW.Call(
		uintptr(h), uintptr(unsafe.Pointer(np)), 0, uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
	)
	if r != 0 {
		return "", errReg(r)
	}
	return syscall.UTF16ToString(buf), nil
}

func setStr(h syscall.Handle, name, value string) error {
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	vp, err := syscall.UTF16PtrFromString(value)
	if err != nil {
		return err
	}
	r, _, _ := procRegSetValueExW.Call(
		uintptr(h), uintptr(unsafe.Pointer(np)), 0, uintptr(regSz),
		uintptr(unsafe.Pointer(vp)), uintptr(len(value)*2+2),
	)
	if r != 0 {
		return errReg(r)
	}
	return nil
}

func queryDword(h syscall.Handle, name string) (uint32, bool, error) {
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, false, err
	}
	var typ uint32
	size := uint32(4)
	var val uint32
	r, _, _ := procRegQueryValueExW.Call(
		uintptr(h), uintptr(unsafe.Pointer(np)), 0, uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&val)), uintptr(unsafe.Pointer(&size)),
	)
	if r != 0 {
		if r == uintptr(syscall.ERROR_FILE_NOT_FOUND) {
			return 0, false, nil
		}
		return 0, false, errReg(r)
	}
	return val, typ == regDword, nil
}

func setDword(h syscall.Handle, name string, val uint32) error {
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	r, _, _ := procRegSetValueExW.Call(
		uintptr(h), uintptr(unsafe.Pointer(np)), 0, uintptr(regDword),
		uintptr(unsafe.Pointer(&val)), 4,
	)
	if r != 0 {
		return errReg(r)
	}
	return nil
}

func errReg(code uintptr) error {
	return syscall.Errno(code)
}

// --- Службы (W2): OpenSCManager/OpenService/QueryServiceStatus (read-only) ---

var (
	procOpenSCManagerW     = advapi32.NewProc("OpenSCManagerW")
	procOpenServiceW       = advapi32.NewProc("OpenServiceW")
	procQueryServiceStatus = advapi32.NewProc("QueryServiceStatus")
	procCloseServiceHandle = advapi32.NewProc("CloseServiceHandle")
)

// serviceStatus — Win32 SERVICE_STATUS (layout поле dwServiceType..dwWaitHint).
type serviceStatus struct {
	serviceType      uint32
	currentState     uint32
	controlsAccepted uint32
	win32ExitCode    uint32
	specExitCode     uint32
	checkPoint       uint32
	waitHint         uint32
}

func openSCManager(access uint32) (syscall.Handle, error) {
	r, _, _ := procOpenSCManagerW.Call(0, 0, uintptr(access))
	if r == 0 {
		return 0, syscall.GetLastError()
	}
	return syscall.Handle(r), nil
}

func openService(mgr syscall.Handle, name string, access uint32) (syscall.Handle, error) {
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	r, _, _ := procOpenServiceW.Call(uintptr(mgr), uintptr(unsafe.Pointer(np)), uintptr(access))
	if r == 0 {
		return 0, syscall.GetLastError()
	}
	return syscall.Handle(r), nil
}

func queryServiceStatus(h syscall.Handle, st *serviceStatus) error {
	r, _, _ := procQueryServiceStatus.Call(uintptr(h), uintptr(unsafe.Pointer(st)))
	if r == 0 {
		return syscall.GetLastError()
	}
	return nil
}

func closeServiceHandle(h syscall.Handle) {
	procCloseServiceHandle.Call(uintptr(h))
}

// ProxyGet — состояние системного прокси (HKCU Internet Settings).
// Владение: включённый прокси без нашей метки — чужой (OwnerTag != MarkerTag),
// Adapter его не трогает.
func (registryBackend) ProxyGet() (ProxyState, error) {
	h, err := openKey(keyInternetSettings, keyRead)
	if err != nil {
		return ProxyState{}, err
	}
	defer closeKey(h)
	enable, _, err := queryDword(h, valProxyEnable)
	if err != nil {
		return ProxyState{}, err
	}
	server, err := queryStr(h, valProxyServer)
	if err != nil {
		return ProxyState{}, err
	}
	bypass, err := queryStr(h, valProxyOverride)
	if err != nil {
		return ProxyState{}, err
	}
	pac, err := queryStr(h, valAutoConfigURL)
	if err != nil {
		return ProxyState{}, err
	}
	marker, err := queryStr(h, valMarker)
	if err != nil {
		return ProxyState{}, err
	}
	st := ProxyState{Enabled: enable != 0, Server: server, Bypass: bypass, PAC: pac}
	st.OwnerTag = ownerTag(st.Enabled, marker)
	return st, nil
}

// ownerTag — метка владельца прокси: наша (MarkerTag) если стоит наша метка
// (отдельное значение реестра), иначе чужой при включённом прокси, пусто если
// прокси выключен. Формат ProxyServer/ProxyOverride не изменяется.
func ownerTag(enabled bool, marker string) string {
	if !enabled {
		return ""
	}
	if marker == MarkerTag {
		return MarkerTag
	}
	return "foreign"
}

// ProxySet — запись системного прокси (HKCU). Метка владельца — отдельное
// значение реестра (формат ProxyServer/ProxyOverride не трогаем).
func (registryBackend) ProxySet(st ProxyState) error {
	h, err := createKey(keyInternetSettings)
	if err != nil {
		return err
	}
	defer closeKey(h)
	if err := setDword(h, valProxyEnable, boolToDword(st.Enabled)); err != nil {
		return err
	}
	if st.Enabled {
		if err := setStr(h, valProxyServer, st.Server); err != nil {
			return err
		}
		// ProxyOverride: пишем только переданный bypass; пустой — не трогаем
		// существующее значение (P0.4.2).
		if st.Bypass != "" {
			if err := setStr(h, valProxyOverride, st.Bypass); err != nil {
				return err
			}
		}
		if st.PAC != "" {
			if err := setStr(h, valAutoConfigURL, st.PAC); err != nil {
				return err
			}
		}
		if err := setStr(h, valMarker, MarkerTag); err != nil {
			return err
		}
	} else {
		if err := setStr(h, valProxyServer, ""); err != nil {
			return err
		}
		if err := setStr(h, valProxyOverride, ""); err != nil {
			return err
		}
		if err := setStr(h, valAutoConfigURL, ""); err != nil {
			return err
		}
		if err := setStr(h, valMarker, ""); err != nil {
			return err
		}
	}
	return nil
}

// RefreshWinINet — уведомление WinINet об изменении настроек прокси
// (P0.4.2): INTERNET_OPTION_SETTINGS_CHANGED (39) + INTERNET_OPTION_REFRESH
// (37). DLL загружается лениво (syscall.NewLazyDLL): без вызова не трогаем.
func (registryBackend) RefreshWinINet() error {
	const (
		internetOptionSettingsChanged = 39
		internetOptionRefresh         = 37
	)
	r, _, e := procInternetSetOptionW.Call(0, internetOptionSettingsChanged, 0, 0)
	if r == 0 {
		return internetSetErr(e)
	}
	r, _, e = procInternetSetOptionW.Call(0, internetOptionRefresh, 0, 0)
	if r == 0 {
		return internetSetErr(e)
	}
	return nil
}

func internetSetErr(e error) error {
	if e != nil {
		return e
	}
	return syscall.EINVAL
}

func boolToDword(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// AutostartGet — команда автозапуска (HKCU Run\bypass-manager); пусто — нет.
func (registryBackend) AutostartGet() (string, error) {
	h, err := openKey(keyRun, keyRead)
	if err != nil {
		return "", err
	}
	defer closeKey(h)
	return queryStr(h, valAutostart)
}

// AutostartSet — запись/удаление команды автозапуска (HKCU Run). Пустая
// команда удаляет значение (чистый возврат, без остаточной пустой строки).
func (registryBackend) AutostartSet(cmd string) error {
	h, err := createKey(keyRun)
	if err != nil {
		return err
	}
	defer closeKey(h)
	if cmd == "" {
		np, err := syscall.UTF16PtrFromString(valAutostart)
		if err != nil {
			return err
		}
		r, _, _ := procRegDeleteValueW.Call(uintptr(h), uintptr(unsafe.Pointer(np)))
		if r != 0 && r != uintptr(syscall.ERROR_FILE_NOT_FOUND) {
			return errReg(r)
		}
		return nil
	}
	return setStr(h, valAutostart, cmd)
}

// TUNList/TUNRemove — повышенные права (помощник, W2). Для сессии не
// вызываются (адаптер отсекает привилегией); сессия получает типизированный отказ.
func (registryBackend) TUNList() ([]string, error) {
	return nil, syscall.EPERM
}

func (registryBackend) TUNRemove(name string) error {
	return syscall.EPERM
}

// ServiceState — состояние службы (read-only, без повышения): OpenSCManager +
// OpenService(SERVICE_QUERY_STATUS) + QueryServiceStatus. Служба отсутствует —
// "inactive".
func (registryBackend) ServiceState(name string) (string, error) {
	const (
		scManagerConnect     = 0x1
		serviceQueryStatus   = 0x4
		stateRunning         = 4
		stateStartPending    = 2
		stateContinuePending = 5
		statePausePending    = 6
		statePaused          = 7
	)
	mgr, err := openSCManager(scManagerConnect)
	if err != nil {
		return "inactive", nil // менеджер недоступен — служба считается неактивной
	}
	defer closeServiceHandle(mgr)
	h, err := openService(mgr, name, serviceQueryStatus)
	if err != nil {
		return "inactive", nil // служба отсутствует — неактивна
	}
	defer closeServiceHandle(h)
	var st serviceStatus
	if err := queryServiceStatus(h, &st); err != nil {
		return "inactive", nil
	}
	switch st.currentState {
	case stateRunning, stateStartPending, stateContinuePending, statePausePending, statePaused:
		return "active", nil
	}
	return "inactive", nil
}

// ServiceControl — управление службой (start/stop): повышенные права (помощник,
// W2). Демон непривилегирован — типизированный отказ (требуется повышение).
func (registryBackend) ServiceControl(name, cmd string) error {
	return syscall.EPERM
}

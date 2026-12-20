package linux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// ExecBackend — продакшн-реализация Backend для Linux/Omarchy через реальные
// вызовы ОС: gsettings (прокси), ~/.config/autostart (автозапуск), ip (TUN),
// systemctl --user (пользовательская служба). Никаких изменений ОС без
// явного вызова методов адаптера и проверки владельца.

// CmdResult — результат команды ОС.
type CmdResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner — исполнитель команд (инъекция для тестов; продакшн — ExecRunner).
type Runner interface {
	Run(env []string, name string, args ...string) (CmdResult, error)
}

// ExecRunner выполняет команды через os/exec.
type ExecRunner struct{}

// Run — запуск команды; ненулевой код возврата не является ошибкой запуска.
func (ExecRunner) Run(env []string, name string, args ...string) (CmdResult, error) {
	cmd := exec.Command(name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	res := CmdResult{Stdout: out.String(), Stderr: errb.String()}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, nil
		}
		res.ExitCode = -1
		return res, err
	}
	return res, nil
}

// ExecBackend — реальный Backend Linux.
type ExecBackend struct {
	Runner Runner
	Home   string
	Env    []string
	// Sudo префикс для привилегированных операций (ip link delete dev).
	Sudo bool
}

// NewExecBackend — бэкенд с текущим пользователем и окружением.
func NewExecBackend() *ExecBackend {
	home, _ := os.UserHomeDir()
	b := &ExecBackend{Runner: ExecRunner{}, Home: home, Sudo: true}
	if os.Getenv("XDG_RUNTIME_DIR") == "" && runtime.GOOS == "linux" {
		if u, err := user.Current(); err == nil && u.Uid != "" {
			b.Env = append(b.Env, "XDG_RUNTIME_DIR=/run/user/"+u.Uid)
		}
	}
	return b
}

const proxyOwnerFile = ".local/state/bypass-manager/proxy-owner"
const autostartRel = ".config/autostart/bypass-manager.desktop"

func (b *ExecBackend) runner() Runner {
	if b.Runner == nil {
		return ExecRunner{}
	}
	return b.Runner
}

func (b *ExecBackend) home() string {
	if b.Home != "" {
		return b.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}

func (b *ExecBackend) gsettingsGet(schema, key string) (string, error) {
	res, err := b.runner().Run(b.Env, "gsettings", "get", schema, key)
	if err != nil {
		return "", fmt.Errorf("gsettings недоступен: %w", err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("gsettings get %s %s: код %d: %s", schema, key, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return unquote(res.Stdout), nil
}

func (b *ExecBackend) gsettingsSet(schema, key, value string) error {
	res, err := b.runner().Run(b.Env, "gsettings", "set", schema, key, value)
	if err != nil {
		return fmt.Errorf("gsettings недоступен: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("gsettings set %s %s: код %d: %s", schema, key, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (b *ExecBackend) readOwner() string {
	data, err := os.ReadFile(filepath.Join(b.home(), proxyOwnerFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (b *ExecBackend) writeOwner(tag string) error {
	path := filepath.Join(b.home(), proxyOwnerFile)
	if tag == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(tag+"\n"), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ProxyGet читает режим прокси GNOME (gsettings org.gnome.system.proxy) и
// владельца из служебного файла. mode=manual без нашей метки — чужой прокси.
func (b *ExecBackend) ProxyGet() (ProxyState, error) {
	mode, err := b.gsettingsGet("org.gnome.system.proxy", "mode")
	if err != nil {
		return ProxyState{}, err
	}
	st := ProxyState{Mode: mode}
	if mode == "manual" {
		st.Enabled = true
		host, err := b.gsettingsGet("org.gnome.system.proxy.http", "host")
		if err != nil {
			return ProxyState{}, err
		}
		portStr, err := b.gsettingsGet("org.gnome.system.proxy.http", "port")
		if err != nil {
			return ProxyState{}, err
		}
		st.Host = host
		fmt.Sscanf(portStr, "%d", &st.Port)
		if owner := b.readOwner(); owner != "" && owner == MarkerTag {
			st.OwnerTag = MarkerTag
		} else {
			st.OwnerTag = "foreign"
		}
	}
	return st, nil
}

// ProxySet применяет состояние прокси к gsettings; метка владельца хранится
// в служебном файле (gsettings-схема не имеет поля метки).
func (b *ExecBackend) ProxySet(state ProxyState) error {
	if state.Enabled {
		if state.OwnerTag != "" && state.OwnerTag != MarkerTag {
			return fmt.Errorf("прокси принадлежит другому владельцу: %s", state.OwnerTag)
		}
		host := state.Host
		port := state.Port
		if host == "" || port == 0 {
			host, port = "127.0.0.1", 1080
		}
		if err := b.gsettingsSet("org.gnome.system.proxy", "mode", "manual"); err != nil {
			return err
		}
		if err := b.gsettingsSet("org.gnome.system.proxy.http", "host", host); err != nil {
			return err
		}
		if err := b.gsettingsSet("org.gnome.system.proxy.http", "port", fmt.Sprintf("%d", port)); err != nil {
			return err
		}
		return b.writeOwner(MarkerTag)
	}
	if err := b.gsettingsSet("org.gnome.system.proxy", "mode", "none"); err != nil {
		return err
	}
	_ = b.gsettingsSet("org.gnome.system.proxy.http", "host", "")
	_ = b.gsettingsSet("org.gnome.system.proxy.http", "port", "0")
	return b.writeOwner("")
}

// writeIgnoreHosts — запись bypass-листа в gsettings ignore-hosts
// (массив GVariant: "['a', 'b']"); P0.4.2 Linux-минимум.
func (b *ExecBackend) writeIgnoreHosts(bypass string) error {
	parts := []string{}
	for _, entry := range strings.Split(bypass, ";") {
		if entry = strings.TrimSpace(entry); entry != "" {
			parts = append(parts, fmt.Sprintf("'%s'", entry))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return b.gsettingsSet("org.gnome.system.proxy", "ignore-hosts", "["+strings.Join(parts, ", ")+"]")
}

// AutostartGet читает Exec= из ~/.config/autostart/bypass-manager.desktop.
func (b *ExecBackend) AutostartGet() (string, error) {
	data, err := os.ReadFile(filepath.Join(b.home(), autostartRel))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Exec=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Exec=")), nil
		}
	}
	return "", nil
}

// AutostartSet пишет или удаляет .desktop-файл автозапуска атомарно.
func (b *ExecBackend) AutostartSet(cmd string) error {
	path := filepath.Join(b.home(), autostartRel)
	if strings.TrimSpace(cmd) == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	content := "[Desktop Entry]\nType=Application\nName=bypass-manager\nExec=" + cmd + "\nX-GNOME-Autostart-enabled=true\n"
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func validIfaceName(name string) bool {
	if name == "" || len(name) > 15 || name == "." || name == ".." || strings.HasPrefix(name, "-") {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// TUNList перечисляет интерфейсы типа tun через `ip -o link show type tun`.
func (b *ExecBackend) TUNList() ([]string, error) {
	res, err := b.runner().Run(b.Env, "ip", "-o", "link", "show", "type", "tun")
	if err != nil {
		return nil, fmt.Errorf("ip недоступен: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("ip link show type tun: код %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	var names []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.Index(line, ": ")
		if idx < 0 {
			continue
		}
		rest := line[idx+2:]
		if j := strings.IndexAny(rest, ":@"); j >= 0 {
			rest = rest[:j]
		}
		if validIfaceName(rest) {
			names = append(names, rest)
		}
	}
	return names, nil
}

// TUNRemove удаляет только интерфейс с допустимым именем (защита от флагов).
func (b *ExecBackend) TUNRemove(name string) error {
	if !validIfaceName(name) {
		return fmt.Errorf("недопустимое имя TUN-интерфейса: %q", name)
	}
	var runnerName string
	var args []string
	if b.Sudo {
		runnerName = "sudo"
		args = []string{"-n", "ip", "link", "delete", "dev", name}
	} else {
		runnerName = "ip"
		args = []string{"link", "delete", "dev", name}
	}
	res, err := b.runner().Run(b.Env, runnerName, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("ip link delete dev %s: код %d: %s", name, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// ServiceState читает состояние пользовательской systemd-службы (is-active).
func (b *ExecBackend) ServiceState(name string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "-") {
		return "", fmt.Errorf("недопустимое имя службы: %q", name)
	}
	res, err := b.runner().Run(b.Env, "systemctl", "--user", "is-active", name)
	if err != nil {
		return "", fmt.Errorf("systemctl недоступен: %w", err)
	}
	state := strings.TrimSpace(res.Stdout)
	if state == "" {
		state = "unknown"
	}
	return state, nil
}

// ServiceControl запускает start/stop пользовательской службы и независимо
// подтверждает итог повторным чтением состояния (exit code — не доказательство).
func (b *ExecBackend) ServiceControl(name, cmd string) error {
	if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "-") {
		return fmt.Errorf("недопустимое имя службы: %q", name)
	}
	if cmd != "start" && cmd != "stop" && cmd != "restart" {
		return fmt.Errorf("недопустимое действие службы: %q", cmd)
	}
	res, err := b.runner().Run(b.Env, "systemctl", "--user", cmd, name)
	if err != nil {
		return fmt.Errorf("systemctl недоступен: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("systemctl --user %s %s: код %d: %s", cmd, name, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	state, err := b.ServiceState(name)
	if err != nil {
		return err
	}
	if cmd == "stop" {
		if state == "active" || state == "activating" || state == "deactivating" {
			return fmt.Errorf("служба %s не остановлена: состояние %s", name, state)
		}
		return nil
	}
	if state != "active" {
		return fmt.Errorf("служба %s не активна: состояние %s", name, state)
	}
	return nil
}

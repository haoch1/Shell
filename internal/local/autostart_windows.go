package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

type autoStartConfig struct {
	runKeyPath      string
	approvedKeyPath string
	valueName       string
	resolveExe      func() (string, error)
}

var autoStart = autoStartConfig{
	runKeyPath:      `Software\Microsoft\Windows\CurrentVersion\Run`,
	approvedKeyPath: `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`,
	valueName:       "Shell",
	resolveExe:      os.Executable,
}

func resolveCleanPath(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return clean
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func isTempGoBuildExe(exePath string) bool {
	lowerExe := strings.ToLower(resolveCleanPath(exePath))
	if !strings.Contains(lowerExe, "go-build") {
		return false
	}
	rawTmp := filepath.Clean(os.TempDir())
	if rawTmp == "" {
		return false
	}
	candidates := []string{rawTmp}
	if resolvedTmp := resolveCleanPath(rawTmp); resolvedTmp != rawTmp {
		candidates = append(candidates, resolvedTmp)
	}
	for _, tmp := range candidates {
		lowerTmp := strings.ToLower(tmp)
		if !strings.HasSuffix(lowerTmp, string(os.PathSeparator)) {
			lowerTmp += string(os.PathSeparator)
		}
		if strings.HasPrefix(lowerExe, lowerTmp) {
			return true
		}
	}
	return false
}

func resolvedAutoStartExe() (string, error) {
	exe, err := autoStart.resolveExe()
	if err != nil || strings.TrimSpace(exe) == "" {
		return "", errors.New("无法定位当前程序路径")
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	return resolveCleanPath(abs), nil
}

func formatAutoStartCommand(absExe string) string { return fmt.Sprintf(`"%s" --autostart`, absExe) }

func extractExeFromRunValue(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if idx := strings.IndexByte(s[1:], '"'); idx > 0 {
			return strings.TrimSpace(s[1 : idx+1])
		}
		return ""
	}
	if idx := strings.Index(s, " --"); idx > 0 {
		return strings.TrimSpace(s[:idx])
	}
	if isRegularFile(s) {
		return s
	}
	if idx := strings.IndexAny(s, " \t"); idx > 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func sameCleanedPath(a, b string) bool {
	return a != "" && b != "" && strings.EqualFold(resolveCleanPath(a), resolveCleanPath(b))
}

func readRunValue() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, autoStart.runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	val, _, err := k.GetStringValue(autoStart.valueName)
	k.Close()
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func deleteRegValueIfExists(keyPath, valueName string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	err = k.DeleteValue(valueName)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func isStartupApprovedDisabled() bool {
	ak, err := registry.OpenKey(registry.CURRENT_USER, autoStart.approvedKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	bin, _, binErr := ak.GetBinaryValue(autoStart.valueName)
	ak.Close()
	return binErr == nil && len(bin) >= 1 && (bin[0]&0x01) == 1
}

// IsAutoStartEnabled reports whether Shell is registered and active for Windows user logon auto-start.
func IsAutoStartEnabled() (bool, error) {
	val, ok, err := readRunValue()
	if err != nil || !ok {
		return false, err
	}
	exe := extractExeFromRunValue(val)
	if exe == "" || !isRegularFile(exe) || isStartupApprovedDisabled() {
		return false, nil
	}
	return true, nil
}

// EnsureDefaultAutoStart enables Windows logon auto-start once on first launch of a packaged binary,
// while respecting explicit user opt-outs, Task Manager StartupApproved disables, and isolated test runs.
func EnsureDefaultAutoStart() error {
	if strings.TrimSpace(os.Getenv("SHELL_EXIT_ON_CLOSE")) == "1" || strings.TrimSpace(os.Getenv("SHELL_DATA_DIR")) != "" {
		return nil
	}
	exe, err := resolvedAutoStartExe()
	if err != nil || isTempGoBuildExe(exe) || !isRegularFile(exe) {
		return nil
	}
	st, err := LoadSettings()
	if err != nil || st.AutoStartInitialized {
		return err
	}
	if !isStartupApprovedDisabled() {
		if err := SetAutoStart(true); err != nil {
			return err
		}
	}
	_, err = UpdateSettings(func(cur *AppSettings) error {
		cur.AutoStartInitialized = true
		return nil
	})
	return err
}

// SetAutoStart enables or disables Windows logon auto-start cleanly under HKCU without UAC.
func SetAutoStart(enabled bool) error {
	if !enabled {
		return CleanAllRegistryResidue()
	}
	exe, err := resolvedAutoStartExe()
	if err != nil {
		return err
	}
	if isTempGoBuildExe(exe) {
		return errors.New("开发构建临时程序不支持注册开机自启，请使用正式发布版 Shell.exe")
	}
	if !isRegularFile(exe) {
		return errors.New("无法验证当前程序文件，未能注册开机自启")
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, autoStart.runKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("无法写入开机自启注册表项：%w", err)
	}
	setErr := k.SetStringValue(autoStart.valueName, formatAutoStartCommand(exe))
	closeErr := k.Close()
	if setErr != nil {
		return fmt.Errorf("写入开机自启注册表值失败：%w", setErr)
	}
	if closeErr != nil {
		return closeErr
	}
	// Clear any stale Task Manager disable override so re-enabling works immediately.
	if err := deleteRegValueIfExists(autoStart.approvedKeyPath, autoStart.valueName); err != nil {
		return fmt.Errorf("清理开机自启状态项失败：%w", err)
	}
	return nil
}

// SyncAutoStartPath silently updates HKCU\...\Run\Shell when a portable Shell.exe has moved to a new directory.
func SyncAutoStartPath() error {
	val, ok, err := readRunValue()
	if err != nil || !ok {
		return err
	}
	curExe, err := resolvedAutoStartExe()
	if err != nil || isTempGoBuildExe(curExe) || !isRegularFile(curExe) {
		return nil
	}
	wantCmd := formatAutoStartCommand(curExe)
	if sameCleanedPath(extractExeFromRunValue(val), curExe) && strings.EqualFold(strings.TrimSpace(val), wantCmd) {
		return nil
	}
	wk, err := registry.OpenKey(registry.CURRENT_USER, autoStart.runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	return errors.Join(wk.SetStringValue(autoStart.valueName, wantCmd), wk.Close())
}

// CleanAllRegistryResidue removes both HKCU Run and StartupApproved entries for Shell cleanly.
func CleanAllRegistryResidue() error {
	errRun := deleteRegValueIfExists(autoStart.runKeyPath, autoStart.valueName)
	errApproved := deleteRegValueIfExists(autoStart.approvedKeyPath, autoStart.valueName)
	return errors.Join(errRun, errApproved)
}

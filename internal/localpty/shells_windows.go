//go:build windows

package localpty

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows/registry"
)

type ShellProfile struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Command   string   `json:"command"`
	Args      []string `json:"args,omitempty"`
	Icon      string   `json:"icon"`
	Category  string   `json:"category"`
	IsDefault bool     `json:"isDefault,omitempty"`
}

const shellDetectCacheTTL = 30 * time.Second

var (
	shellCacheMu  sync.Mutex
	shellCacheAt  time.Time
	shellCacheVal []ShellProfile
)

func cloneShellProfiles(in []ShellProfile) []ShellProfile {
	if len(in) == 0 {
		return nil
	}
	out := make([]ShellProfile, len(in))
	for i, p := range in {
		if len(p.Args) > 0 {
			p.Args = append([]string(nil), p.Args...)
		}
		out[i] = p
	}
	return out
}

func DetectShells() []ShellProfile {
	shellCacheMu.Lock()
	if !shellCacheAt.IsZero() && time.Since(shellCacheAt) < shellDetectCacheTTL {
		cached := cloneShellProfiles(shellCacheVal)
		shellCacheMu.Unlock()
		return cached
	}
	shellCacheMu.Unlock()

	var profiles []ShellProfile
	addShell := func(id, name, cmd, icon string, args ...string) {
		if cmd != "" {
			profiles = append(profiles, ShellProfile{ID: id, Name: name, Command: cmd, Args: args, Icon: icon, Category: "shell"})
		}
	}
	addShell("pwsh", "PowerShell 7", detectPwsh(), "powershell", "-NoLogo")
	addShell("powershell", "Windows PowerShell", detectWindowsPowerShell(), "powershell", "-NoLogo")
	addShell("cmd", "命令提示符", detectCmd(), "cmd")
	addShell("git-bash", "Git Bash", detectGitBash(), "git", "--login", "-i")
	profiles = append(profiles, detectWSLDistros()...)
	if len(profiles) > 0 {
		profiles[0].IsDefault = true
	}

	shellCacheMu.Lock()
	shellCacheVal, shellCacheAt = cloneShellProfiles(profiles), time.Now()
	shellCacheMu.Unlock()
	return profiles
}

func defaultShell(shells []ShellProfile) ShellProfile {
	for _, s := range shells {
		if s.IsDefault {
			return s
		}
	}
	return shells[0]
}

func findShellByID(shells []ShellProfile, id string) (ShellProfile, bool) {
	for _, s := range shells {
		if s.ID == id {
			return s, true
		}
	}
	for _, s := range shells {
		if strings.EqualFold(s.ID, id) {
			return s, true
		}
	}
	return ShellProfile{}, false
}

func resolveShell(shellID string, fallbackToDefault bool) (ShellProfile, error) {
	shells := DetectShells()
	if len(shells) == 0 {
		return ShellProfile{}, errors.New("未在系统中检测到可用的本地终端 Shell")
	}
	if id := strings.TrimSpace(shellID); id != "" {
		if s, ok := findShellByID(shells, id); ok {
			return s, nil
		}
		if !fallbackToDefault {
			return ShellProfile{}, fmt.Errorf("未找到指定的本地终端：%s", id)
		}
	}
	return defaultShell(shells), nil
}

func ResolveShell(shellID string) (ShellProfile, error)          { return resolveShell(shellID, false) }
func ResolveShellOrDefault(preferredID string) (ShellProfile, error) { return resolveShell(preferredID, true) }

func systemRoot() string {
	for _, k := range []string{"SystemRoot", "WINDIR"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return `C:\Windows`
}

func fileExists(path string) bool {
	if path = strings.TrimSpace(path); path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func firstExistingFile(candidates ...string) string {
	seen := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		cleaned := filepath.Clean(c)
		key := strings.ToLower(cleaned)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if fileExists(cleaned) {
			if abs, err := filepath.Abs(cleaned); err == nil {
				return abs
			}
			return cleaned
		}
	}
	return ""
}

func lookPathSafe(exe string) string { p, _ := exec.LookPath(exe); return p }

func detectPwsh() string {
	candidates := []string{lookPathSafe("pwsh.exe")}
	for _, envName := range []string{"ProgramFiles", "ProgramW6432"} {
		if base := strings.TrimSpace(os.Getenv(envName)); base != "" {
			candidates = append(candidates, filepath.Join(base, "PowerShell", "7", "pwsh.exe"), filepath.Join(base, "PowerShell", "7-preview", "pwsh.exe"))
		}
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		candidates = append(candidates, filepath.Join(localAppData, "Microsoft", "WindowsApps", "pwsh.exe"))
	}
	return firstExistingFile(candidates...)
}

func detectWindowsPowerShell() string {
	return firstExistingFile(filepath.Join(systemRoot(), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), lookPathSafe("powershell.exe"))
}

func detectCmd() string {
	return firstExistingFile(os.Getenv("COMSPEC"), filepath.Join(systemRoot(), "System32", "cmd.exe"), lookPathSafe("cmd.exe"))
}

func readRegistryString(root registry.Key, subkey, valueName string) string {
	for _, access := range []uint32{registry.QUERY_VALUE | registry.WOW64_64KEY, registry.QUERY_VALUE} {
		k, err := registry.OpenKey(root, subkey, access)
		if err != nil {
			continue
		}
		val, _, err := k.GetStringValue(valueName)
		_ = k.Close()
		if err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func detectGitBash() string {
	roots := []string{
		readRegistryString(registry.LOCAL_MACHINE, `SOFTWARE\GitForWindows`, "InstallPath"),
		readRegistryString(registry.CURRENT_USER, `SOFTWARE\GitForWindows`, "InstallPath"),
	}
	for _, envName := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if base := strings.TrimSpace(os.Getenv(envName)); base != "" {
			roots = append(roots, filepath.Join(base, "Git"))
		}
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		roots = append(roots, filepath.Join(localAppData, "Programs", "Git"))
	}
	if gitExe := lookPathSafe("git.exe"); gitExe != "" {
		dir := filepath.Dir(gitExe)
		parent := filepath.Dir(dir)
		roots = append(roots, parent, filepath.Dir(parent), dir)
	}
	var candidates []string
	seen := make(map[string]struct{}, len(roots))
	for _, r := range roots {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		cleaned := filepath.Clean(r)
		key := strings.ToLower(cleaned)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		candidates = append(candidates, filepath.Join(cleaned, "bin", "bash.exe"), filepath.Join(cleaned, "usr", "bin", "bash.exe"))
	}
	return firstExistingFile(candidates...)
}

func detectWSLDistros() []ShellProfile {
	wslExe := firstExistingFile(filepath.Join(systemRoot(), "System32", "wsl.exe"))
	if wslExe == "" {
		return nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Lxss`, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	defaultGUID, _, _ := k.GetStringValue("DefaultDistribution")
	defaultGUID = strings.TrimSpace(defaultGUID)
	subkeys, err := k.ReadSubKeyNames(-1)
	if err != nil || len(subkeys) == 0 {
		return nil
	}

	type wslEntry struct {
		name      string
		isDefault bool
	}
	seen := make(map[string]struct{}, len(subkeys))
	entries := make([]wslEntry, 0, len(subkeys))
	for _, sub := range subkeys {
		sk, err := registry.OpenKey(k, sub, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		distro, _, err := sk.GetStringValue("DistributionName")
		_ = sk.Close()
		distro = strings.TrimSpace(distro)
		if err != nil || distro == "" || isIgnoredWSLDistro(distro) {
			continue
		}
		lower := strings.ToLower(distro)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		entries = append(entries, wslEntry{name: distro, isDefault: defaultGUID != "" && strings.EqualFold(strings.TrimSpace(sub), defaultGUID)})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].isDefault != entries[j].isDefault {
			return entries[i].isDefault
		}
		if li, lj := strings.ToLower(entries[i].name), strings.ToLower(entries[j].name); li != lj {
			return li < lj
		}
		return entries[i].name < entries[j].name
	})
	profiles := make([]ShellProfile, 0, len(entries))
	for _, e := range entries {
		profiles = append(profiles, ShellProfile{
			ID: "wsl:" + e.name, Name: "WSL · " + e.name, Command: wslExe,
			Args: []string{"-d", e.name, "--cd", "~"}, Icon: wslIconForDistro(e.name), Category: "wsl",
		})
	}
	return profiles
}

func isIgnoredWSLDistro(distro string) bool {
	lower := strings.ToLower(strings.TrimSpace(distro))
	return lower == "docker-desktop" || lower == "docker-desktop-data"
}

func wslIconForDistro(distro string) string {
	lower := strings.ToLower(strings.TrimSpace(distro))
	switch {
	case strings.Contains(lower, "ubuntu"):
		return "ubuntu"
	case strings.Contains(lower, "debian"), strings.Contains(lower, "kali"):
		return "debian"
	case strings.Contains(lower, "arch"), strings.Contains(lower, "manjaro"):
		return "arch"
	case strings.Contains(lower, "alpine"):
		return "alpine"
	case strings.Contains(lower, "fedora"):
		return "fedora"
	default:
		return "linux"
	}
}

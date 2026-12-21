package local

import (
	"fmt"
	"os"
	"path/filepath"
)

// DataDir returns the root Shell local data directory (%LOCALAPPDATA%\Shell).
func DataDir() (string, error) {
	root, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows.
	if err != nil {
		return "", fmt.Errorf("无法定位本地设置目录：%w", err)
	}
	return filepath.Join(root, "Shell"), nil
}

func dataSubDir(elems ...string) (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{dir}, elems...)...), nil
}

// ConfigDir returns %LOCALAPPDATA%\Shell\config.
func ConfigDir() (string, error) { return dataSubDir("config") }

// SecurityDir returns %LOCALAPPDATA%\Shell\security.
func SecurityDir() (string, error) { return dataSubDir("security") }

// LogsDir returns %LOCALAPPDATA%\Shell\logs.
func LogsDir() (string, error) { return dataSubDir("logs") }

// RuntimeDir returns %LOCALAPPDATA%\Shell\runtime.
func RuntimeDir() (string, error) { return dataSubDir("runtime") }

// UpdatesDir returns %LOCALAPPDATA%\Shell\runtime\updates.
func UpdatesDir() (string, error) { return dataSubDir("runtime", "updates") }

// WebViewCacheDir returns %LOCALAPPDATA%\Shell\cache\WebView2.
func WebViewCacheDir() (string, error) { return dataSubDir("cache", "WebView2") }

// ConfigFile returns %LOCALAPPDATA%\Shell\config\<name>.
func ConfigFile(name string) (string, error) { return dataSubDir("config", name) }

func configPath(root, name string) string   { return filepath.Join(root, "config", name) }
func securityPath(root, name string) string { return filepath.Join(root, "security", name) }
func runtimePath(root, name string) string  { return filepath.Join(root, "runtime", name) }
func ensureParentDir(path string) error     { return os.MkdirAll(filepath.Dir(path), 0700) }

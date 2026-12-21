package local

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
)

func boolPtr(v bool) *bool { return &v }

// AppSettings stores persistent UI, terminal, and UX preferences.
type AppSettings struct {
	Theme            string   `json:"theme"`            // "light", "dark", "system"
	TerminalTheme    string   `json:"terminalTheme"`    // "auto", "shell-dark", "tokyo-night", "catppuccin-mocha", "shell-light", "warm-paper"
	FontFamily       string   `json:"fontFamily"`
	FontSize         int      `json:"fontSize"`
	LineHeight       float64  `json:"lineHeight"`
	CursorStyle      string   `json:"cursorStyle"` // "bar", "block", "underline"
	CursorBlink      bool     `json:"cursorBlink"`
	Scrollback           int      `json:"scrollback"`
	CopyOnSelect         bool     `json:"copyOnSelect"`
	CtrlCCopyOnSelection bool     `json:"ctrlCCopyOnSelection"`
	RightClickPaste      bool     `json:"rightClickPaste"`
	ShowTelemetry    bool     `json:"showTelemetry"`
	WebGLEnabled     bool     `json:"webglEnabled"`
	DefaultKeepAlive int      `json:"defaultKeepAlive"`
	ProxyMode        string   `json:"proxyMode,omitempty"` // "direct" (default), "system", "socks5", "http"
	ProxyHost        string   `json:"proxyHost,omitempty"`
	ProxyPort        int      `json:"proxyPort,omitempty"`
	ProxyUser        string   `json:"proxyUser,omitempty"`
	ConfirmOnClose   bool     `json:"confirmOnClose"`
	CloseToTray           bool     `json:"closeToTray"`
	AutoCheckUpdate       bool     `json:"autoCheckUpdate"`
	HideHostIP            bool     `json:"hideHostIp,omitempty"`
	GroupOrder            []string `json:"groupOrder,omitempty"`
	SyntaxHighlight       *bool    `json:"syntaxHighlight,omitempty"`
	AutoReconnect         *bool    `json:"autoReconnect,omitempty"`
	ConfirmMultilinePaste *bool    `json:"confirmMultilinePaste,omitempty"`
	WindowWidth           int      `json:"windowWidth,omitempty"`
	WindowHeight          int      `json:"windowHeight,omitempty"`
	WindowMaximised       bool     `json:"windowMaximised,omitempty"`
	DefaultLocalShell     string   `json:"defaultLocalShell,omitempty"`
	AutoStartInitialized  bool     `json:"autoStartInitialized,omitempty"`
}

func DefaultSettings() AppSettings {
	return AppSettings{
		Theme:                 "light",
		TerminalTheme:         "auto",
		FontFamily:            `"Cascadia Mono", "JetBrains Mono", "SF Mono", Consolas, "Sarasa Mono SC", "Maple Mono SC NF", "Microsoft YaHei UI", "Microsoft YaHei", "PingFang SC", "Noto Sans SC", monospace`,
		FontSize:              13,
		LineHeight:            1.28,
		CursorStyle:           "bar",
		CursorBlink:           true,
		Scrollback:            10000,
		CopyOnSelect:          false,
		CtrlCCopyOnSelection:  false,
		RightClickPaste:       false,
		ShowTelemetry:         true,
		WebGLEnabled:          false,
		DefaultKeepAlive:      30,
		ProxyMode:             "direct",
		ConfirmOnClose:        true,
		CloseToTray:           true,
		AutoCheckUpdate:       true,
		HideHostIP:            false,
		SyntaxHighlight:       boolPtr(true),
		AutoReconnect:         boolPtr(true),
		ConfirmMultilinePaste: boolPtr(true),
		WindowWidth:           1280,
		WindowHeight:          820,
		WindowMaximised:       false,
	}
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	return boolPtr(*p)
}

func defaultBoolPtr(p *bool, def bool) *bool {
	if p == nil {
		return boolPtr(def)
	}
	return boolPtr(*p)
}

func cloneSettings(s AppSettings) AppSettings {
	if s.GroupOrder != nil {
		s.GroupOrder = append([]string(nil), s.GroupOrder...)
	}
	s.SyntaxHighlight = cloneBoolPtr(s.SyntaxHighlight)
	s.AutoReconnect = cloneBoolPtr(s.AutoReconnect)
	s.ConfirmMultilinePaste = cloneBoolPtr(s.ConfirmMultilinePaste)
	return s
}

func normalizeSettings(s AppSettings) AppSettings {
	d := DefaultSettings()
	switch theme := strings.ToLower(strings.TrimSpace(s.Theme)); theme {
	case "light", "dark", "system":
		s.Theme = theme
	default:
		s.Theme = d.Theme
	}
	if s.TerminalTheme = strings.TrimSpace(s.TerminalTheme); s.TerminalTheme == "" {
		s.TerminalTheme = d.TerminalTheme
	}
	if strings.TrimSpace(s.FontFamily) == "" {
		s.FontFamily = d.FontFamily
	}
	if s.FontSize < 10 || s.FontSize > 28 {
		s.FontSize = d.FontSize
	}
	if s.LineHeight < 1.0 || s.LineHeight > 2.0 {
		s.LineHeight = d.LineHeight
	}
	if s.CursorStyle != "block" && s.CursorStyle != "bar" && s.CursorStyle != "underline" {
		s.CursorStyle = d.CursorStyle
	}
	if s.Scrollback < 500 || s.Scrollback > 100000 {
		s.Scrollback = d.Scrollback
	}
	if s.DefaultKeepAlive < 0 || s.DefaultKeepAlive > 3600 {
		s.DefaultKeepAlive = d.DefaultKeepAlive
	}
	switch mode := strings.ToLower(strings.TrimSpace(s.ProxyMode)); mode {
	case "system", "socks5", "http":
		s.ProxyMode = mode
	default:
		s.ProxyMode = "direct"
	}
	s.ProxyHost, s.ProxyUser = strings.TrimSpace(s.ProxyHost), strings.TrimSpace(s.ProxyUser)
	if s.ProxyPort < 0 || s.ProxyPort > 65535 {
		s.ProxyPort = 0
	}
	s.SyntaxHighlight = defaultBoolPtr(s.SyntaxHighlight, true)
	s.AutoReconnect = defaultBoolPtr(s.AutoReconnect, true)
	s.ConfirmMultilinePaste = defaultBoolPtr(s.ConfirmMultilinePaste, true)
	if len(s.GroupOrder) > 0 {
		seen := make(map[string]struct{}, len(s.GroupOrder))
		cleaned := make([]string, 0, len(s.GroupOrder))
		for _, g := range s.GroupOrder {
			if g = strings.TrimSpace(g); g == "" {
				continue
			}
			if _, ok := seen[g]; !ok {
				seen[g] = struct{}{}
				cleaned = append(cleaned, g)
			}
		}
		if len(cleaned) > 0 {
			s.GroupOrder = cleaned
		} else {
			s.GroupOrder = nil
		}
	} else {
		s.GroupOrder = nil
	}
	if s.WindowWidth < 880 || s.WindowWidth > 3840 {
		s.WindowWidth = d.WindowWidth
	}
	if s.WindowHeight < 560 || s.WindowHeight > 2160 {
		s.WindowHeight = d.WindowHeight
	}
	s.DefaultLocalShell = strings.TrimSpace(s.DefaultLocalShell)
	return s
}

func LoadSettings() (AppSettings, error) {
	result := DefaultSettings()
	err := withStoreRead(func(dir string) error {
		return readSettings(dir, &result)
	})
	return result, err
}

func readSettings(dir string, result *AppSettings) error {
	data, err := readLimited(configPath(dir, "settings.json"), 256<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(data, result) != nil {
		return errors.New("应用配置文件格式无效")
	}
	*result = normalizeSettings(*result)
	return nil
}

func writeSettings(dir string, s AppSettings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(configPath(dir, "settings.json"), data)
}

func SaveSettings(s AppSettings) (AppSettings, error) {
	s = normalizeSettings(s)
	err := withStore(func(dir string) error { return writeSettings(dir, s) })
	return s, err
}

// UpdateSettings edits the latest settings under the same cross-process lock used for writing.
func UpdateSettings(edit func(*AppSettings) error) (AppSettings, error) {
	s := DefaultSettings()
	err := withStore(func(dir string) error {
		if err := readSettings(dir, &s); err != nil {
			return err
		}
		before := cloneSettings(s)
		if err := edit(&s); err != nil {
			return err
		}
		s = normalizeSettings(s)
		if reflect.DeepEqual(before, s) {
			return nil
		}
		return writeSettings(dir, s)
	})
	return s, err
}

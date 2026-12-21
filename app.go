package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haoch1/Shell/internal/agentbridge"
	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/localpty"
	"github.com/haoch1/Shell/internal/remote"
	"github.com/haoch1/Shell/internal/termbuf"
	"github.com/haoch1/Shell/internal/winfs"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/crypto/ssh"
)

type liveSession struct {
	cancel     context.CancelFunc
	session    *remote.Session
	localPTY   *localpty.Session
	isLocal    bool
	localShell localpty.ShellProfile
	localCwd   string
	profile    local.Profile
}

func (e *liveSession) close() {
	if e == nil {
		return
	}
	if e.cancel != nil {
		e.cancel()
	}
	if e.session != nil {
		e.session.Close()
	}
	if e.localPTY != nil {
		_ = e.localPTY.Close()
	}
}

type App struct {
	ctx              context.Context
	mu               sync.Mutex
	live             map[string]*liveSession
	headless         map[string]*liveSession
	headlessAttempts map[*headlessAttempt]struct{}
	visibleWaiters   map[chan visibleResult]local.Profile
	verify           map[string]chan bool
	challenges       map[string]chan challengeReply
	approvals        map[string]chan string
	sessionApprovals map[string]bool
	transfers        map[string]context.CancelFunc
	bridge           *agentbridge.Server
	ws               *termWSServer
	tray             *systemTray
	singleInstance   *singleInstanceLock
	quitting         atomic.Bool
	uninstalling     atomic.Bool
	agentLifecycleMu sync.Mutex
	agentStopped     bool
	agentCfgMu       sync.RWMutex
	agentCfg         local.AgentConfig
	agentCfgLoaded   bool
	jumpMu           sync.Mutex
	jumpPool         map[string]*pooledJump
	jumpDials        map[string]*jumpDialAttempt
	deadJumpClients  map[*ssh.Client]struct{}
	jumpIdleTimeout  time.Duration
	jumpGen          uint64
	profCache        fileCache[profileSnapshot]
	settingsCache    fileCache[local.AppSettings]
	updateMu         sync.Mutex
	updating         bool
}

type challengeReply struct {
	answers []string
	ok      bool
}

func newApp() *App {
	a := &App{
		live:             make(map[string]*liveSession),
		headless:         make(map[string]*liveSession),
		headlessAttempts: make(map[*headlessAttempt]struct{}),
		visibleWaiters:   make(map[chan visibleResult]local.Profile),
		verify:           make(map[string]chan bool),
		challenges:       make(map[string]chan challengeReply),
		approvals:        make(map[string]chan string),
		sessionApprovals: make(map[string]bool),
		transfers:        make(map[string]context.CancelFunc),
		jumpPool:         make(map[string]*pooledJump),
		jumpDials:        make(map[string]*jumpDialAttempt),
		deadJumpClients:  make(map[*ssh.Client]struct{}),
		jumpIdleTimeout:  defaultJumpIdleTimeout,
	}
	a.bridge = agentbridge.New(a, appVersion)
	return a
}

func (a *App) baseContext() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (a *App) trayHWND() uintptr {
	if a.tray != nil {
		return a.tray.windowHandle()
	}
	return 0
}

func (a *App) clearSessionApprovalsLocked(id string) {
	prefix := id + "|"
	for k := range a.sessionApprovals {
		if strings.HasPrefix(k, prefix) {
			delete(a.sessionApprovals, k)
		}
	}
}

func deliverReply[T any](mu *sync.Mutex, m map[string]chan T, id string, val T) {
	mu.Lock()
	ch := m[id]
	mu.Unlock()
	if ch != nil {
		select {
		case ch <- val:
		default:
		}
	}
}

func registerWaiter[T any](mu *sync.Mutex, m map[string]chan T, id string) (chan T, func()) {
	ch := make(chan T, 1)
	mu.Lock()
	m[id] = ch
	mu.Unlock()
	return ch, func() {
		mu.Lock()
		if m[id] == ch {
			delete(m, id)
		}
		mu.Unlock()
	}
}

func withRemote[T any](a *App, id string, fn func(*remote.Session) (T, error)) (T, error) {
	s, err := a.get(id)
	if err != nil {
		var zero T
		return zero, err
	}
	return fn(s)
}

func withRemoteErr(a *App, id string, fn func(*remote.Session) error) error {
	s, err := a.get(id)
	if err != nil {
		return err
	}
	return fn(s)
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	runtime.OnFileDrop(ctx, func(x, y int, paths []string) {
		if len(paths) > 0 {
			runtime.EventsEmit(a.ctx, "shell:filedrop", map[string]any{"x": x, "y": y, "paths": paths})
		}
	})
	a.initAgentBridge()
	if ws, err := startTermWSServer(a); err == nil {
		a.ws = ws
	}
	a.tray = startSystemTray(a)
	go ensureMainWindowIcons(a.trayHWND())
	if a.singleInstance != nil {
		a.singleInstance.SetHandler(a.showMainWindow)
	}
	go func() {
		if st, err := a.getCachedSettings(); err != nil || !st.AutoStartInitialized {
			if local.EnsureDefaultAutoStart() == nil {
				a.invalidateSettingsCache()
			}
		}
		_ = local.SyncAutoStartPath()
	}()
}

func (a *App) TermWSURL(sessionID string) string { return a.ws.URLForSession(sessionID) }

func (a *App) saveWindowBounds(ctx context.Context) {
	if a.uninstalling.Load() || ctx == nil || runtime.WindowIsMinimised(ctx) {
		return
	}
	maximised := runtime.WindowIsMaximised(ctx)
	var w, h int
	if !maximised {
		w, h = runtime.WindowGetSize(ctx)
	}
	_, _ = local.UpdateSettings(func(st *local.AppSettings) error {
		st.WindowMaximised = maximised
		if w >= 880 && w <= 3840 && h >= 560 && h <= 2160 {
			st.WindowWidth, st.WindowHeight = w, h
		}
		return nil
	})
	a.invalidateSettingsCache()
}

func (a *App) beforeClose(ctx context.Context) bool {
	if a.uninstalling.Load() {
		return false
	}
	a.saveWindowBounds(ctx)
	if a.quitting.Load() || os.Getenv("SHELL_EXIT_ON_CLOSE") == "1" {
		return false
	}
	if st, err := a.getCachedSettings(); err == nil && st.CloseToTray {
		runtime.WindowHide(ctx)
		return true
	}
	return false
}

func (a *App) showMainWindow() {
	if a.ctx == nil {
		return
	}
	if runtime.WindowIsMinimised(a.ctx) {
		runtime.WindowUnminimise(a.ctx)
	}
	runtime.WindowShow(a.ctx)
	focusShellWindow(a.trayHWND())
}

func (a *App) quitApp() {
	if !a.uninstalling.Load() {
		a.saveWindowBounds(a.ctx)
	}
	a.quitting.Store(true)
	if a.tray != nil {
		a.tray.Stop()
	}
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
}

func (a *App) activeSessionCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.live) + len(a.headless)
}

func (a *App) closeAllSessions(cancelTransfers bool) int {
	a.mu.Lock()
	ids := make([]string, 0, len(a.live))
	for id := range a.live {
		ids = append(ids, id)
	}
	headlessList := make([]*liveSession, 0, len(a.headless))
	for id, e := range a.headless {
		headlessList = append(headlessList, e)
		delete(a.headless, id)
		a.clearSessionApprovalsLocked(id)
	}
	if cancelTransfers {
		for tid, cancel := range a.transfers {
			cancel()
			delete(a.transfers, tid)
		}
	}
	a.mu.Unlock()
	for _, id := range ids {
		a.Disconnect(id)
	}
	for _, e := range headlessList {
		e.close()
	}
	a.closeAllPooledJumps()
	return len(ids) + len(headlessList)
}

func (a *App) disconnectAllSessions() {
	if total := a.closeAllSessions(false); a.ctx != nil && total > 0 {
		runtime.EventsEmit(a.ctx, "shell:notice", fmt.Sprintf("已关闭 %d 个终端会话", total))
	}
}

func (a *App) stopRuntimeServices(clearBridge bool) {
	if a.singleInstance != nil {
		a.singleInstance.Close()
	}
	if a.tray != nil {
		a.tray.Stop()
	}
	if a.ws != nil {
		a.ws.Stop()
	}
	a.stopAgentBridge(clearBridge)
	a.closeAllSessions(true)
}

func (a *App) shutdown(context.Context) {
	a.stopRuntimeServices(!a.uninstalling.Load())
	cleanupRuntimeLeftovers()
}

func (a *App) GetAutoStart() bool {
	enabled, _ := local.IsAutoStartEnabled()
	return enabled
}

func (a *App) SetAutoStart(enabled bool) (bool, error) {
	if err := local.SetAutoStart(enabled); err != nil {
		cur, _ := local.IsAutoStartEnabled()
		return cur, err
	}
	if _, err := local.UpdateSettings(func(st *local.AppSettings) error {
		st.AutoStartInitialized = true
		return nil
	}); err == nil {
		a.invalidateSettingsCache()
	}
	if cur, err := local.IsAutoStartEnabled(); err == nil {
		return cur, nil
	}
	return enabled, nil
}

func (a *App) UninstallAndQuit(removeData bool) error {
	if err := cleanAutoStartRegistry(); err != nil {
		return err
	}
	a.uninstalling.Store(true)
	a.quitting.Store(true)
	a.stopRuntimeServices(true)

	if removeData {
		if dataDir, err := local.DataDir(); err == nil && dataDir != "" {
			for _, sub := range []string{"config", "security", "logs", "runtime"} {
				_ = os.RemoveAll(filepath.Join(dataDir, sub))
			}
			_ = launchDataCleanup(os.Getpid(), dataDir)
		}
	}
	if a.ctx != nil {
		go func() { time.Sleep(80 * time.Millisecond); a.quitApp() }()
	} else {
		a.quitApp()
	}
	return nil
}

type AppInfoView struct {
	Version string `json:"version"`
	DataDir string `json:"dataDir"`
}

func (a *App) AppInfo() AppInfoView {
	dir, _ := local.DataDir()
	return AppInfoView{Version: appVersion, DataDir: dir}
}

func (a *App) OpenDataDir() error {
	dir, err := local.DataDir()
	if err != nil {
		return err
	}
	_ = os.MkdirAll(dir, 0700)
	return openInExplorer(dir, false)
}

// --- Profiles ---

// ProfileView embeds local.Profile so its JSON wire format stays completely flat.
type ProfileView struct {
	local.Profile
	Remembered bool `json:"remembered"`
}

func toProfileView(p local.Profile, remembered, hasProxyPassword bool) ProfileView {
	p.HasProxyPassword = hasProxyPassword
	return ProfileView{Profile: p, Remembered: remembered}
}

func view(p local.Profile) (ProfileView, error) {
	saved, hasProxy, err := local.SecretFlagsForProfile(p)
	return toProfileView(p, saved, p.HasProxyPassword || hasProxy), err
}

func profileViewsBatch(rows []local.Profile) ([]ProfileView, error) {
	if len(rows) == 0 {
		return []ProfileView{}, nil
	}
	ids := make([]string, 0, len(rows)*2)
	for _, p := range rows {
		ids = append(ids, p.ID)
		if p.ID != "" && (p.ProxyType == "socks5" || p.ProxyType == "http") {
			ids = append(ids, "proxy:"+p.ID)
		}
	}
	savedMap, err := local.SecretIDs(ids)
	if err != nil {
		return nil, err
	}
	result := make([]ProfileView, 0, len(rows))
	for _, p := range rows {
		hasProxy := p.HasProxyPassword || ((p.ProxyType == "socks5" || p.ProxyType == "http") && savedMap["proxy:"+p.ID])
		result = append(result, toProfileView(p, savedMap[p.ID], hasProxy))
	}
	return result, nil
}

func (a *App) Profiles() ([]ProfileView, error) {
	rows, err := a.getCachedProfiles()
	if err != nil {
		return nil, err
	}
	return profileViewsBatch(rows)
}

func preserveProxyPasswordFlag(p *local.Profile) {
	if p == nil || p.HasProxyPassword || strings.TrimSpace(p.ID) == "" {
		return
	}
	if mode := strings.ToLower(strings.TrimSpace(p.ProxyType)); mode != "socks5" && mode != "http" {
		return
	}
	if has, err := local.HasProxySecret(p.ID); err == nil && has {
		p.HasProxyPassword = true
	}
}

func (a *App) SaveProfile(p local.Profile) (ProfileView, error) {
	preserveProxyPasswordFlag(&p)
	saved, err := local.SaveProfile(p)
	if err != nil {
		return ProfileView{}, err
	}
	a.invalidateProfileCache()
	a.retirePooledJumpsByProfile(saved.ID)
	return view(saved)
}

func (a *App) GetProfileSecret(id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", nil
	}
	p, ok, err := a.getCachedProfileByID(id)
	if err != nil || !ok {
		return "", err
	}
	return local.LoadSecret(p)
}

func (a *App) SaveProfileWithSecret(p local.Profile, secret string, remember, keepExisting bool) (ProfileView, error) {
	saved, hasSecret, hasProxySecret, err := local.SaveProfileWithSecret(p, secret, remember, keepExisting)
	if err != nil {
		return ProfileView{}, err
	}
	a.invalidateProfileCache()
	a.retirePooledJumpsByProfile(saved.ID)
	return toProfileView(saved, hasSecret, saved.HasProxyPassword || hasProxySecret), nil
}

func (a *App) DuplicateProfile(id string) (ProfileView, error) {
	cloned, err := local.DuplicateProfile(id)
	if err != nil {
		return ProfileView{}, err
	}
	a.invalidateProfileCache()
	return view(cloned)
}

func (a *App) DeleteProfile(id string) error {
	err := local.DeleteProfile(id)
	if err == nil {
		a.invalidateProfileCache()
		a.retirePooledJumpsByProfile(id)
	}
	return err
}

func (a *App) DeleteProfiles(ids []string) error {
	err := local.DeleteProfiles(ids)
	if err == nil {
		a.invalidateProfileCache()
		for _, id := range ids {
			a.retirePooledJumpsByProfile(id)
		}
	}
	return err
}

func (a *App) SetProfilesGroup(ids []string, group string) error {
	err := local.SetProfilesGroup(ids, group)
	if err == nil {
		a.invalidateProfileCache()
	}
	return err
}

func (a *App) ForgetSecret(id string) error {
	err := local.ForgetSecret(id)
	if err == nil {
		a.retirePooledJumpsByProfile(id)
	}
	return err
}

func (a *App) retireProxyJumps(profileID string) {
	if id := strings.TrimSpace(profileID); id == "" || strings.EqualFold(id, "global") {
		a.retirePooledJumpsByProfile("")
	} else {
		a.retirePooledJumpsByProfile(id)
	}
}

func (a *App) SaveProxySecret(profileID, secret string) error {
	if err := local.SaveProxySecret(profileID, secret); err != nil {
		return err
	}
	a.invalidateProfileCache()
	invalidateUpdaterProxyCache()
	a.retireProxyJumps(profileID)
	return nil
}

func (a *App) LoadProxySecret(profileID string) (string, error) { return local.LoadProxySecret(profileID) }

func (a *App) DeleteProxySecret(profileID string) error {
	if err := local.DeleteProxySecret(profileID); err != nil {
		return err
	}
	a.invalidateProfileCache()
	invalidateUpdaterProxyCache()
	a.retireProxyJumps(profileID)
	return nil
}

func (a *App) PickKey() (string, error) {
	home, _ := os.UserHomeDir()
	defaultDir := filepath.Join(home, ".ssh")
	if _, err := os.Stat(defaultDir); err != nil {
		defaultDir = ""
	}
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{Title: "选择 SSH 私钥", DefaultDirectory: defaultDir})
}

// --- SSH Connection & Auth ---

func (a *App) ConfirmHost(id string, accept bool) { deliverReply(&a.mu, a.verify, id, accept) }
func (a *App) AnswerChallenge(id string, answers []string, accept bool) {
	deliverReply(&a.mu, a.challenges, id, challengeReply{answers, accept})
}

func (a *App) challenge(ctx context.Context, id, host, user, instruction string, questions []string, echo []bool) ([]string, error) {
	if len(questions) > 32 || len(questions) != len(echo) {
		return nil, errors.New("服务器认证提示无效")
	}
	if len(questions) == 0 {
		return []string{}, nil
	}
	if a.ctx == nil {
		return nil, errors.New("当前界面未就绪，无法完成交互式认证")
	}
	ch, cleanup := registerWaiter(&a.mu, a.challenges, id)
	defer cleanup()
	runtime.EventsEmit(a.ctx, "ssh:challenge", map[string]any{
		"id": id, "host": host, "user": user, "instruction": instruction, "questions": questions, "echo": echo,
	})
	select {
	case result := <-ch:
		if result.ok && len(result.answers) == len(questions) {
			return result.answers, nil
		}
		return nil, errors.New("认证已取消")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *App) confirm(ctx context.Context, id, host, algo, fingerprint string) bool {
	return a.confirmHostKey(ctx, id, host, algo, fingerprint, "", false)
}

func (a *App) confirmChanged(ctx context.Context, id, host, algo, newFingerprint, oldFingerprint string) bool {
	return a.confirmHostKey(ctx, id, host, algo, newFingerprint, oldFingerprint, true)
}

func (a *App) confirmHostKey(ctx context.Context, id, host, algo, fingerprint, oldFingerprint string, changed bool) bool {
	if a.ctx == nil {
		return false
	}
	ch, cleanup := registerWaiter(&a.mu, a.verify, id)
	defer cleanup()
	payload := map[string]any{"id": id, "host": host, "algorithm": algo, "fingerprint": fingerprint, "changed": changed}
	if oldFingerprint != "" {
		payload["previousFingerprint"] = oldFingerprint
	}
	runtime.EventsEmit(a.ctx, "ssh:verify", payload)
	select {
	case ok := <-ch:
		return ok
	case <-ctx.Done():
		return false
	}
}

func buildProxyConfig(secretOwner, mode, host string, port int, user string) remote.ProxyConfig {
	password := ""
	if strings.TrimSpace(secretOwner) != "" {
		target := local.ProxyTargetFingerprint(mode, host, port, user)
		if sec, err := local.LoadProxySecretForTarget(secretOwner, target); err == nil {
			password = sec
		}
	}
	return remote.ProxyConfig{Type: mode, Host: host, Port: port, User: strings.TrimSpace(user), Password: password}
}

func effectiveProxyConfig(p local.Profile, st local.AppSettings) remote.ProxyConfig {
	switch mode := strings.ToLower(strings.TrimSpace(p.ProxyType)); mode {
	case "direct", "system":
		return remote.ProxyConfig{Type: mode}
	case "socks5", "http":
		return buildProxyConfig(p.ID, mode, p.ProxyHost, p.ProxyPort, p.ProxyUser)
	}
	switch gMode := strings.ToLower(strings.TrimSpace(st.ProxyMode)); gMode {
	case "system":
		return remote.ProxyConfig{Type: "system"}
	case "socks5", "http":
		if st.ProxyHost != "" && st.ProxyPort > 0 {
			return buildProxyConfig("global", gMode, st.ProxyHost, st.ProxyPort, st.ProxyUser)
		}
	}
	return remote.ProxyConfig{Type: "direct"}
}

func (a *App) DetectSystemProxy() remote.SystemProxyInfo { return remote.DetectSystemProxy() }

func applyAuthSecret(cfg *remote.Config, secret string) {
	if cfg.Auth == "key" {
		cfg.Passphrase = secret
	} else if cfg.Auth == "password" {
		cfg.Password = secret
	}
}

func (a *App) resolveJumpChain(jumpID string, settings local.AppSettings, visited map[string]bool, depth int) (*remote.Config, error) {
	if jumpID == "" {
		return nil, nil
	}
	if depth > 5 {
		return nil, errors.New("跳板机链路过深（最多 5 级）")
	}
	if visited[jumpID] {
		return nil, errors.New("检测到跳板机循环引用，请检查主机配置")
	}
	visited[jumpID] = true
	jp, ok, err := a.getCachedProfileByID(jumpID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("未找到所配置的跳板机主机资料")
	}
	parent, err := a.resolveJumpChain(jp.JumpHostID, settings, visited, depth+1)
	if err != nil {
		return nil, err
	}
	keepAlive := jp.KeepAliveSec
	if keepAlive == 0 && settings.DefaultKeepAlive > 0 {
		keepAlive = settings.DefaultKeepAlive
	}
	return &remote.Config{
		ProfileID: jp.ID, Host: jp.Host, Port: jp.Port, User: jp.User, Auth: jp.Auth, KeyPath: jp.KeyPath,
		KeepAliveSec: keepAlive, Proxy: effectiveProxyConfig(jp, settings), Jump: parent,
		DialJump: a.dialJumpClient, OnJumpDead: a.evictDeadJumpClient,
	}, nil
}

func (a *App) buildRemoteConfig(p local.Profile, secret string, cols, rows int, poolJumps bool) (remote.Config, error) {
	settings, _ := a.getCachedSettings()
	keepAlive := p.KeepAliveSec
	if keepAlive == 0 && settings.DefaultKeepAlive > 0 {
		keepAlive = settings.DefaultKeepAlive
	}
	visited := map[string]bool{}
	if p.ID != "" {
		visited[p.ID] = true
	}
	jumpCfg, err := a.resolveJumpChain(p.JumpHostID, settings, visited, 1)
	if err != nil {
		return remote.Config{}, err
	}
	cfg := remote.Config{
		Host: p.Host, User: p.User, Port: p.Port, Auth: p.Auth, KeyPath: p.KeyPath,
		Cols: cols, Rows: rows, KeepAliveSec: keepAlive, ForwardAgent: p.ForwardAgent,
		StartupCommand: p.StartupCommand, Proxy: effectiveProxyConfig(p, settings),
		Jump: jumpCfg, ProfileID: p.ID,
	}
	if poolJumps {
		cfg.DialJump, cfg.OnJumpDead = a.dialJumpClient, a.evictDeadJumpClient
	}
	applyAuthSecret(&cfg, secret)
	return cfg, nil
}

func (a *App) sshAuthCallbacks(ctx context.Context, id, defaultHost string, showWindow bool) remote.Callbacks {
	prep := func() bool {
		if !showWindow {
			return true
		}
		if a.ctx == nil {
			return false
		}
		a.showMainWindow()
		return true
	}
	return remote.Callbacks{
		Verify: func(host, algorithm, fingerprint string) bool {
			return prep() && a.confirm(ctx, id, host, algorithm, fingerprint)
		},
		VerifyChanged: func(host, algorithm, newFingerprint, oldFingerprint string) bool {
			return prep() && a.confirmChanged(ctx, id, host, algorithm, newFingerprint, oldFingerprint)
		},
		Challenge: func(user, instruction string, questions []string, echo []bool) ([]string, error) {
			if !prep() {
				return nil, errors.New("后台静默模式无法完成交互式 2FA 认证")
			}
			return a.challenge(ctx, id, defaultHost, user, instruction, questions, echo)
		},
		ChallengeWithHost: func(host, user, instruction string, questions []string, echo []bool) ([]string, error) {
			if !prep() {
				return nil, errors.New("后台静默模式无法完成交互式 2FA 认证")
			}
			if strings.TrimSpace(host) == "" {
				host = defaultHost
			}
			return a.challenge(ctx, id, host, user, instruction, questions, echo)
		},
	}
}

func (a *App) registerLiveSession(id string, entry *liveSession) (func(), error) {
	a.mu.Lock()
	if _, found := a.live[id]; found {
		a.mu.Unlock()
		entry.cancel()
		return nil, errors.New("此会话已打开")
	}
	a.live[id] = entry
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		if a.live[id] == entry {
			delete(a.live, id)
		}
		a.clearSessionApprovalsLocked(id)
		a.mu.Unlock()
		entry.cancel()
	}, nil
}

func (a *App) Connect(id string, p local.Profile, secret string, remember bool, cols, rows int) (connectErr error) {
	defer func() { a.finishVisibleConnect(p, id, connectErr) }()
	if len(id) < 1 || len(id) > 80 {
		return errors.New("无效的会话标识")
	}
	if secret == "" && remember && p.ID != "" {
		var err error
		if secret, err = local.LoadSecret(p); err != nil {
			return err
		}
	}
	cfg, err := a.buildRemoteConfig(p, secret, cols, rows, true)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(a.baseContext())
	entry := &liveSession{cancel: cancel, profile: p}
	remove, err := a.registerLiveSession(id, entry)
	if err != nil {
		return err
	}

	var exited atomic.Bool
	cb := a.sshAuthCallbacks(ctx, id, p.Host, false)
	cb.Status = func(stage, message string) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "ssh:status", id, stage, message)
		}
	}
	cb.OnReady = func(ready *remote.Session) {
		a.mu.Lock()
		active := a.live[id] == entry
		if active {
			entry.session = ready
		}
		a.mu.Unlock()
		if active {
			a.finishVisibleConnect(p, id, nil)
		}
	}
	cb.Output = func(data []byte) { a.sendTerminalOutput(id, data) }
	cb.Latency = func(ms int64) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "ssh:latency", id, ms)
		}
	}
	cb.End = func(err error) {
		exited.Store(true)
		message := "连接已关闭"
		if err != nil && ctx.Err() == nil {
			message = err.Error()
		}
		remove()
		a.ws.FinishSession(id)
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "ssh:end", id, message)
		}
	}

	s, err := remote.Connect(ctx, cfg, cb)
	if err != nil {
		remove()
		return err
	}
	a.mu.Lock()
	active := a.live[id] == entry
	if active {
		entry.session = s
	}
	a.mu.Unlock()
	if !active {
		if exited.Load() {
			return nil
		}
		s.Close()
		return context.Canceled
	}
	go func(prof local.Profile, sec string, rem bool, sess *remote.Session) {
		if prof.ID != "" && local.TouchProfile(prof.ID) == nil {
			a.invalidateProfileCache()
		}
		if rem && sec != "" && prof.ID != "" && prof.Auth != "agent" {
			if err := local.RememberSecret(prof, sec); err != nil && a.ctx != nil {
				runtime.EventsEmit(a.ctx, "shell:notice", "连接已建立，但未能记住凭据："+err.Error())
			}
		}
		for _, tr := range prof.Tunnels {
			if !tr.AutoStart {
				continue
			}
			if _, tErr := sess.StartTunnel(remote.TunnelSpec{
				ID: tr.ID, Name: tr.Name, Mode: tr.Mode, BindHost: tr.BindHost, BindPort: tr.BindPort,
				TargetHost: tr.TargetHost, TargetPort: tr.TargetPort,
			}); tErr != nil && a.ctx != nil {
				runtime.EventsEmit(a.ctx, "shell:notice", fmt.Sprintf("自动启动端口转发「%s」失败：%v", tr.Name, tErr))
			}
		}
	}(p, secret, remember, s)
	return nil
}

func (a *App) TestConnection(p local.Profile, secret string) (int64, error) {
	p.Host, p.User = strings.TrimSpace(p.Host), strings.TrimSpace(p.User)
	p.KeyPath, p.Auth = strings.TrimSpace(p.KeyPath), strings.ToLower(strings.TrimSpace(p.Auth))
	p.JumpHostID = strings.TrimSpace(p.JumpHostID)

	if p.Host == "" {
		return 0, errors.New("请填写有效的主机地址")
	}
	if p.User == "" {
		return 0, errors.New("请填写有效的 SSH 用户名")
	}
	if p.Port == 0 {
		p.Port = 22
	}
	if p.Port < 1 || p.Port > 65535 {
		return 0, errors.New("端口必须在 1 到 65535 之间")
	}
	switch p.Auth {
	case "", "password":
		p.Auth = "password"
	case "agent":
	case "key":
		if p.KeyPath == "" {
			return 0, errors.New("密钥认证需要有效的私钥文件路径")
		}
	default:
		return 0, errors.New("请选择密码、私钥文件或 SSH Agent 认证")
	}

	if secret == "" && p.ID != "" && (p.Auth == "password" || p.Auth == "key") {
		var err error
		if secret, err = local.LoadSecret(p); err != nil {
			return 0, err
		}
	}
	cfg, err := a.buildRemoteConfig(p, secret, 0, 0, false)
	if err != nil {
		return 0, err
	}
	cfg.KeepAliveSec, cfg.StartupCommand = 0, ""
	for hop := cfg.Jump; hop != nil; hop = hop.Jump {
		if err := a.loadJumpCredential(hop); err != nil {
			return 0, err
		}
	}

	testID := "test-" + newTransferID()
	ctx, cancel := context.WithTimeout(a.baseContext(), 25*time.Second)
	defer cancel()
	return remote.TestConnection(ctx, cfg, a.sshAuthCallbacks(ctx, testID, p.Host, false))
}

func (a *App) get(id string) (*remote.Session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.live[id]; e != nil && e.session != nil {
		return e.session, nil
	}
	return nil, errors.New("SSH 会话未连接")
}

type terminalTarget interface {
	Write([]byte) error
	Resize(cols, rows int) error
}

func (a *App) getTerminal(id string) (terminalTarget, error) {
	a.mu.Lock()
	e := a.live[id]
	var lp *localpty.Session
	var rs *remote.Session
	if e != nil {
		lp, rs = e.localPTY, e.session
	}
	a.mu.Unlock()
	if lp != nil {
		return lp, nil
	}
	if rs != nil {
		return rs, nil
	}
	return nil, errors.New("终端会话未连接")
}

func (a *App) writeTerminalInput(id string, data []byte) error {
	t, err := a.getTerminal(id)
	if err != nil {
		return err
	}
	return t.Write(data)
}

func (a *App) LocalShells() []localpty.ShellProfile {
	if shells := localpty.DetectShells(); shells != nil {
		return shells
	}
	return []localpty.ShellProfile{}
}

func (a *App) StartLocalTerminal(id, shellID, cwd string, cols, rows int) (localpty.ShellProfile, error) {
	id = strings.TrimSpace(id)
	if len(id) < 1 || len(id) > 80 {
		return localpty.ShellProfile{}, errors.New("无效的会话标识")
	}
	var (
		shell localpty.ShellProfile
		err   error
	)
	if shellID = strings.TrimSpace(shellID); shellID == "" {
		settings, _ := a.getCachedSettings()
		shell, err = localpty.ResolveShellOrDefault(settings.DefaultLocalShell)
	} else {
		shell, err = localpty.ResolveShell(shellID)
	}
	if err != nil {
		return localpty.ShellProfile{}, err
	}

	ctx, cancel := context.WithCancel(a.baseContext())
	entry := &liveSession{
		cancel: cancel, isLocal: true, localShell: shell, localCwd: strings.TrimSpace(cwd),
		profile: local.Profile{Name: shell.Name, Host: "local"},
	}
	remove, err := a.registerLiveSession(id, entry)
	if err != nil {
		return localpty.ShellProfile{}, err
	}

	var exited atomic.Bool
	sess, err := localpty.Start(localpty.Options{
		Command: shell.Command, Args: shell.Args, Cwd: cwd, Cols: cols, Rows: rows,
		OnOutput: func(data []byte) { a.sendTerminalOutput(id, data) },
		OnExit: func(exitCode int, exitErr error) {
			exited.Store(true)
			message := "本地终端已退出"
			if exitCode != 0 {
				message = fmt.Sprintf("本地终端已退出（代码 %d）", exitCode)
			} else if exitErr != nil && ctx.Err() == nil {
				message = exitErr.Error()
			}
			remove()
			a.ws.FinishSession(id)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "ssh:end", id, message)
			}
		},
	})
	if err != nil {
		remove()
		return localpty.ShellProfile{}, err
	}
	a.mu.Lock()
	active := a.live[id] == entry
	if active {
		entry.localPTY = sess
	}
	a.mu.Unlock()
	if !active && !exited.Load() {
		_ = sess.Close()
		return localpty.ShellProfile{}, context.Canceled
	}
	return shell, nil
}

func (a *App) Disconnect(id string) {
	a.mu.Lock()
	e := a.live[id]
	delete(a.live, id)
	a.mu.Unlock()
	e.close()
	if a.ws != nil {
		a.ws.CloseSession(id)
	}
}

func (a *App) Input(id, data string) error {
	if len(data) > 2<<20 {
		return errors.New("单次输入过大")
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return err
	}
	return a.writeTerminalInput(id, b)
}

func (a *App) Resize(id string, cols, rows int) error {
	t, err := a.getTerminal(id)
	if err != nil {
		return err
	}
	return t.Resize(cols, rows)
}

func (a *App) ProbeSession(id string) (int64, error) {
	return withRemote(a, id, func(s *remote.Session) (int64, error) { return s.Probe(a.baseContext()) })
}
func (a *App) FetchStats(id string) (remote.ServerStats, error) {
	return withRemote(a, id, func(s *remote.Session) (remote.ServerStats, error) { return s.FetchStats(a.baseContext()) })
}
func (a *App) InstallPublicKey(id, pubKey string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.InstallPublicKey(a.baseContext(), pubKey) })
}

var saveTranscriptDialog = func(ctx context.Context, opts runtime.SaveDialogOptions) (string, error) {
	if ctx == nil {
		return "", errors.New("窗口尚未就绪")
	}
	return runtime.SaveFileDialog(ctx, opts)
}

func (a *App) sendTerminalOutput(sessionID string, data []byte) {
	if a.ws != nil && a.ws.SendOutput(sessionID, data) {
		return
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "ssh:data", sessionID, base64.StdEncoding.EncodeToString(data))
	}
	termbuf.PutChunk(data)
}

func writeTranscriptAtomic(dest string, data []byte) error { return winfs.WriteAtomic(dest, data) }

func (a *App) SaveTranscript(defaultName, content string) (string, error) {
	if defaultName == "" {
		defaultName = "shell-session.log"
	}
	dest, err := saveTranscriptDialog(a.ctx, runtime.SaveDialogOptions{
		Title: "导出终端日志", DefaultFilename: defaultName,
		Filters: []runtime.FileFilter{
			{DisplayName: "日志文件 (*.log;*.txt)", Pattern: "*.log;*.txt"},
			{DisplayName: "所有文件 (*.*)", Pattern: "*.*"},
		},
	})
	if err != nil || dest == "" {
		return "", err
	}
	if err := writeTranscriptAtomic(dest, []byte(content)); err != nil {
		return "", err
	}
	return dest, nil
}

// --- SFTP File Operations ---

func (a *App) RealPath(id, dir string) (string, error) {
	return withRemote(a, id, func(s *remote.Session) (string, error) { return s.RealPath(dir) })
}
func (a *App) ListFiles(id, dir string) ([]remote.Entry, error) {
	return withRemote(a, id, func(s *remote.Session) ([]remote.Entry, error) { return s.List(dir) })
}
func (a *App) BrowseDirectory(id, dir string) (remote.DirectoryListing, error) {
	return withRemote(a, id, func(s *remote.Session) (remote.DirectoryListing, error) {
		return s.BrowseDirectory(a.baseContext(), dir)
	})
}
func (a *App) ResolveFileLink(id, filePath string) (remote.Entry, error) {
	return withRemote(a, id, func(s *remote.Session) (remote.Entry, error) { return s.ResolveFileLink(filePath) })
}

func newTransferID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (a *App) registerTransfer() (string, context.Context, func()) {
	tid := newTransferID()
	ctx, cancel := context.WithCancel(a.baseContext())
	a.mu.Lock()
	a.transfers[tid] = cancel
	a.mu.Unlock()
	return tid, ctx, func() {
		cancel()
		a.mu.Lock()
		delete(a.transfers, tid)
		a.mu.Unlock()
	}
}

func (a *App) CancelTransfer(transferID string) {
	a.mu.Lock()
	cancel := a.transfers[transferID]
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) PickUploadFiles() ([]string, error) {
	return runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: "选择要上传的文件"})
}

func (a *App) UploadLocalPaths(id, dir string, paths []string, overwrite bool) ([]string, error) {
	s, err := a.get(id)
	if err != nil {
		return nil, err
	}
	uploaded := make([]string, 0, len(paths))
	var firstErr error
	for _, localPath := range paths {
		if strings.TrimSpace(localPath) == "" {
			continue
		}
		info, statErr := os.Stat(localPath)
		if statErr != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
			if firstErr == nil {
				firstErr = fmt.Errorf("跳过非普通文件：%s", filepath.Base(localPath))
			}
			continue
		}
		leaf := filepath.Base(filepath.Clean(localPath))
		target := path.Join(dir, leaf)
		var upErr error
		if info.IsDir() {
			upErr = a.runTrackedTransfer(id, leaf, "upload", localPath, target, 0, true, func(ctx context.Context, report func(int64, int64, string)) error {
				_, err := s.UploadDir(ctx, localPath, target, overwrite, report)
				return err
			})
		} else {
			upErr = a.runTrackedTransfer(id, leaf, "upload", localPath, target, info.Size(), false, func(ctx context.Context, report func(int64, int64, string)) error {
				return s.UploadFile(ctx, localPath, target, overwrite, func(done, total int64) { report(done, total, "") })
			})
		}
		if upErr != nil {
			if firstErr == nil {
				firstErr = upErr
			}
			continue
		}
		uploaded = append(uploaded, target)
	}
	return uploaded, firstErr
}

func (a *App) UploadFile(id, dir string) (string, error) {
	files, err := a.PickUploadFiles()
	if err != nil || len(files) == 0 {
		return "", err
	}
	done, err := a.UploadLocalPaths(id, dir, files, true)
	if err != nil || len(done) == 0 {
		return "", err
	}
	return done[len(done)-1], nil
}

func (a *App) DownloadFile(id, remotePath string, overwrite bool) (string, error) {
	s, err := a.get(id)
	if err != nil {
		return "", err
	}
	leaf := filepath.Base(path.Base(remotePath))
	if leaf == "." || leaf == ".." || strings.ContainsAny(leaf, `<>:"/\|?*`) {
		return "", errors.New("文件名不适用于 Windows")
	}
	name, err := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{Title: "下载到", DefaultFilename: leaf})
	if err != nil || name == "" {
		return "", err
	}
	if err := a.downloadRemoteFileInto(s, id, remotePath, name, leaf); err != nil {
		return "", err
	}
	return name, nil
}

func (a *App) MakeDir(id, remoteDir string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.Mkdir(remoteDir) })
}
func (a *App) CreateRemoteFile(id, remotePath string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.CreateEmptyFile(remotePath) })
}
func (a *App) RenameRemote(id, oldPath, newPath string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.Rename(oldPath, newPath) })
}
func (a *App) DeleteRemote(id, targetPath string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.DeleteContext(a.baseContext(), targetPath) })
}
func (a *App) ChmodRemote(id, remotePath string, mode uint32) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.Chmod(remotePath, mode) })
}
func (a *App) ReadRemoteText(id, remotePath string) (string, error) {
	return withRemote(a, id, func(s *remote.Session) (string, error) { return s.ReadText(remotePath) })
}
func (a *App) WriteRemoteText(id, remotePath, content string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { return s.EditText(remotePath, content) })
}

// --- Port Forwarding Tunnels ---

func (a *App) StartTunnel(id string, spec remote.TunnelSpec) (remote.TunnelStatus, error) {
	return withRemote(a, id, func(s *remote.Session) (remote.TunnelStatus, error) { return s.StartTunnel(spec) })
}
func (a *App) StopTunnel(id, tunnelID string) error {
	return withRemoteErr(a, id, func(s *remote.Session) error { s.StopTunnel(tunnelID); return nil })
}
func (a *App) ListTunnels(id string) ([]remote.TunnelStatus, error) {
	s, err := a.get(id)
	if err != nil {
		return []remote.TunnelStatus{}, nil
	}
	return s.ListTunnels(), nil
}

// --- Snippets, Settings, Known Hosts, SSH Keys, Backup ---

func (a *App) Snippets() ([]local.Snippet, error)                 { return local.Snippets() }
func (a *App) SaveSnippet(s local.Snippet) (local.Snippet, error) { return local.SaveSnippet(s) }
func (a *App) DeleteSnippet(id string) error                      { return local.DeleteSnippet(id) }
func (a *App) GetSettings() (local.AppSettings, error)            { return a.getCachedSettings() }

func (a *App) SaveSettings(s local.AppSettings) (local.AppSettings, error) {
	saved, err := local.SaveSettings(s)
	if err == nil {
		a.invalidateSettingsCache()
		a.retirePooledJumpsByProfile("")
	}
	return saved, err
}

func (a *App) UpdatePreferences(changes map[string]any) (local.AppSettings, error) {
	data, err := json.Marshal(changes)
	if err != nil {
		return local.AppSettings{}, err
	}
	saved, err := local.UpdateSettings(func(current *local.AppSettings) error {
		s := *current
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		s.WindowWidth, s.WindowHeight = current.WindowWidth, current.WindowHeight
		s.WindowMaximised, s.AutoStartInitialized = current.WindowMaximised, current.AutoStartInitialized
		*current = s
		return nil
	})
	if err == nil {
		a.invalidateSettingsCache()
		for _, k := range []string{"proxyMode", "proxyHost", "proxyPort", "proxyUser"} {
			if _, ok := changes[k]; ok {
				a.retirePooledJumpsByProfile("")
				break
			}
		}
	}
	return saved, err
}

func (a *App) KnownHosts() ([]local.KnownHostEntry, error) { return local.ListKnownHosts() }
func (a *App) RemoveKnownHost(line int) error              { return local.RemoveKnownHost(line) }
func (a *App) RemoveKnownHosts(lines []int) error          { return local.RemoveKnownHosts(lines) }
func (a *App) ClearKnownHosts() error                      { return local.ClearKnownHosts() }
func (a *App) LocalKeys() ([]local.LocalKeyInfo, error)    { return local.ListLocalKeys() }
func (a *App) GenerateSSHKey(name, algo, passphrase, comment string) (local.LocalKeyInfo, error) {
	return local.GenerateKey(name, algo, passphrase, comment)
}

type HostExportResult struct {
	Path     string   `json:"path"`
	Count    int      `json:"count"`
	Warnings []string `json:"warnings"`
}

func (a *App) ExportHosts(ids []string, format string) (HostExportResult, error) {
	options := runtime.SaveDialogOptions{Title: "导出服务器"}
	switch format {
	case "csv", "csv-sanitized":
		options.DefaultFilename = fmt.Sprintf("Shell-hosts-%s.csv", time.Now().Format("2006-01-02"))
		options.Filters = []runtime.FileFilter{{DisplayName: "CSV 主机列表 (*.csv)", Pattern: "*.csv"}}
	case "openssh":
		options.DefaultFilename = "ssh_config"
		options.Filters = []runtime.FileFilter{{DisplayName: "OpenSSH 配置", Pattern: "*"}}
	case "putty":
		options.DefaultFilename = "Shell-hosts.reg"
		options.Filters = []runtime.FileFilter{{DisplayName: "PuTTY 会话 (*.reg)", Pattern: "*.reg"}}
	default:
		return HostExportResult{}, errors.New("未知的服务器导出格式")
	}
	dest, err := runtime.SaveFileDialog(a.ctx, options)
	if err != nil || dest == "" {
		return HostExportResult{Warnings: []string{}}, err
	}
	count, warnings, err := local.ExportHostFile(dest, ids, format)
	if err != nil {
		return HostExportResult{}, err
	}
	if warnings == nil {
		warnings = []string{}
	}
	return HostExportResult{Path: dest, Count: count, Warnings: warnings}, nil
}

func (a *App) ExportBackup(includeSecrets bool, passphrase string) (string, error) {
	defaultName := "shell-backup.json"
	if passphrase != "" {
		defaultName = "shell-vault.json"
	}
	dest, err := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
		Title: "导出配置备份", DefaultFilename: defaultName,
		Filters: []runtime.FileFilter{{DisplayName: "JSON 备份 (*.json)", Pattern: "*.json"}},
	})
	if err != nil || dest == "" {
		return "", err
	}
	if err := local.ExportToFile(dest, includeSecrets, passphrase); err != nil {
		return "", err
	}
	return dest, nil
}

func (a *App) ImportBackup(passphrase string) (local.ImportSummary, error) {
	src, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "选择配置备份文件", Filters: []runtime.FileFilter{{DisplayName: "JSON 备份 (*.json)", Pattern: "*.json"}},
	})
	if err != nil || src == "" {
		return local.ImportSummary{}, err
	}
	summary, err := local.ImportFromFile(src, passphrase)
	if err == nil {
		a.invalidateProfileCache()
		a.invalidateSettingsCache()
		a.retirePooledJumpsByProfile("")
	}
	return summary, err
}

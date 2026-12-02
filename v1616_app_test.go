//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/remote"
	"github.com/haoch1/Shell/internal/security"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func TestSessionApprovalCacheKeyHardening(t *testing.T) {
	smartCfg := security.DefaultPolicyConfig()
	smartCfg.Mode = security.ModeSmart

	const restart = "ls -la && systemctl restart app"
	evalRestart := security.EvaluateCommand(restart, smartCfg, "")
	k1 := sessionApprovalCacheKey("s1", "exec", "mcp", "test", restart, evalRestart)
	if k1 != `s1|exec|"mcp"|"test"|`+restart {
		t.Fatalf("exact command key = %q", k1)
	}
	for _, tc := range []struct{ sid, kind, source, client, cmd string }{
		{"s2", "exec", "mcp", "test", restart},
		{"s1", "pty", "mcp", "test", restart},
		{"s1", "exec", "http", "test", restart},
		{"s1", "exec", "mcp", "other", restart},
		{"s1", "exec", "mcp", "test", "ls -la && systemctl restart other"},
		{"s1", "exec", "mcp", "test", "pwd && systemctl restart app"},
	} {
		if key := sessionApprovalCacheKey(tc.sid, tc.kind, tc.source, tc.client, tc.cmd, evalRestart); key == "" || key == k1 {
			t.Errorf("unexpected cache key %q for %+v", key, tc)
		}
	}
	noEnter := sessionApprovalCacheKey("s1", "pty", "mcp", "test", restart, evalRestart)
	if noEnter == sessionApprovalCacheKey("s1", "pty", "mcp", "test", restart+"\n", evalRestart) {
		t.Fatal("PTY approval must distinguish the Enter keystroke")
	}

	// 3. No-cache guard: Wrapped (sudo/doas), HasRedir (> / >>), shell wrappers, danger, dynamic mutators, and all-safe AskAll.
	noCacheCases := []struct {
		name string
		cmd  string
		mode security.PermissionMode
	}{
		{name: "sudo_wrapped_safe", cmd: "sudo ls /root", mode: security.ModeSmart},
		{name: "sudo_wrapped_caution", cmd: "sudo systemctl restart nginx", mode: security.ModeSmart},
		{name: "output_redir", cmd: "echo hello > /tmp/out.txt", mode: security.ModeSmart},
		{name: "append_redir_in_chain", cmd: "ls && cat a >> /tmp/b", mode: security.ModeSmart},
		{name: "bash_wrapper", cmd: `bash -c "systemctl restart nginx"`, mode: security.ModeSmart},
		{name: "python_wrapper_in_chain", cmd: `ls && python3 -c "print(1)"`, mode: security.ModeSmart},
		{name: "sh_wrapper", cmd: `sh -c "touch /tmp/x"`, mode: security.ModeSmart},
		{name: "xargs_wrapper", cmd: "ls | xargs touch", mode: security.ModeSmart},
		{name: "find_exec_mutator", cmd: "find /tmp -name '*.tmp' -exec rm {} +", mode: security.ModeSmart},
		{name: "awk_system_mutator", cmd: `awk 'BEGIN{system("id")}'`, mode: security.ModeSmart},
		{name: "env_only_segment", cmd: "FOO=bar", mode: security.ModeSmart},
		{name: "danger_command", cmd: "rm -rf /", mode: security.ModeSmart},
		{name: "ask_all_safe_only", cmd: "ls -la", mode: security.ModeAskAll},
	}
	for _, tc := range noCacheCases {
		cfg := security.DefaultPolicyConfig()
		cfg.Mode = tc.mode
		eval := security.EvaluateCommand(tc.cmd, cfg, "")
		if got := sessionApprovalCacheKey("s1", "exec", "mcp", "test", tc.cmd, eval); got != "" {
			t.Errorf("%s (%q): expected empty no-cache key, got %q (eval=%+v)", tc.name, tc.cmd, got, eval)
		}
	}

	// 4. Verify requestApproval respects empty cacheKey (never caches) vs non-empty cacheKey (caches exact key only).
	app := newApp()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	approveNext := func(decision string) {
		go func() {
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				app.mu.Lock()
				var id string
				for k := range app.approvals {
					id = k
					break
				}
				app.mu.Unlock()
				if id != "" {
					app.ResolveAgentApproval(id, decision)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}

	// Non-empty key caches for exact match, does not poison another non-safe command.
	approveNext("allow_session")
	if dec, ok := app.requestApproval(ctx, "mcp", "test", "h1", "s1", "shell_exec", restart, evalRestart, k1); !ok || dec != "session-allow" {
		t.Fatalf("first approval failed: dec=%q ok=%v", dec, ok)
	}
	// Second call with same key returns immediately from cache without waiting for ResolveAgentApproval.
	if dec, ok := app.requestApproval(ctx, "mcp", "test", "h1", "s1", "shell_exec", restart, evalRestart, k1); !ok || dec != "session-allow" {
		t.Fatalf("cached approval failed: dec=%q ok=%v", dec, ok)
	}
	// Different non-safe key must NOT hit the cache.
	k2 := sessionApprovalCacheKey("s1", "exec", "mcp", "test", "ls -la && systemctl restart other", evalRestart)
	app.mu.Lock()
	if app.sessionApprovals[k2] {
		app.mu.Unlock()
		t.Fatalf("unexpected cache hit for %q after approving %q", k2, k1)
	}
	app.mu.Unlock()

	// Empty key (redirection / wrapped) must NEVER be stored in sessionApprovals even if user sends allow_session.
	evalRedir := security.EvaluateCommand("echo hi > /tmp/file", smartCfg, "")
	approveNext("allow_session")
	if dec, ok := app.requestApproval(ctx, "mcp", "test", "h1", "s1", "shell_exec", "echo hi > /tmp/file", evalRedir, sessionApprovalCacheKey("s1", "exec", "mcp", "test", "echo hi > /tmp/file", evalRedir)); !ok || dec != "session-allow" {
		t.Fatalf("redir approval failed: dec=%q ok=%v", dec, ok)
	}
	app.mu.Lock()
	if len(app.sessionApprovals) != 1 || !app.sessionApprovals[k1] {
		app.mu.Unlock()
		t.Fatalf("expected only %q cached, got %+v", k1, app.sessionApprovals)
	}
	app.mu.Unlock()
}

func TestEvaluateRemoteSFTPPathCanonicalBlocking(t *testing.T) {
	cfg := security.DefaultPolicyConfig()
	cfg.Mode = security.ModeSmart
	cfg.DeniedPaths = append(cfg.DeniedPaths, "*/.ssh/authorized_keys")

	// 1. Relative sensitive path is blocked immediately (read and write).
	for _, write := range []bool{false, true} {
		eval, _, err := evaluateRemoteSFTPPath(".ssh/id_rsa", write, cfg, "", func(p string) (string, error) {
			t.Fatalf("realPath should not be needed when raw path %q is already denied", p)
			return "", nil
		})
		if err != nil {
			t.Fatalf("write=%v unexpected error: %v", write, err)
		}
		if eval.Decision != security.DecisionDeny {
			t.Fatalf("write=%v expected DecisionDeny for .ssh/id_rsa, got %+v", write, eval)
		}
	}

	// 2. Read symlink escape (/tmp/x -> /etc/shadow) is blocked after RealPath.
	eval, canon, err := evaluateRemoteSFTPPath("/tmp/x", false, cfg, "", func(p string) (string, error) {
		if p == "/tmp/x" {
			return "/etc/shadow", nil
		}
		return p, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eval.Decision != security.DecisionDeny || canon != "/etc/shadow" {
		t.Fatalf("expected symlink read escape to be denied at /etc/shadow, got eval=%+v canon=%q", eval, canon)
	}

	// 3. Write via symlinked parent dir (/tmp/linkdir/authorized_keys -> /root/.ssh/authorized_keys) is blocked.
	eval, canon, err = evaluateRemoteSFTPPath("/tmp/linkdir/authorized_keys", true, cfg, "", func(p string) (string, error) {
		if p == "/tmp/linkdir" {
			return "/root/.ssh", nil
		}
		return "", os.ErrNotExist
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eval.Decision != security.DecisionDeny || canon != "/root/.ssh/authorized_keys" {
		t.Fatalf("expected parent symlink write escape to be denied, got eval=%+v canon=%q", eval, canon)
	}

	// 4. Write traversing ".." after a symlink (/tmp/a/b/../shadow -> RealPath("/tmp/a/b/..") == "/etc") is blocked.
	eval, canon, err = evaluateRemoteSFTPPath("/tmp/a/b/../shadow", true, cfg, "", func(p string) (string, error) {
		if p == "/tmp/a/b/.." {
			return "/etc", nil
		}
		return "", os.ErrNotExist
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eval.Decision != security.DecisionDeny || canon != "/etc/shadow" {
		t.Fatalf("expected symlink+dotdot escape to be denied at /etc/shadow, got eval=%+v canon=%q", eval, canon)
	}

	// 5. Write where leaf itself is an existing symlink to /etc/shadow is denied before prompting.
	eval, canon, err = evaluateRemoteSFTPPath("/tmp/ok/evil", true, cfg, "", func(p string) (string, error) {
		switch p {
		case "/tmp/ok":
			return "/tmp/ok", nil
		case "/tmp/ok/evil":
			return "/etc/shadow", nil
		default:
			return "", os.ErrNotExist
		}
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eval.Decision != security.DecisionDeny || canon != "/etc/shadow" {
		t.Fatalf("expected leaf symlink write escape to be denied, got eval=%+v canon=%q", eval, canon)
	}

	// 6. Non-existent parent directory on write fails closed with an error.
	if _, _, err := evaluateRemoteSFTPPath("/tmp/nonexistent/app.conf", true, cfg, "", func(string) (string, error) {
		return "", os.ErrNotExist
	}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ErrNotExist for non-existent parent dir, got %v", err)
	}

	// 7. Normal new file write in an existing safe directory succeeds (DecisionAsk in ModeSmart) with canonical path.
	eval, canon, err = evaluateRemoteSFTPPath("sub/new.conf", true, cfg, "", func(p string) (string, error) {
		if p == "sub" {
			return "/home/alice/sub", nil
		}
		return "", os.ErrNotExist
	})
	if err != nil {
		t.Fatalf("unexpected error for normal write: %v", err)
	}
	if eval.Decision != security.DecisionAsk || canon != "/home/alice/sub/new.conf" {
		t.Fatalf("unexpected normal write eval=%+v canon=%q", eval, canon)
	}
}

func TestRetirePooledJumpsByProfileMultiHop(t *testing.T) {
	cfgA := remote.Config{ProfileID: "jump-A", Host: "10.0.0.1"}
	cfgB := remote.Config{ProfileID: "jump-B", Host: "10.0.0.2", Jump: &cfgA}
	cfgC := remote.Config{ProfileID: "jump-C", Host: "10.0.0.3", Jump: &cfgB}

	chain := collectJumpChainProfileIDs(cfgC)
	if strings.Join(chain, ",") != "jump-C,jump-B,jump-A" {
		t.Fatalf("collectJumpChainProfileIDs = %v, want [jump-C jump-B jump-A]", chain)
	}

	app := newApp()
	var closedC, closedB, closedD atomic.Int32

	entryC := &pooledJump{
		key:             "k-C",
		profileID:       "jump-C",
		chainProfileIDs: collectJumpChainProfileIDs(cfgC),
		refCount:        0,
		closeFn:         func() { closedC.Add(1) },
	}
	entryB := &pooledJump{
		key:             "k-B",
		profileID:       "jump-B",
		chainProfileIDs: collectJumpChainProfileIDs(cfgB),
		refCount:        1,
		closeFn:         func() { closedB.Add(1) },
	}
	entryD := &pooledJump{
		key:             "k-D",
		profileID:       "jump-D",
		chainProfileIDs: []string{"jump-D"},
		refCount:        0,
		closeFn:         func() { closedD.Add(1) },
	}

	app.jumpMu.Lock()
	app.jumpPool[entryC.key] = entryC
	app.jumpPool[entryB.key] = entryB
	app.jumpPool[entryD.key] = entryD
	app.jumpMu.Unlock()

	// Retiring ancestor jump-A must evict BOTH descendant jump-C (idle -> closed immediately)
	// and descendant jump-B (in-use -> retired and closed upon release), while leaving jump-D intact.
	app.retirePooledJumpsByProfile("jump-A")

	if closedC.Load() != 1 {
		t.Fatalf("expected idle multi-hop descendant jump-C to close immediately, closed=%d", closedC.Load())
	}
	if closedB.Load() != 0 {
		t.Fatalf("expected active multi-hop descendant jump-B to wait for release, closed=%d", closedB.Load())
	}
	if closedD.Load() != 0 {
		t.Fatalf("expected unrelated jump-D to stay open, closed=%d", closedD.Load())
	}
	app.jumpMu.Lock()
	if _, ok := app.jumpPool["k-C"]; ok {
		app.jumpMu.Unlock()
		t.Fatal("jump-C remained in jumpPool after ancestor jump-A retirement")
	}
	if _, ok := app.jumpPool["k-B"]; ok {
		app.jumpMu.Unlock()
		t.Fatal("jump-B remained in jumpPool after ancestor jump-A retirement")
	}
	if _, ok := app.jumpPool["k-D"]; !ok {
		app.jumpMu.Unlock()
		t.Fatal("unrelated jump-D was unexpectedly evicted")
	}
	app.jumpMu.Unlock()

	// Releasing active retired entryB closes it immediately.
	app.releasePooledJump(entryB)
	if closedB.Load() != 1 {
		t.Fatalf("expected retired jump-B to close on release, closed=%d", closedB.Load())
	}

	// Retiring "" evicts all remaining entries.
	app.retirePooledJumpsByProfile("")
	if closedD.Load() != 1 {
		t.Fatalf("expected wildcard retirement to close jump-D, closed=%d", closedD.Load())
	}
}

func TestRemoteSFTPPathRecheckedAfterApproval(t *testing.T) {
	cfg := security.DefaultPolicyConfig()
	const requested = "/tmp/link"
	for _, write := range []bool{false, true} {
		target := "/tmp/allowed.txt"
		realPath := func(p string) (string, error) {
			switch p {
			case "/tmp":
				return p, nil
			case requested:
				return target, nil
			default:
				return "", os.ErrNotExist
			}
		}
		_, canonical, err := evaluateRemoteSFTPPath(requested, write, cfg, "", realPath)
		if err != nil || canonical != target {
			t.Fatalf("write=%t canonical=%q err=%v", write, canonical, err)
		}
		key := sftpApprovalCacheKey("test-session", canonical, write)
		if key == sftpApprovalCacheKey("test-session", "/tmp/other.txt", write) ||
			key == sftpApprovalCacheKey("test-session", canonical, !write) ||
			key == sftpApprovalCacheKey("other-session", canonical, write) {
			t.Fatalf("SFTP approval scope collision for %q", key)
		}
		if err := recheckRemoteSFTPPath(requested, canonical, write, cfg, "", realPath); err != nil {
			t.Fatalf("write=%t unchanged path rejected: %v", write, err)
		}
		for _, changed := range []string{"/tmp/other.txt", "/etc/shadow"} {
			target = changed
			if err := recheckRemoteSFTPPath(requested, canonical, write, cfg, "", realPath); err == nil {
				t.Errorf("write=%t accepted path changed to %q", write, changed)
			}
		}
	}
}

func TestProxySecretBindingsAndEffectiveProxyConfig(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	app := newApp()

	saved, err := app.SaveProfile(local.Profile{
		Name:      "Proxied-Box",
		Host:      "10.10.0.1",
		Port:      22,
		User:      "ops",
		Auth:      "agent",
		ProxyType: "socks5",
		ProxyHost: "127.0.0.1",
		ProxyPort: 1080,
		ProxyUser: "alice",
	})
	if err != nil {
		t.Fatalf("SaveProfile failed: %v", err)
	}
	if saved.HasProxyPassword {
		t.Fatal("expected initial HasProxyPassword=false")
	}

	// Register a pooled jump for this profile to verify SaveProxySecret retires it.
	var jumpClosed atomic.Int32
	app.jumpMu.Lock()
	app.jumpPool["k-proxy"] = &pooledJump{
		key:             "k-proxy",
		profileID:       saved.ID,
		chainProfileIDs: []string{saved.ID},
		closeFn:         func() { jumpClosed.Add(1) },
	}
	app.jumpMu.Unlock()

	if err := app.SaveProxySecret(saved.ID, "profile-proxy-pass"); err != nil {
		t.Fatalf("SaveProxySecret failed: %v", err)
	}
	if jumpClosed.Load() != 1 {
		t.Fatalf("expected SaveProxySecret to retire pooled jump for profile, closed=%d", jumpClosed.Load())
	}
	gotSec, err := app.LoadProxySecret(saved.ID)
	if err != nil || gotSec != "profile-proxy-pass" {
		t.Fatalf("LoadProxySecret = %q, err=%v", gotSec, err)
	}

	views, err := app.Profiles()
	if err != nil || len(views) != 1 || !views[0].HasProxyPassword {
		t.Fatalf("expected Profiles() to report HasProxyPassword=true, got %+v err=%v", views, err)
	}

	// Saving unrelated edits without HasProxyPassword set must preserve HasProxyPassword=true.
	prof, _, _ := app.getCachedProfileByID(saved.ID)
	prof.Name = "Proxied-Box-Renamed"
	prof.HasProxyPassword = false
	updatedView, err := app.SaveProfile(prof)
	if err != nil || !updatedView.HasProxyPassword {
		t.Fatalf("expected SaveProfile edit to preserve HasProxyPassword=true, got %+v err=%v", updatedView, err)
	}

	// Global proxy password + inheritance vs unsaved draft custom proxy isolation.
	globalSettings := local.AppSettings{
		ProxyMode: "http",
		ProxyHost: "127.0.0.1",
		ProxyPort: 8080,
		ProxyUser: "corp",
	}
	if _, err := app.SaveSettings(globalSettings); err != nil {
		t.Fatal(err)
	}
	if err := app.SaveProxySecret("global", "global-proxy-pass"); err != nil {
		t.Fatalf("SaveProxySecret(global) failed: %v", err)
	}

	// 1. Saved profile with custom socks5 gets its own DPAPI password.
	profProxy := effectiveProxyConfig(prof, globalSettings)
	if profProxy.Type != "socks5" || profProxy.Password != "profile-proxy-pass" {
		t.Fatalf("effectiveProxyConfig(custom profile) = %+v", profProxy)
	}
	// 2. Profile inheriting global proxy gets global DPAPI password.
	inheritProf := local.Profile{ID: "other", Host: "10.10.0.2", User: "ops", Auth: "agent"}
	inherited := effectiveProxyConfig(inheritProf, globalSettings)
	if inherited.Type != "http" || inherited.Password != "global-proxy-pass" {
		t.Fatalf("effectiveProxyConfig(global inherit) = %+v", inherited)
	}

	for _, edit := range []func(*local.Profile){
		func(p *local.Profile) { p.ProxyType = "http" },
		func(p *local.Profile) { p.ProxyHost = "proxy.example" },
		func(p *local.Profile) { p.ProxyPort++ },
		func(p *local.Profile) { p.ProxyUser = "Alice" },
	} {
		changed := prof
		edit(&changed)
		if got := effectiveProxyConfig(changed, globalSettings).Password; got != "" {
			t.Fatal("draft proxy edit reused the previous password")
		}
		if _, err := app.SaveProfile(changed); err != nil {
			t.Fatal(err)
		}
		stored, _, err := app.getCachedProfileByID(changed.ID)
		if err != nil || effectiveProxyConfig(stored, globalSettings).Password != "" {
			t.Fatalf("saved proxy edit reused the previous password: %v", err)
		}
	}
	changedSettings := globalSettings
	changedSettings.ProxyHost = "other.example"
	if _, err := app.SaveSettings(changedSettings); err != nil {
		t.Fatal(err)
	}
	if effectiveProxyConfig(inheritProf, changedSettings).Password != "" {
		t.Fatal("global proxy change reused the previous password")
	}
	// 3. Unsaved draft profile (ID=="") with custom proxy MUST NOT leak global proxy password.
	unsavedCustom := local.Profile{
		Host: "10.10.0.3", User: "ops", Auth: "agent",
		ProxyType: "socks5", ProxyHost: "127.0.0.1", ProxyPort: 1081,
	}
	unsavedCfg := effectiveProxyConfig(unsavedCustom, globalSettings)
	if unsavedCfg.Password != "" {
		t.Fatalf("unsaved custom proxy leaked global password: %+v", unsavedCfg)
	}

	// DeleteProxySecret clears password and updates profile view.
	if err := app.DeleteProxySecret(saved.ID); err != nil {
		t.Fatalf("DeleteProxySecret failed: %v", err)
	}
	if sec, err := app.LoadProxySecret(saved.ID); err != nil || sec != "" {
		t.Fatalf("expected empty secret after DeleteProxySecret, got %q err=%v", sec, err)
	}
	views, err = app.Profiles()
	if err != nil || len(views) != 1 || views[0].HasProxyPassword {
		t.Fatalf("expected HasProxyPassword=false after delete, got %+v err=%v", views, err)
	}
}

func TestAppTestConnectionValidationAndLiveSSH(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	app := newApp()
	defer app.DisconnectAllSessions()

	// 1. Validation failures (must fail fast without dialing).
	invalidProfiles := []local.Profile{
		{User: "root", Port: 22, Auth: "password"},
		{Host: "127.0.0.1", Port: 22, Auth: "password"},
		{Host: "127.0.0.1", User: "root", Port: 70000, Auth: "password"},
		{Host: "127.0.0.1", User: "root", Port: -1, Auth: "password"},
		{Host: "127.0.0.1", User: "root", Port: 22, Auth: "kerberos"},
		{Host: "127.0.0.1", User: "root", Port: 22, Auth: "key"},
		{ID: "self-loop", Host: "127.0.0.1", User: "root", Port: 22, Auth: "password", JumpHostID: "self-loop"},
		{Host: "127.0.0.1", User: "root", Port: 22, Auth: "password", JumpHostID: "missing-jump-id"},
	}
	for i, p := range invalidProfiles {
		if _, err := app.TestConnection(p, "pw"); err == nil {
			t.Errorf("case %d (%+v): expected validation error, got nil", i, p)
		}
	}

	// 2. Live SSH server tests (direct, stored DPAPI secret, ProxyJump, wrong password, unpinned host key with nil ctx).
	bastion := startAppTestSSH(t)
	target := startAppTestSSH(t)
	unpinned := startAppTestSSH(t)
	pinTestKnownHosts(t, root, bastion, target)

	rtt, err := app.TestConnection(local.Profile{
		Host: "127.0.0.1",
		Port: target.addr.Port,
		User: "test",
		Auth: "password",
	}, "pw")
	if err != nil || rtt < 1 {
		t.Fatalf("direct TestConnection failed: rtt=%d err=%v", rtt, err)
	}

	// Stored DPAPI secret resolution when secret=="" and p.ID != "".
	savedTarget, err := app.SaveProfileWithSecret(local.Profile{
		Name: "Saved-Target",
		Host: "127.0.0.1",
		Port: target.addr.Port,
		User: "test",
		Auth: "password",
	}, "pw", true, false)
	if err != nil {
		t.Fatal(err)
	}
	storedProf, _, _ := app.getCachedProfileByID(savedTarget.ID)
	rtt, err = app.TestConnection(storedProf, "")
	if err != nil || rtt < 1 {
		t.Fatalf("TestConnection with stored secret failed: rtt=%d err=%v", rtt, err)
	}

	// ProxyJump test via bastion -> target.
	savedBastion, err := app.SaveProfileWithSecret(local.Profile{
		Name: "Saved-Bastion",
		Host: "127.0.0.1",
		Port: bastion.addr.Port,
		User: "test",
		Auth: "password",
	}, "pw", true, false)
	if err != nil {
		t.Fatal(err)
	}
	jumpTarget := local.Profile{
		Host:       "127.0.0.1",
		Port:       target.addr.Port,
		User:       "test",
		Auth:       "password",
		JumpHostID: savedBastion.ID,
	}
	rtt, err = app.TestConnection(jumpTarget, "pw")
	if err != nil || rtt < 1 {
		t.Fatalf("TestConnection via ProxyJump failed: rtt=%d err=%v", rtt, err)
	}
	if _, err := app.TestConnection(jumpTarget, "wrong-pw"); err == nil {
		t.Fatal("expected authentication failure through the jump")
	}
	app.jumpMu.Lock()
	pooled := len(app.jumpPool)
	app.jumpMu.Unlock()
	if pooled != 0 || bastion.handshakes.Load() != 2 {
		t.Fatalf("TestConnection jump pool entries=%d, bastion handshakes=%d", pooled, bastion.handshakes.Load())
	}

	// Wrong password fails cleanly.
	if _, err := app.TestConnection(local.Profile{
		Host: "127.0.0.1",
		Port: target.addr.Port,
		User: "test",
		Auth: "password",
	}, "wrong-pw"); err == nil {
		t.Fatal("expected error for wrong password")
	}

	// Unpinned host key with nil a.ctx returns error cleanly (must NOT panic).
	if _, err := app.TestConnection(local.Profile{
		Host: "127.0.0.1",
		Port: unpinned.addr.Port,
		User: "test",
		Auth: "password",
	}, "pw"); err == nil {
		t.Fatal("expected unpinned host key verification failure when a.ctx is nil")
	}
}

func TestSaveTranscriptAtomicAndNilBaseContextSafety(t *testing.T) {
	app := newApp() // a.ctx is intentionally nil

	// 1. baseContext() never returns nil.
	if ctx := app.baseContext(); ctx == nil {
		t.Fatal("baseContext() returned nil")
	}

	// 2. Calling FetchStats, InstallPublicKey, BrowseDirectory, DeleteRemote, DeleteRemoteBatch
	// with nil a.ctx (both missing session and closed session) must never panic.
	if _, err := app.FetchStats("missing"); err == nil {
		t.Fatal("expected error for missing FetchStats session")
	}
	if err := app.InstallPublicKey("missing", "ssh-ed25519 AAAA"); err == nil {
		t.Fatal("expected error for missing InstallPublicKey session")
	}
	if _, err := app.BrowseDirectory("missing", "."); err == nil {
		t.Fatal("expected error for missing BrowseDirectory session")
	}
	if err := app.DeleteRemote("missing", "/tmp/x"); err == nil {
		t.Fatal("expected error for missing DeleteRemote session")
	}
	if _, err := app.DeleteRemoteBatch("missing", []string{"/tmp/x"}); err == nil {
		t.Fatal("expected error for missing DeleteRemoteBatch session")
	}

	// Register a closed remote.Session to exercise the s.FetchStats(a.baseContext()) /
	// s.InstallPublicKey(a.baseContext(), ...) / s.BrowseDirectory(a.baseContext(), ...) /
	// s.DeleteContext(a.baseContext(), ...) call paths directly with a.ctx == nil.
	closedSess := &remote.Session{}
	closedSess.Close()
	app.live["closed-1"] = &liveSession{session: closedSess}
	if _, err := app.FetchStats("closed-1"); err == nil {
		t.Fatal("expected error from closed session FetchStats")
	}
	if err := app.InstallPublicKey("closed-1", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKey test@host"); err == nil {
		t.Fatal("expected error from closed session InstallPublicKey")
	}
	if _, err := app.BrowseDirectory("closed-1", "."); err == nil {
		t.Fatal("expected error from closed session BrowseDirectory")
	}
	if err := app.DeleteRemote("closed-1", "/tmp/file"); err == nil {
		t.Fatal("expected error from closed session DeleteRemote")
	}
	if _, err := app.DeleteRemoteBatch("closed-1", []string{"/tmp/file"}); err == nil {
		t.Fatal("expected error from closed session DeleteRemoteBatch")
	}

	// 3. SaveTranscript with nil a.ctx returns clean error without panicking.
	if _, err := app.SaveTranscript("demo.log", "hello"); err == nil {
		t.Fatal("expected SaveTranscript error when a.ctx is nil")
	}

	// 4. SaveTranscript writes atomically (create + overwrite) with zero leftover temp files.
	dir := t.TempDir()
	dest := filepath.Join(dir, "session.log")
	origDialog := saveTranscriptDialog
	t.Cleanup(func() { saveTranscriptDialog = origDialog })
	saveTranscriptDialog = func(_ context.Context, opts runtime.SaveDialogOptions) (string, error) {
		if opts.DefaultFilename == "" {
			t.Error("expected non-empty DefaultFilename")
		}
		return dest, nil
	}

	writtenPath, err := app.SaveTranscript("", "first transcript line\n")
	if err != nil || writtenPath != dest {
		t.Fatalf("SaveTranscript create failed: path=%q err=%v", writtenPath, err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "first transcript line\n" {
		t.Fatalf("first transcript content = %q err=%v", string(got), err)
	}

	// Overwrite atomically with new content.
	writtenPath, err = app.SaveTranscript("custom.log", "second updated content\n")
	if err != nil || writtenPath != dest {
		t.Fatalf("SaveTranscript overwrite failed: path=%q err=%v", writtenPath, err)
	}
	got, err = os.ReadFile(dest)
	if err != nil || string(got) != "second updated content\n" {
		t.Fatalf("overwritten transcript content = %q err=%v", string(got), err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "session.log" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("unexpected leftover files after atomic SaveTranscript: %v", names)
	}
}

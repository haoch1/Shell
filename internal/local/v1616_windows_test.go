package local

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
)

func TestImportDataMalformedGCMNonceAndSaltNoPanic(t *testing.T) {
	isolated(t)

	cases := []struct {
		name  string
		salt  []byte
		nonce []byte
	}{
		{"short_nonce_4b", bytes.Repeat([]byte{0x11}, 16), []byte{1, 2, 3, 4}},
		{"empty_nonce_0b", bytes.Repeat([]byte{0x11}, 16), []byte{}},
		{"long_nonce_24b", bytes.Repeat([]byte{0x11}, 16), bytes.Repeat([]byte{0x22}, 24)},
		{"short_salt_4b", []byte{1, 2, 3, 4}, bytes.Repeat([]byte{0x22}, 12)},
		{"long_salt_80b", bytes.Repeat([]byte{0x33}, 80), bytes.Repeat([]byte{0x22}, 12)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := encryptedEnvelope{
				Format:     vaultFormat,
				Version:    2,
				Salt:       base64.StdEncoding.EncodeToString(tc.salt),
				Nonce:      base64.StdEncoding.EncodeToString(tc.nonce),
				Ciphertext: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xaa}, 32)),
			}
			raw, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ImportData panicked on %s: %v", tc.name, r)
				}
			}()
			if _, err := ImportData(raw, "any-passphrase"); err == nil {
				t.Fatalf("expected error for malformed envelope %s", tc.name)
			}
		})
	}
}

func TestExportToFileAtomicAndBatchImportAtomicity(t *testing.T) {
	isolated(t)

	// Build a multi-profile dataset with jump chain, passwords, and proxy secrets.
	bastion, err := SaveProfile(Profile{
		Name:      "Bastion",
		Group:     "Prod",
		Host:      "203.0.113.1",
		Port:      22,
		User:      "ops",
		Auth:      "password",
		ProxyType: "socks5",
		ProxyHost: "127.0.0.1",
		ProxyPort: 1080,
		ProxyUser: "puser",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := RememberSecret(bastion, "bastion-pass"); err != nil {
		t.Fatal(err)
	}
	if err := SaveProxySecret(bastion.ID, "proxy-pass-1"); err != nil {
		t.Fatal(err)
	}
	if err := SaveProxySecret("global", "global-proxy-pass"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		p, err := SaveProfile(Profile{
			Name:       fmt.Sprintf("app-%02d", i),
			Group:      "Prod",
			Host:       fmt.Sprintf("10.0.1.%d", i+10),
			Port:       22,
			User:       "deploy",
			Auth:       "password",
			JumpHostID: bastion.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := RememberSecret(p, fmt.Sprintf("pw-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}

	destDir := t.TempDir()
	destPath := filepath.Join(destDir, "backup.json")
	if err := ExportToFile(destPath, true, "strong-backup-pass"); err != nil {
		t.Fatalf("ExportToFile failed: %v", err)
	}
	// Verify no leftover temp files in destination directory.
	dirEntries, err := os.ReadDir(destDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 1 || dirEntries[0].Name() != "backup.json" {
		t.Fatalf("unexpected files left in export dir: %+v", dirEntries)
	}

	// Restore into a fresh isolated store.
	isolated(t)
	sum, err := ImportFromFile(destPath, "strong-backup-pass")
	if err != nil {
		t.Fatalf("ImportFromFile failed: %v", err)
	}
	if sum.Profiles != 16 || sum.Secrets != 18 {
		t.Fatalf("unexpected import summary: %+v (want 16 profiles, 18 secrets)", sum)
	}
	profs, err := Profiles()
	if err != nil || len(profs) != 16 {
		t.Fatalf("expected 16 profiles after import, got %d err=%v", len(profs), err)
	}
	var newBastion Profile
	for _, p := range profs {
		if p.Name == "Bastion" {
			newBastion = p
			break
		}
	}
	if newBastion.ID == "" || !newBastion.HasProxyPassword {
		t.Fatalf("expected restored bastion with HasProxyPassword=true, got %+v", newBastion)
	}
	if ps, err := LoadProxySecret(newBastion.ID); err != nil || ps != "proxy-pass-1" {
		t.Fatalf("restored proxy secret = %q, err=%v", ps, err)
	}
	if gs, err := LoadProxySecret("global"); err != nil || gs != "global-proxy-pass" {
		t.Fatalf("restored global proxy secret = %q, err=%v", gs, err)
	}
	for _, p := range profs {
		if strings.HasPrefix(p.Name, "app-") {
			if p.JumpHostID != newBastion.ID {
				t.Fatalf("profile %s jumpHostID=%q, want %q", p.Name, p.JumpHostID, newBastion.ID)
			}
			sec, err := LoadSecret(p)
			want := "pw-" + strings.TrimPrefix(p.Name, "app-")
			if err != nil || sec != want {
				t.Fatalf("profile %s secret=%q want=%q err=%v", p.Name, sec, want, err)
			}
		}
	}

	// Atomicity on corrupt profiles.json: neither ImportData nor ImportParsedHosts should corrupt/overwrite it or write secrets.
	corruptDir := isolated(t)
	corruptPath := configPath(corruptDir, "profiles.json")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0700); err != nil {
		t.Fatal(err)
	}
	corruptBytes := []byte("{corrupt-json")
	if err := os.WriteFile(corruptPath, corruptBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportFromFile(destPath, "strong-backup-pass"); err == nil {
		t.Fatal("expected ImportFromFile to fail when profiles.json is corrupt")
	}
	if _, err := ImportParsedHosts([]ImportedHost{{Name: "x", Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Password: "secret"}}, ""); err == nil {
		t.Fatal("expected ImportParsedHosts to fail when profiles.json is corrupt")
	}
	if got, err := os.ReadFile(corruptPath); err != nil || !bytes.Equal(got, corruptBytes) {
		t.Fatalf("corrupt profiles.json was modified: %q err=%v", string(got), err)
	}
	if _, err := os.Stat(credentialsVaultPath(corruptDir)); !os.IsNotExist(err) {
		t.Fatalf("credentials.dpapi should not be written when batch import fails: %v", err)
	}
}

func TestWindowsImportsRollbackOnLockedDestination(t *testing.T) {
	for _, backup := range []bool{false, true} {
		name := "parsed-hosts"
		if backup {
			name = "backup"
		}
		t.Run(name, func(t *testing.T) {
			dir := isolated(t)
			original, err := SaveProfile(Profile{Name: "existing", Host: "existing.test", User: "test", Auth: "password"})
			if err != nil {
				t.Fatal(err)
			}
			if err := RememberSecret(original, "original-password"); err != nil {
				t.Fatal(err)
			}
			if _, err := SaveSettings(DefaultSettings()); err != nil {
				t.Fatal(err)
			}

			profilesPath := configPath(dir, "profiles.json")
			vaultPath := credentialsVaultPath(dir)
			settingsPath := configPath(dir, "settings.json")
			before := make(map[string][]byte)
			for _, path := range []string{profilesPath, vaultPath, settingsPath} {
				before[path], err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}

			locked := vaultPath
			if backup {
				locked = settingsPath
			}
			name, err := windows.UTF16PtrFromString(locked)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(handle)

			if backup {
				settings := DefaultSettings()
				settings.Theme = "dark"
				payload, marshalErr := json.Marshal(ExportBundle{
					Profiles: []Profile{{ID: "import-id", Host: "backup.test", User: "test", Auth: "password"}},
					Snippets: []Snippet{{Name: "imported", Command: "pwd"}},
					Settings: &settings,
					Secrets:  map[string]string{"import-id": "imported-password"},
				})
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				_, err = ImportData(payload, "")
			} else {
				_, err = ImportParsedHosts([]ImportedHost{{Host: "parsed.test", User: "test", Auth: "password", Password: "imported-password"}}, "")
			}
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Fatalf("expected locked destination to fail the import, got %v", err)
			}
			for path, want := range before {
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
					t.Errorf("import did not restore %s byte-for-byte: %v", filepath.Base(path), err)
				}
			}
			if _, err := os.Stat(configPath(dir, "snippets.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("import did not restore absence of snippets.json: %v", err)
			}
		})
	}
}

func TestBatchImportParsedHostsMultiHopAndTunnels(t *testing.T) {
	isolated(t)

	hosts := []ImportedHost{
		{Name: "hop1", Host: "203.0.113.10", Port: 22, User: "ops", Auth: "password", Password: "p1"},
		{Name: "hop2", Host: "10.0.0.2", Port: 2222, User: "ops", Auth: "password", Password: "p2"},
		{
			Name:      "target",
			Host:      "10.0.1.50",
			Port:      22,
			User:      "app",
			Auth:      "password",
			Password:  "p3",
			ProxyJump: "hop1,hop2",
			Tunnels: []TunnelRule{
				{Mode: "local", BindHost: "127.0.0.1", BindPort: 5432, TargetHost: "127.0.0.1", TargetPort: 5432},
				{Mode: "dynamic", BindHost: "127.0.0.1", BindPort: 1080},
			},
		},
	}
	saved, err := ImportParsedHosts(hosts, "Batch")
	if err != nil || len(saved) != 3 {
		t.Fatalf("ImportParsedHosts failed: len=%d err=%v", len(saved), err)
	}
	if saved[1].JumpHostID != saved[0].ID {
		t.Fatalf("expected hop2 -> hop1 (%s), got %q", saved[0].ID, saved[1].JumpHostID)
	}
	if saved[2].JumpHostID != saved[1].ID {
		t.Fatalf("expected target -> hop2 (%s), got %q", saved[1].ID, saved[2].JumpHostID)
	}
	if len(saved[2].Tunnels) != 2 || saved[2].Tunnels[0].ID == "" || saved[2].Tunnels[1].Mode != "dynamic" {
		t.Fatalf("expected 2 normalized tunnels preserved on target, got %+v", saved[2].Tunnels)
	}
	// Reload from disk to verify persistence and DPAPI secrets.
	reloaded, ok, err := GetProfile(saved[2].ID)
	if err != nil || !ok || len(reloaded.Tunnels) != 2 || reloaded.JumpHostID != saved[1].ID {
		t.Fatalf("reloaded target mismatch: %+v ok=%v err=%v", reloaded, ok, err)
	}
	if sec, err := LoadSecret(reloaded); err != nil || sec != "p3" {
		t.Fatalf("reloaded target secret = %q err=%v", sec, err)
	}
}

func TestKnownHostsUsesKnownHostsLock(t *testing.T) {
	dir := isolated(t)

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubStr := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	khPath := securityPath(dir, "known_hosts")
	if err := os.MkdirAll(filepath.Dir(khPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(khPath, []byte("host1.example "+pubStr+"\nhost2.example "+pubStr+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	lockPath := runtimePath(dir, "known_hosts.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0700); err != nil {
		t.Fatal(err)
	}
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	handle := windows.Handle(lockFile.Fd())
	var ov windows.Overlapped
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ov); err != nil {
		t.Fatal(err)
	}
	locked := true
	unlock := func() {
		if locked {
			_ = windows.UnlockFileEx(handle, 0, 1, 0, &ov)
			locked = false
		}
	}
	defer unlock()

	// RemoveKnownHosts MUST block on runtime/known_hosts.lock.
	done := make(chan error, 1)
	go func() {
		done <- RemoveKnownHosts([]int{1})
	}()

	select {
	case err := <-done:
		t.Fatalf("RemoveKnownHosts returned while known_hosts.lock was held (err=%v); expected it to lock runtime/known_hosts.lock", err)
	case <-time.After(120 * time.Millisecond):
	}

	// Meanwhile, store.lock operations (SaveProfile) must NOT be blocked by known_hosts.lock.
	if _, err := SaveProfile(Profile{Name: "Unblocked", Host: "10.0.0.9", User: "root", Auth: "agent"}); err != nil {
		t.Fatalf("SaveProfile failed while known_hosts.lock was held: %v", err)
	}

	// Releasing known_hosts.lock allows RemoveKnownHosts to proceed and complete.
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RemoveKnownHosts failed after unlock: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RemoveKnownHosts did not complete after known_hosts.lock was released")
	}

	entries, err := ListKnownHosts()
	if err != nil || len(entries) != 1 || entries[0].Hosts[0] != "host2.example" {
		t.Fatalf("unexpected known_hosts after remove: %+v err=%v", entries, err)
	}

	// Verify ClearKnownHosts also coordinates on runtime/known_hosts.lock.
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ov); err != nil {
		t.Fatal(err)
	}
	locked = true
	clearDone := make(chan error, 1)
	go func() {
		clearDone <- ClearKnownHosts()
	}()
	select {
	case err := <-clearDone:
		t.Fatalf("ClearKnownHosts returned while known_hosts.lock was held (err=%v)", err)
	case <-time.After(120 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-clearDone:
		if err != nil {
			t.Fatalf("ClearKnownHosts failed after unlock: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ClearKnownHosts did not complete after unlock")
	}
	entries, err = ListKnownHosts()
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected empty known_hosts after ClearKnownHosts, got %+v err=%v", entries, err)
	}
}

func TestGenerateKeyNTFSACLProtectedUserAndSystemOnly(t *testing.T) {
	isolated(t)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)

	info, err := GenerateKey("id_ed25519_acl", "ed25519", "", "acl@shell")
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}

	sd, err := windows.GetNamedSecurityInfo(info.Path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo failed: %v", err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("sd.Control failed: %v", err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("expected protected DACL (SE_DACL_PROTECTED) on %s, got control=0x%x", info.Path, ctrl)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("sd.DACL failed: dacl=%v err=%v", dacl, err)
	}

	tokUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	userSID := tokUser.User.Sid
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}

	wantCount := uint16(2)
	if userSID.Equals(systemSID) {
		wantCount = 1
	}
	if dacl.AceCount != wantCount {
		t.Fatalf("expected %d ACEs on private key, got %d", wantCount, dacl.AceCount)
	}

	const fileAllAccess windows.ACCESS_MASK = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
	seenUser := false
	seenSystem := false
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatalf("GetAce(%d) failed: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("ACE %d unexpected type %d", i, ace.Header.AceType)
		}
		if ace.Mask != fileAllAccess && ace.Mask != windows.GENERIC_ALL {
			t.Fatalf("ACE %d unexpected access mask 0x%x", i, ace.Mask)
		}
		aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		switch {
		case aceSID.Equals(userSID):
			seenUser = true
		case aceSID.Equals(systemSID):
			seenSystem = true
		default:
			t.Fatalf("unexpected SID %s granted access to private key", aceSID.String())
		}
	}
	if !seenUser || (!userSID.Equals(systemSID) && !seenSystem) {
		t.Fatalf("missing expected ACEs: seenUser=%v seenSystem=%v", seenUser, seenSystem)
	}

	// Current user must still be able to read and parse the private key cleanly.
	raw, err := os.ReadFile(info.Path)
	if err != nil {
		t.Fatalf("failed to read generated private key: %v", err)
	}
	if _, err := ssh.ParsePrivateKey(raw); err != nil {
		t.Fatalf("failed to parse generated private key: %v", err)
	}
}

func TestListLocalKeysStripsUTF8BOM(t *testing.T) {
	isolated(t)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)

	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Plain private key with UTF-8 BOM and NO .pub file.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	wantFP := ssh.FingerprintSHA256(sshPub)

	plainBlock, err := ssh.MarshalPrivateKey(priv, "bom-plain")
	if err != nil {
		t.Fatal(err)
	}
	plainBOM := append([]byte{0xEF, 0xBB, 0xBF}, pem.EncodeToMemory(plainBlock)...)
	if err := os.WriteFile(filepath.Join(sshDir, "id_bom_plain"), plainBOM, 0600); err != nil {
		t.Fatal(err)
	}

	// Encrypted private key with UTF-8 BOM and NO .pub file.
	encBlock, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "bom-enc", []byte("secret-pass"))
	if err != nil {
		t.Fatal(err)
	}
	encBOM := append([]byte{0xEF, 0xBB, 0xBF}, pem.EncodeToMemory(encBlock)...)
	if err := os.WriteFile(filepath.Join(sshDir, "id_bom_enc"), encBOM, 0600); err != nil {
		t.Fatal(err)
	}

	keys, err := ListLocalKeys()
	if err != nil {
		t.Fatalf("ListLocalKeys failed: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %+v", keys)
	}
	byName := make(map[string]LocalKeyInfo, len(keys))
	for _, k := range keys {
		byName[k.Name] = k
	}
	plainInfo := byName["id_bom_plain"]
	if !plainInfo.HasPublic || plainInfo.KeyType != sshPub.Type() || plainInfo.Fingerprint != wantFP || plainInfo.Encrypted {
		t.Fatalf("BOM plain key failed to parse: %+v (want fp=%s)", plainInfo, wantFP)
	}
	encInfo := byName["id_bom_enc"]
	if !encInfo.Encrypted {
		t.Fatalf("BOM encrypted key should be flagged Encrypted=true: %+v", encInfo)
	}
}

func TestSSHConfigMatchIncludeAndForwards(t *testing.T) {
	isolated(t)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)

	// Setup ~/.ssh/extra/home_included.conf to test ~/.ssh fallback Include.
	sshExtraDir := filepath.Join(home, ".ssh", "extra")
	if err := os.MkdirAll(sshExtraDir, 0700); err != nil {
		t.Fatal(err)
	}
	homeInc := `
Host home-box
  HostName 198.51.100.42
  User homeuser
  DynamicForward 1088
`
	if err := os.WriteFile(filepath.Join(sshExtraDir, "home.conf"), []byte(homeInc), 0600); err != nil {
		t.Fatal(err)
	}

	// Setup config in a separate directory with relative conf.d/*, Match blocks, recursion cycle, and depth chain.
	cfgDir := t.TempDir()
	confD := filepath.Join(cfgDir, "conf.d")
	if err := os.MkdirAll(confD, 0700); err != nil {
		t.Fatal(err)
	}

	// Included file ending with a Match block (must not leak into parent!).
	incA := `
Host prod-api
  HostName 10.10.0.10
  LocalForward 5432 127.0.0.1:5432
  LocalForward *:8080 internal.web:80
  RemoteForward 9000 localhost:3000
  DynamicForward [::1]:1080
  LocalForward /tmp/a.sock /tmp/b.sock

Match exec "true"
  User leaked-from-included-match
  Port 9999
  LocalForward 9999 127.0.0.1:9999
`
	if err := os.WriteFile(filepath.Join(confD, "01-prod.conf"), []byte(incA), 0600); err != nil {
		t.Fatal(err)
	}

	// Cyclic include: cycle-a -> cycle-b -> cycle-a
	if err := os.WriteFile(filepath.Join(confD, "cycle-a.conf"), []byte("Include cycle-b.conf\nHost cycle-host\n  HostName 10.20.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confD, "cycle-b.conf"), []byte("Include cycle-a.conf\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Deep nested include chain beyond depth 5 (depth 6 host must be ignored).
	for d := 1; d <= 6; d++ {
		var body strings.Builder
		if d < 6 {
			fmt.Fprintf(&body, "Include depth-%d.conf\n", d+1)
		}
		fmt.Fprintf(&body, "Host depth-%d\n  HostName 10.30.0.%d\n", d, d)
		if err := os.WriteFile(filepath.Join(cfgDir, fmt.Sprintf("depth-%d.conf", d)), []byte(body.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}

	mainCfg := `
# Match at top of file MUST NOT leak into globalDefaults!
Match host forbidden
  User leaked-top-match
  Port 7777
  LocalForward 7777 127.0.0.1:7777

Host *
  User globaluser
  ServerAliveInterval 60

Include conf.d/*.conf
Include extra/*.conf
Include depth-1.conf

Match all
  User leaked-mid-match
  HostName leaked.invalid

Host prod-*
  User prodops
  RemoteForward 0.0.0.0:9001 127.0.0.1:3001

Host clean-host
  HostName 10.10.0.20
`
	cfgPath := filepath.Join(cfgDir, "config")
	if err := os.WriteFile(cfgPath, []byte(mainCfg), 0600); err != nil {
		t.Fatal(err)
	}

	hosts, err := ParseSSHConfig(cfgPath)
	if err != nil {
		t.Fatalf("ParseSSHConfig failed: %v", err)
	}
	byAlias := make(map[string]SSHConfigHost, len(hosts))
	for _, h := range hosts {
		byAlias[h.Alias] = h
	}

	// Verify Match isolation on clean-host.
	clean, ok := byAlias["clean-host"]
	if !ok {
		t.Fatalf("missing clean-host in %+v", hosts)
	}
	if clean.User != "globaluser" || clean.Port != 22 || clean.HostName != "10.10.0.20" || len(clean.Tunnels) != 0 {
		t.Fatalf("Match leaked into clean-host: %+v", clean)
	}

	// The earlier catch-all sets User. Forwards accumulate in source order.
	prod, ok := byAlias["prod-api"]
	if !ok {
		t.Fatalf("missing prod-api from relative Include")
	}
	if prod.User != "globaluser" || prod.Port != 22 || prod.KeepAliveSec != 60 {
		t.Fatalf("unexpected prod-api fields: %+v", prod)
	}
	if len(prod.Tunnels) != 5 {
		t.Fatalf("expected 5 tunnels on prod-api, got %d: %+v", len(prod.Tunnels), prod.Tunnels)
	}
	wantTunnels := []TunnelRule{
		{Mode: "local", BindHost: "127.0.0.1", BindPort: 5432, TargetHost: "127.0.0.1", TargetPort: 5432},
		{Mode: "local", BindHost: "0.0.0.0", BindPort: 8080, TargetHost: "internal.web", TargetPort: 80},
		{Mode: "remote", BindHost: "127.0.0.1", BindPort: 9000, TargetHost: "localhost", TargetPort: 3000},
		{Mode: "dynamic", BindHost: "::1", BindPort: 1080},
		{Mode: "remote", BindHost: "0.0.0.0", BindPort: 9001, TargetHost: "127.0.0.1", TargetPort: 3001},
	}
	for i, wt := range wantTunnels {
		got := prod.Tunnels[i]
		if got.Mode != wt.Mode || got.BindHost != wt.BindHost || got.BindPort != wt.BindPort || got.TargetHost != wt.TargetHost || got.TargetPort != wt.TargetPort {
			t.Fatalf("tunnel[%d] = %+v, want %+v", i, got, wt)
		}
	}

	// Verify ~/.ssh fallback Include worked.
	homeBox, ok := byAlias["home-box"]
	if !ok || homeBox.User != "globaluser" || len(homeBox.Tunnels) != 1 || homeBox.Tunnels[0].Mode != "dynamic" || homeBox.Tunnels[0].BindPort != 1088 {
		t.Fatalf("expected home-box from ~/.ssh fallback Include, got %+v ok=%v", homeBox, ok)
	}

	// Verify cyclic include parsed safely and depth cap stopped at depth 5 (depth-5 included, depth-6 excluded).
	if _, ok := byAlias["cycle-host"]; !ok {
		t.Fatal("expected cycle-host from cyclic Include")
	}
	if _, ok := byAlias["depth-5"]; !ok {
		t.Fatal("expected depth-5 within max depth 5")
	}
	if _, ok := byAlias["depth-6"]; ok {
		t.Fatal("depth-6 should have been excluded by max include depth cap")
	}

	// Verify ParseImportFiles + ImportParsedHosts preserves Tunnels end-to-end.
	preview, err := ParseImportFiles([]string{cfgPath})
	if err != nil {
		t.Fatalf("ParseImportFiles failed: %v", err)
	}
	var prodImported []ImportedHost
	for _, h := range preview.Hosts {
		if h.Name == "prod-api" {
			prodImported = append(prodImported, h)
		}
	}
	if len(prodImported) != 1 || len(prodImported[0].Tunnels) != 5 {
		t.Fatalf("ParseImportFiles lost prod-api tunnels: %+v", prodImported)
	}
	saved, err := ImportParsedHosts(prodImported, "SSH-Import")
	if err != nil || len(saved) != 1 || len(saved[0].Tunnels) != 5 {
		t.Fatalf("ImportParsedHosts failed to preserve tunnels: %+v err=%v", saved, err)
	}
	for _, tr := range saved[0].Tunnels {
		if tr.ID == "" || tr.Name == "" {
			t.Fatalf("expected normalized tunnel ID/Name, got %+v", tr)
		}
	}
}

func TestSSHConfigFirstMatchInExpandedSourceOrder(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	if err := os.WriteFile(cfg, []byte(`
Host *.prod !blocked.prod
  User first
  LocalForward 8001 localhost:80
  Include prod.conf
  Port 2203
  LocalForward 8003 localhost:80
Host web.prod blocked.prod
  HostName fallback.example
  User later
  Port 2300
  LocalForward 8004 localhost:80
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "prod.conf"), []byte(`
  Port 2202
  LocalForward 8002 localhost:80
Host web.prod blocked.prod
  HostName included.example
Host outside
  User never
`), 0600); err != nil {
		t.Fatal(err)
	}
	hosts, err := ParseSSHConfig(cfg)
	if err != nil || len(hosts) != 2 {
		t.Fatalf("ParseSSHConfig = %+v, %v", hosts, err)
	}
	web, blocked := hosts[0], hosts[1]
	if web.Alias != "web.prod" || web.User != "first" || web.Port != 2202 || web.HostName != "included.example" {
		t.Fatalf("unexpected first values: %+v", web)
	}
	if blocked.Alias != "blocked.prod" || blocked.User != "later" || blocked.Port != 2300 || blocked.HostName != "fallback.example" {
		t.Fatalf("conditional Include leaked: %+v", blocked)
	}
	ports := []int{8001, 8002, 8003, 8004}
	if len(web.Tunnels) != len(ports) {
		t.Fatalf("unexpected forwards: %+v", web.Tunnels)
	}
	for i, port := range ports {
		if web.Tunnels[i].BindPort != port {
			t.Fatalf("forwards out of order: %+v", web.Tunnels)
		}
	}
}

func TestProxySecretTargetBinding(t *testing.T) {
	isolated(t)
	target := ProxyTargetFingerprint(" SOCKS5 ", " Proxy.Example ", 1080, " Alice ")
	if target != ProxyTargetFingerprint("socks5", "proxy.example", 1080, "Alice") {
		t.Fatal("equivalent proxy targets did not normalize")
	}
	if err := SaveProxySecret("legacy", "unbound"); err != nil {
		t.Fatal(err)
	}
	if value, err := LoadProxySecret("legacy"); err != nil || value != "unbound" {
		t.Fatalf("legacy password could not be read: %v", err)
	}
	if value, err := LoadProxySecretForTarget("legacy", target); err != nil || value != "" {
		t.Fatalf("legacy password became eligible for a proxy target: %v", err)
	}
	if err := SaveProxySecretForTarget("global", target, "bound"); err != nil {
		t.Fatal(err)
	}
	if value, err := LoadProxySecretForTarget("", target); err != nil || value != "bound" {
		t.Fatalf("matching target could not load its password: %v", err)
	}
	for _, changed := range []string{
		ProxyTargetFingerprint("http", "proxy.example", 1080, "Alice"),
		ProxyTargetFingerprint("socks5", "other.example", 1080, "Alice"),
		ProxyTargetFingerprint("socks5", "proxy.example", 1081, "Alice"),
		ProxyTargetFingerprint("socks5", "proxy.example", 1080, "alice"),
	} {
		if value, err := LoadProxySecretForTarget("global", changed); err != nil || value != "" {
			t.Fatalf("changed target got a password: %v", err)
		}
	}
}

func TestCtrlCCopyOnSelectionAndProxySecretsRoundTrip(t *testing.T) {
	dir := isolated(t)

	// 1. CtrlCCopyOnSelection defaults to false and persists changes.
	st, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if st.CtrlCCopyOnSelection {
		t.Fatal("expected default CtrlCCopyOnSelection=false")
	}
	st.CtrlCCopyOnSelection = true
	savedSt, err := SaveSettings(st)
	if err != nil || !savedSt.CtrlCCopyOnSelection {
		t.Fatalf("SaveSettings CtrlCCopyOnSelection=true failed: %+v err=%v", savedSt, err)
	}
	reloadedSt, err := LoadSettings()
	if err != nil || !reloadedSt.CtrlCCopyOnSelection {
		t.Fatalf("LoadSettings did not persist CtrlCCopyOnSelection=true: %+v err=%v", reloadedSt, err)
	}

	// 2. Per-profile proxy secret round-trip + HasProxyPassword sync + no plaintext on disk.
	p, err := SaveProfile(Profile{
		Name:      "Proxied",
		Host:      "10.0.0.5",
		Port:      22,
		User:      "ops",
		Auth:      "agent",
		ProxyType: "socks5",
		ProxyHost: "127.0.0.1",
		ProxyPort: 1080,
		ProxyUser: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.HasProxyPassword {
		t.Fatal("expected new profile HasProxyPassword=false")
	}

	const proxySecret = "super-secret-socks5-pw"
	if err := SaveProxySecret(p.ID, proxySecret); err != nil {
		t.Fatalf("SaveProxySecret failed: %v", err)
	}
	if got, err := LoadProxySecret(p.ID); err != nil || got != proxySecret {
		t.Fatalf("LoadProxySecret = %q, err=%v", got, err)
	}
	if has, err := HasProxySecret(p.ID); err != nil || !has {
		t.Fatalf("HasProxySecret = %v, err=%v", has, err)
	}
	reloaded, ok, err := GetProfile(p.ID)
	if err != nil || !ok || !reloaded.HasProxyPassword {
		t.Fatalf("expected HasProxyPassword=true after SaveProxySecret, got %+v ok=%v err=%v", reloaded, ok, err)
	}

	// Verify plaintext proxy password NEVER appears in profiles.json or credentials.dpapi.
	for _, path := range []string{configPath(dir, "profiles.json"), credentialsVaultPath(dir)} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(proxySecret)) {
			t.Fatalf("plaintext proxy secret leaked in %s", path)
		}
	}

	// DuplicateProfile must not mark HasProxyPassword=true.
	clone, err := DuplicateProfile(p.ID)
	if err != nil || clone.HasProxyPassword {
		t.Fatalf("DuplicateProfile should clear HasProxyPassword: %+v err=%v", clone, err)
	}

	// DeleteProxySecret removes secret and clears HasProxyPassword.
	if err := DeleteProxySecret(p.ID); err != nil {
		t.Fatalf("DeleteProxySecret failed: %v", err)
	}
	if got, err := LoadProxySecret(p.ID); err != nil || got != "" {
		t.Fatalf("expected empty secret after DeleteProxySecret, got %q err=%v", got, err)
	}
	reloaded, _, err = GetProfile(p.ID)
	if err != nil || reloaded.HasProxyPassword {
		t.Fatalf("expected HasProxyPassword=false after DeleteProxySecret, got %+v err=%v", reloaded, err)
	}

	// Re-save proxy secret and verify switching ProxyType to direct cleans it up.
	if err := SaveProxySecret(p.ID, proxySecret); err != nil {
		t.Fatal(err)
	}
	reloaded.ProxyType = "direct"
	if _, err := SaveProfile(reloaded); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadProxySecret(p.ID); err != nil || got != "" {
		t.Fatalf("expected proxy secret removed when switching to direct proxy, got %q err=%v", got, err)
	}

	// 3. Global proxy secret ("" and "global" both map to "proxy:global").
	const globalSecret = "global-http-proxy-pw"
	if err := SaveProxySecret("", globalSecret); err != nil {
		t.Fatalf("SaveProxySecret('') failed: %v", err)
	}
	if got, err := LoadProxySecret("global"); err != nil || got != globalSecret {
		t.Fatalf("LoadProxySecret('global') = %q, err=%v", got, err)
	}
	if got, err := LoadProxySecret(""); err != nil || got != globalSecret {
		t.Fatalf("LoadProxySecret('') = %q, err=%v", got, err)
	}
	if err := DeleteProxySecret("global"); err != nil {
		t.Fatalf("DeleteProxySecret('global') failed: %v", err)
	}
	if got, err := LoadProxySecret(""); err != nil || got != "" {
		t.Fatalf("expected empty global proxy secret after delete, got %q err=%v", got, err)
	}

	// 4. DeleteProfile cleans up proxy secret too.
	p2, err := SaveProfile(Profile{
		Name:      "Proxied2",
		Host:      "10.0.0.6",
		Port:      22,
		User:      "ops",
		Auth:      "agent",
		ProxyType: "http",
		ProxyHost: "127.0.0.1",
		ProxyPort: 8080,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveProxySecret(p2.ID, "delete-me-pw"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteProfile(p2.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadProxySecret(p2.ID); err != nil || got != "" {
		t.Fatalf("expected proxy secret removed on DeleteProfile, got %q err=%v", got, err)
	}
}

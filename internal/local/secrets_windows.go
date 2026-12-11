package local

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const credentialVaultLimit = 2 << 20

func dpapi(input []byte, protect bool) ([]byte, error) {
	if len(input) == 0 {
		return nil, errors.New("加密设置为空")
	}
	source := windows.DataBlob{Size: uint32(len(input)), Data: &input[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&source, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&source, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, errors.New("Windows 无法使用当前账户加密或解密凭据")
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data))))
	buffer := unsafe.Slice(out.Data, out.Size)
	defer clear(buffer)
	return append([]byte(nil), buffer...), nil
}

func writeProtected(path string, value any) error {
	sealed, err := marshalProtected(value)
	if err != nil {
		return err
	}
	return writeAtomic(path, sealed)
}

func marshalProtected(value any) ([]byte, error) {
	plain, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	return dpapi(plain, true)
}

func readProtectedLimited(path string, limit int64, value any) error {
	sealed, err := readLimited(path, limit)
	if err != nil {
		return err
	}
	return decodeProtected(sealed, value)
}

func decodeProtected(sealed []byte, value any) error {
	plain, err := dpapi(sealed, false)
	if err != nil {
		return err
	}
	defer clear(plain)
	if json.Unmarshal(plain, value) != nil {
		return errors.New("加密设置格式无效")
	}
	return nil
}

// authIdentity captures only the peer & authentication target fields that bind a stored credential.
// Renaming, re-grouping, changing tags, color, notes, or tunnels does NOT invalidate the credential.
type authIdentity struct {
	ID      string `json:"id"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	Auth    string `json:"auth"`
	KeyPath string `json:"keyPath"`
}

func identityKey(p Profile) authIdentity {
	return authIdentity{
		ID:      p.ID,
		Host:    p.Host,
		Port:    p.Port,
		User:    p.User,
		Auth:    p.Auth,
		KeyPath: p.KeyPath,
	}
}

type credential struct {
	For         authIdentity `json:"for"`
	Secret      string       `json:"secret"`
	ProxyTarget string       `json:"proxyTarget,omitempty"`
}

type credentialVault struct {
	Items map[string]credential `json:"items"`
}

func credentialsVaultPath(dir string) string {
	return securityPath(dir, "credentials.dpapi")
}

func readCredentialVault(dir string) (map[string]credential, error) {
	var vault credentialVault
	err := readProtectedLimited(credentialsVaultPath(dir), credentialVaultLimit, &vault)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]credential{}, nil
	}
	if err != nil {
		return nil, err
	}
	if vault.Items == nil {
		return map[string]credential{}, nil
	}
	return vault.Items, nil
}

func writeCredentialVault(dir string, items map[string]credential) error {
	p := credentialsVaultPath(dir)
	if len(items) == 0 {
		err := os.Remove(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return writeProtected(p, credentialVault{Items: items})
}

func removeSecrets(dir string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	items, err := readCredentialVault(dir)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	changed := false
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := items[id]; ok {
			delete(items, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return writeCredentialVault(dir, items)
}

func removeSecret(dir, id string) error {
	if id == "" {
		return nil
	}
	return removeSecrets(dir, []string{id})
}

func ForgetSecret(id string) error {
	return withStore(func(dir string) error { return removeSecret(dir, id) })
}

// ForgetProfileSecret clears only credentials still bound to the edited profile.
func ForgetProfileSecret(p Profile) error {
	return withStore(func(dir string) error {
		match, err := matchesStored(dir, p)
		if err != nil {
			return err
		}
		if !match {
			return errors.New("连接资料已变化，请重新打开后再修改凭据")
		}
		return removeSecret(dir, p.ID)
	})
}

// HasSecret reports whether a profile currently has a saved credential in the consolidated vault.
func HasSecret(id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	var saved bool
	err := withStoreRead(func(dir string) error {
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		item, ok := items[id]
		saved = ok && item.Secret != ""
		return nil
	})
	return saved, err
}

// SecretFlagsForProfile checks both host and proxy secret presence under a single shared store lock.
func SecretFlagsForProfile(p Profile) (hasSecret bool, hasProxySecret bool, err error) {
	if p.ID == "" {
		return false, false, nil
	}
	needProxy := p.ProxyType == "socks5" || p.ProxyType == "http"
	err = withStoreRead(func(dir string) error {
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		if item, ok := items[p.ID]; ok && item.Secret != "" {
			hasSecret = true
		}
		if needProxy {
			if item, ok := items[proxySecretKey(p.ID)]; ok && item.Secret != "" {
				hasProxySecret = true
			}
		}
		return nil
	})
	return hasSecret, hasProxySecret, err
}

// SecretIDs checks which profile IDs currently have saved DPAPI credentials under a single lock.
func SecretIDs(ids []string) (map[string]bool, error) {
	result := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	err := withStoreRead(func(dir string) error {
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if id == "" {
				continue
			}
			if item, ok := items[id]; ok && item.Secret != "" {
				result[id] = true
			}
		}
		return nil
	})
	return result, err
}

func matchesStored(dir string, p Profile) (bool, error) {
	list, err := readProfiles(dir)
	if err != nil {
		return false, err
	}
	for _, item := range list {
		if item.ID == p.ID {
			return identityKey(item) == identityKey(p), nil
		}
	}
	return false, nil
}

func RememberSecret(p Profile, secret string) error {
	if p.ID == "" || (p.Auth != "password" && p.Auth != "key") || secret == "" || len(secret) > 8192 {
		return errors.New("所选连接无法保存此凭据")
	}
	return withStore(func(dir string) error {
		match, err := matchesStored(dir, p)
		if err != nil {
			return err
		}
		if !match {
			return errors.New("连接资料已变化，本次凭据未保存")
		}
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		items[p.ID] = credential{For: identityKey(p), Secret: secret}
		return writeCredentialVault(dir, items)
	})
}

func LoadSecret(p Profile) (string, error) {
	var secret string
	err := withStoreRead(func(dir string) error {
		match, err := matchesStored(dir, p)
		if err != nil || !match {
			return err
		}
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		if item, ok := items[p.ID]; ok && item.For == identityKey(p) {
			secret = item.Secret
		}
		return nil
	})
	return secret, err
}

func proxySecretKey(profileID string) string {
	id := strings.TrimSpace(profileID)
	if id == "" || strings.EqualFold(id, "global") {
		return "proxy:global"
	}
	return "proxy:" + id
}

// SaveProxySecret encrypts and stores a proxy password in credentials.dpapi under "proxy:<profileID>"
// (or "proxy:global" when profileID is "" or "global"). Passing an empty secret deletes the entry.
func SaveProxySecret(profileID, secret string) error {
	return saveProxySecret(profileID, secret, "", true)
}

// ProxyTargetFingerprint normalizes the fields that identify a proxy's authentication target.
func ProxyTargetFingerprint(kind, host string, port int, user string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	host = strings.TrimSpace(host)
	if (kind != "socks5" && kind != "http") || host == "" || port < 1 || port > 65535 {
		return ""
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
	} else {
		host = strings.ToLower(host)
	}
	data, _ := json.Marshal(struct {
		Type string `json:"type"`
		Host string `json:"host"`
		Port int    `json:"port"`
		User string `json:"user"`
	}{kind, host, port, strings.TrimSpace(user)})
	return string(data)
}

// SaveProxySecretForTarget stores a password for an explicitly identified proxy target.
func SaveProxySecretForTarget(profileID, target, secret string) error {
	if target == "" && secret != "" {
		return errors.New("请先配置有效的代理服务器")
	}
	return saveProxySecret(profileID, secret, target, false)
}

func saveProxySecret(profileID, secret, target string, useSavedTarget bool) error {
	if secret == "" {
		return DeleteProxySecret(profileID)
	}
	if len(secret) > 8192 {
		return errors.New("代理密码过长")
	}
	id := strings.TrimSpace(profileID)
	key := proxySecretKey(id)
	return withStore(func(dir string) error {
		var list []Profile
		var err error
		if key != "proxy:global" {
			list, err = readProfiles(dir)
			if err != nil {
				return err
			}
		}
		if useSavedTarget {
			if key == "proxy:global" {
				settings := DefaultSettings()
				if err := readSettings(dir, &settings); err != nil {
					return err
				}
				target = ProxyTargetFingerprint(settings.ProxyMode, settings.ProxyHost, settings.ProxyPort, settings.ProxyUser)
			} else {
				for _, p := range list {
					if p.ID == id {
						target = ProxyTargetFingerprint(p.ProxyType, p.ProxyHost, p.ProxyPort, p.ProxyUser)
						break
					}
				}
			}
		}
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		items[key] = credential{For: authIdentity{ID: key}, Secret: secret, ProxyTarget: target}
		if err := writeCredentialVault(dir, items); err != nil {
			return err
		}
		for i := range list {
			if list[i].ID == id && target != "" && !list[i].HasProxyPassword {
				list[i].HasProxyPassword = true
				return writeProfiles(dir, list)
			}
		}
		return nil
	})
}

// LoadProxySecret decrypts a stored proxy password from credentials.dpapi for profileID
// (or global proxy when profileID is "" or "global"). Returns ("", nil) if not found.
func LoadProxySecret(profileID string) (string, error) {
	return loadProxySecret(profileID, "", false)
}

// LoadProxySecretForTarget returns only a password bound to the supplied target.
// Legacy unbound passwords remain available through LoadProxySecret.
func LoadProxySecretForTarget(profileID, target string) (string, error) {
	if target == "" {
		return "", nil
	}
	return loadProxySecret(profileID, target, true)
}

func loadProxySecret(profileID, target string, requireTarget bool) (string, error) {
	key := proxySecretKey(profileID)
	var secret string
	err := withStoreRead(func(dir string) error {
		items, err := readCredentialVault(dir)
		if err != nil {
			return err
		}
		if item, ok := items[key]; ok && (!requireTarget || item.ProxyTarget == target) {
			secret = item.Secret
		}
		return nil
	})
	return secret, err
}

// DeleteProxySecret removes a stored proxy password from credentials.dpapi for profileID
// (or global proxy when profileID is "" or "global").
func DeleteProxySecret(profileID string) error {
	id := strings.TrimSpace(profileID)
	key := proxySecretKey(id)
	return withStore(func(dir string) error {
		if err := removeSecret(dir, key); err != nil {
			return err
		}
		if key != "proxy:global" {
			if list, err := readProfiles(dir); err == nil {
				for i := range list {
					if list[i].ID == id && list[i].HasProxyPassword {
						list[i].HasProxyPassword = false
						return writeProfiles(dir, list)
					}
				}
			}
		}
		return nil
	})
}

// HasProxySecret reports whether a proxy password is stored in credentials.dpapi for profileID
// (or global proxy when profileID is "" or "global").
func HasProxySecret(profileID string) (bool, error) {
	return HasSecret(proxySecretKey(profileID))
}

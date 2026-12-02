package local

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"golang.org/x/crypto/scrypt"
)

type ExportBundle struct {
	Version      int               `json:"version"`
	Profiles     []Profile         `json:"profiles"`
	Snippets     []Snippet         `json:"snippets"`
	Settings     *AppSettings      `json:"settings,omitempty"`
	Secrets      map[string]string `json:"secrets,omitempty"`
	ProxyTargets map[string]string `json:"proxyTargets,omitempty"`
}

type encryptedEnvelope struct {
	Format     string `json:"format"`
	Version    int    `json:"version"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

const vaultFormat = "shell-vault-aes256gcm-scrypt"

func deriveVaultKey(passphrase string, salt []byte) ([]byte, error) {
	return scrypt.Key([]byte(passphrase), salt, 32768, 8, 1, 32)
}

// ExportData serializes profiles, snippets, and settings.
// When passphrase is non-empty, output is encrypted with AES-256-GCM + scrypt and can optionally include DPAPI secrets.
func ExportData(includeSecrets bool, passphrase string) ([]byte, error) {
	if includeSecrets && passphrase == "" {
		return nil, errors.New("包含凭据的导出必须设置备份加密口令")
	}
	var profiles []Profile
	var snippets []Snippet
	settings := DefaultSettings()
	var secrets map[string]string
	proxyTargets := make(map[string]string)
	if err := withStore(func(dir string) error {
		var err error
		profiles, err = readProfiles(dir)
		if err != nil {
			return err
		}
		snippets, err = readSnippets(dir)
		if err != nil {
			return err
		}
		if err := readSettings(dir, &settings); err != nil {
			return err
		}
		if includeSecrets {
			vault, err := readCredentialVault(dir)
			if err != nil {
				return err
			}
			secrets = make(map[string]string)
			for _, p := range profiles {
				if item, ok := vault[p.ID]; ok && item.For == identityKey(p) && item.Secret != "" {
					secrets[p.ID] = item.Secret
				}
				pk := proxySecretKey(p.ID)
				if item, ok := vault[pk]; ok && item.Secret != "" {
					secrets[pk] = item.Secret
					if item.ProxyTarget != "" {
						proxyTargets[pk] = item.ProxyTarget
					}
				}
			}
			gk := proxySecretKey("global")
			if item, ok := vault[gk]; ok && item.Secret != "" {
				secrets[gk] = item.Secret
				if item.ProxyTarget != "" {
					proxyTargets[gk] = item.ProxyTarget
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	bundle := ExportBundle{
		Version:      2,
		Profiles:     profiles,
		Snippets:     snippets,
		Settings:     &settings,
		Secrets:      secrets,
		ProxyTargets: proxyTargets,
	}
	plain, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, err
	}
	if passphrase == "" {
		return plain, nil
	}
	defer clear(plain)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key, err := deriveVaultKey(passphrase, salt)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte(vaultFormat))
	env := encryptedEnvelope{
		Format:     vaultFormat,
		Version:    2,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(sealed),
	}
	return json.MarshalIndent(env, "", "  ")
}

// ImportSummary reports counts imported from a backup file.
type ImportSummary struct {
	Profiles int `json:"profiles"`
	Snippets int `json:"snippets"`
	Secrets  int `json:"secrets"`
}

// ImportData merges profiles, snippets, optional settings, and optional encrypted secrets from a backup payload.
func ImportData(raw []byte, passphrase string) (ImportSummary, error) {
	if len(raw) == 0 || len(raw) > 8<<20 {
		return ImportSummary{}, errors.New("备份文件为空或超过 8 MiB")
	}
	var env encryptedEnvelope
	if json.Unmarshal(raw, &env) == nil && env.Format == vaultFormat {
		if passphrase == "" {
			return ImportSummary{}, errors.New("此备份已加密，请输入备份口令")
		}
		salt, err := base64.StdEncoding.DecodeString(env.Salt)
		if err != nil {
			return ImportSummary{}, errors.New("备份文件损坏（无效盐值）")
		}
		if len(salt) < 8 || len(salt) > 64 {
			return ImportSummary{}, fmt.Errorf("备份文件损坏（无效盐值长度：%d）", len(salt))
		}
		nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
		if err != nil {
			return ImportSummary{}, errors.New("备份文件损坏（无效随机值）")
		}
		ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
		if err != nil {
			return ImportSummary{}, errors.New("备份文件损坏（无效密文）")
		}
		key, err := deriveVaultKey(passphrase, salt)
		if err != nil {
			return ImportSummary{}, err
		}
		defer clear(key)
		block, err := aes.NewCipher(key)
		if err != nil {
			return ImportSummary{}, err
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return ImportSummary{}, err
		}
		if len(nonce) != gcm.NonceSize() {
			return ImportSummary{}, fmt.Errorf("备份文件损坏（无效随机值长度：期望 %d，实际 %d）", gcm.NonceSize(), len(nonce))
		}
		plain, err := gcm.Open(nil, nonce, ct, []byte(vaultFormat))
		if err != nil {
			return ImportSummary{}, errors.New("解密失败，请检查备份口令是否正确")
		}
		defer clear(plain)
		raw = plain
	}

	var bundle ExportBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return ImportSummary{}, fmt.Errorf("备份文件格式无效：%w", err)
	}
	var summary ImportSummary
	err := withStore(func(dir string) error {
		var replacements []storeReplacement
		hasGlobalProxySecret := bundle.Secrets != nil && bundle.Secrets[proxySecretKey("global")] != ""
		if len(bundle.Profiles) > 0 || hasGlobalProxySecret {
			list, err := readProfiles(dir)
			if err != nil {
				return err
			}
			var vault map[string]credential
			vaultLoaded := false
			vaultDirty := false
			loadVault := func() error {
				if vaultLoaded {
					return nil
				}
				var err error
				vault, err = readCredentialVault(dir)
				if err != nil {
					return err
				}
				vaultLoaded = true
				return nil
			}

			type pendingJump struct {
				listIdx    int
				origJumpID string
			}
			oldToNewID := make(map[string]string, len(bundle.Profiles))
			var pendingJumps []pendingJump
			profilesDirty := false

			for _, p := range bundle.Profiles {
				oldID := p.ID
				origJumpID := p.JumpHostID
				p.ID = ""
				p.JumpHostID = ""
				p.HasProxyPassword = false
				norm, err := normalize(p)
				if err != nil {
					continue
				}
				id, err := newID()
				if err != nil {
					return err
				}
				norm.ID = id
				listIdx := len(list)
				list = append(list, norm)
				profilesDirty = true
				if oldID != "" {
					oldToNewID[oldID] = norm.ID
				}
				if origJumpID != "" {
					pendingJumps = append(pendingJumps, pendingJump{listIdx: listIdx, origJumpID: origJumpID})
				}
				summary.Profiles++

				if bundle.Secrets != nil && oldID != "" {
					if sec := bundle.Secrets[oldID]; sec != "" && (norm.Auth == "password" || norm.Auth == "key") && len(sec) <= 8192 {
						if err := loadVault(); err != nil {
							return err
						}
						vault[norm.ID] = credential{For: identityKey(norm), Secret: sec}
						vaultDirty = true
						summary.Secrets++
					}
					if psec := bundle.Secrets[proxySecretKey(oldID)]; psec != "" && len(psec) <= 8192 {
						if err := loadVault(); err != nil {
							return err
						}
						pk := proxySecretKey(norm.ID)
						target := bundle.ProxyTargets[proxySecretKey(oldID)]
						vault[pk] = credential{For: authIdentity{ID: pk}, Secret: psec, ProxyTarget: target}
						vaultDirty = true
						summary.Secrets++
						list[listIdx].HasProxyPassword = target != "" && target == ProxyTargetFingerprint(norm.ProxyType, norm.ProxyHost, norm.ProxyPort, norm.ProxyUser)
					}
				}
			}

			// Restore JumpHostID references among imported profiles in memory before a single atomic write.
			for _, pj := range pendingJumps {
				if mapped, ok := oldToNewID[pj.origJumpID]; ok && mapped != list[pj.listIdx].ID {
					list[pj.listIdx].JumpHostID = mapped
				}
			}

			if hasGlobalProxySecret {
				gk := proxySecretKey("global")
				if gsec := bundle.Secrets[gk]; gsec != "" && len(gsec) <= 8192 {
					if err := loadVault(); err != nil {
						return err
					}
					vault[gk] = credential{For: authIdentity{ID: gk}, Secret: gsec, ProxyTarget: bundle.ProxyTargets[gk]}
					vaultDirty = true
					summary.Secrets++
				}
			}

			if profilesDirty {
				data, err := marshalProfiles(list)
				if err != nil {
					return err
				}
				replacements = append(replacements, storeReplacement{configPath(dir, "profiles.json"), data})
			}
			if vaultDirty {
				data, err := marshalProtected(credentialVault{Items: vault})
				if err != nil {
					return err
				}
				replacements = append(replacements, storeReplacement{credentialsVaultPath(dir), data})
			}
		}

		if len(bundle.Snippets) > 0 {
			snips, err := readStoredSnippets(dir)
			if errors.Is(err, os.ErrNotExist) {
				snips = defaultSnippets()
			} else if err != nil {
				return err
			}
			snipsDirty := false
			for _, s := range bundle.Snippets {
				s.ID = ""
				ns, err := normalizeSnippet(s)
				if err != nil {
					continue
				}
				id, err := newID()
				if err != nil {
					return err
				}
				ns.ID = id
				snips = append(snips, ns)
				snipsDirty = true
				summary.Snippets++
			}
			if snipsDirty {
				data, err := marshalSnippets(snips)
				if err != nil {
					return err
				}
				replacements = append(replacements, storeReplacement{configPath(dir, "snippets.json"), data})
			}
		}

		if bundle.Settings != nil {
			data, err := json.MarshalIndent(normalizeSettings(*bundle.Settings), "", "  ")
			if err != nil {
				return err
			}
			replacements = append(replacements, storeReplacement{configPath(dir, "settings.json"), data})
		}
		return commitStoreReplacements(replacements)
	})
	if err != nil {
		return ImportSummary{}, err
	}
	return summary, nil
}

// ExportToFile writes exported backup data atomically to disk.
func ExportToFile(destPath string, includeSecrets bool, passphrase string) error {
	data, err := ExportData(includeSecrets, passphrase)
	if err != nil {
		return err
	}
	defer clear(data)
	return writeAtomic(destPath, data)
}

// ImportFromFile reads and imports a backup file from disk.
func ImportFromFile(srcPath string, passphrase string) (ImportSummary, error) {
	data, err := readLimited(srcPath, 8<<20)
	if err != nil {
		return ImportSummary{}, err
	}
	return ImportData(data, passphrase)
}

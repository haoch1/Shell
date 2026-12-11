package security

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

// AuditEntry records a single Agent or MCP tool invocation for compliance & traceability.
type AuditEntry struct {
	ID            string       `json:"id"`
	Timestamp     int64        `json:"timestamp"`
	Source        string       `json:"source"`     // "mcp", "http", "builtin-ai"
	ClientName    string       `json:"clientName"` // e.g. "Antigravity", "Claude Code", "Shell AI"
	Host          string       `json:"host"`
	SessionID     string       `json:"sessionId,omitempty"`
	Tool          string       `json:"tool"`
	Summary       string       `json:"summary"`
	Risk          string       `json:"risk"`     // "safe", "caution", "danger"
	Decision      string       `json:"decision"` // "auto-allow", "user-allow", "session-allow", "user-deny", "policy-deny"
	RedactedCount int          `json:"redactedCount"`
	DurationMs    int64        `json:"durationMs"`
	Phases        *AuditPhases `json:"phases,omitempty"`
	OK            bool         `json:"ok"`
	Error         string       `json:"error,omitempty"`
}

// Nil marks a phase that was never entered. Zero means a measured phase below one millisecond.
type AuditPhases struct {
	SessionMs  *int64 `json:"sessionMs,omitempty"`
	ApprovalMs *int64 `json:"approvalMs,omitempty"`
	RemoteMs   *int64 `json:"remoteMs,omitempty"`
}

const (
	maxAuditBytes   = 4 << 20
	maxAuditEntries = 1500
)

var (
	auditMu         sync.Mutex
	ensuredAuditDir string
)

func auditFilePath() (string, error) {
	auditMu.Lock()
	defer auditMu.Unlock()
	return auditFilePathLocked(true)
}

func auditFilePathLocked(ensureDir bool) (string, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "Shell", "logs")
	if ensureDir && ensuredAuditDir != dir {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		ensuredAuditDir = dir
	}
	return filepath.Join(dir, "audit.jsonl"), nil
}

func newAuditID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// AppendAudit appends one redacted audit entry to %LOCALAPPDATA%\Shell\logs\audit.jsonl.
func AppendAudit(e AuditEntry) error {
	if e.ID == "" {
		e.ID = newAuditID()
	}
	if e.Timestamp == 0 {
		e.Timestamp = time.Now().Unix()
	}
	// Always scrub secrets from audit summary & error before persisting to disk.
	redCfg := DefaultRedactionConfig()
	e.Summary = Redact(e.Summary, redCfg).Text
	if e.Error != "" {
		e.Error = Redact(e.Error, redCfg).Text
	}
	if len(e.Summary) > 512 {
		n := 512
		for n > 0 && !utf8.RuneStart(e.Summary[n]) {
			n--
		}
		e.Summary = e.Summary[:n] + "…"
	}

	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	auditMu.Lock()
	defer auditMu.Unlock()

	p, err := auditFilePathLocked(true)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if errors.Is(err, os.ErrNotExist) {
		ensuredAuditDir = ""
		if p, err = auditFilePathLocked(true); err == nil {
			f, err = os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		}
	}
	if err != nil {
		return err
	}
	_, wErr := f.Write(line)
	var fileSize int64
	if wErr == nil {
		if info, statErr := f.Stat(); statErr == nil {
			fileSize = info.Size()
		}
	}
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	if cErr != nil {
		return cErr
	}

	// Compact if file grew past limit
	if fileSize > maxAuditBytes {
		compactAuditLocked(p)
	}
	return nil
}

func compactAuditLocked(p string) {
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(lines) <= maxAuditEntries {
		return
	}
	kept := lines[len(lines)-maxAuditEntries:]
	out := append(bytes.Join(kept, []byte("\n")), '\n')
	tmp, err := os.CreateTemp(filepath.Dir(p), ".audit-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(out)
	if wErr == nil {
		wErr = tmp.Sync()
	}
	cErr := tmp.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpName)
		return
	}
	if replaceAuditFile(tmpName, p) != nil {
		_ = os.Remove(tmpName)
	}
}

// ListAudit returns up to `limit` most recent audit entries (newest first).
func ListAudit(limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > maxAuditEntries {
		limit = 200
	}
	auditMu.Lock()
	defer auditMu.Unlock()

	p, err := auditFilePathLocked(false)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return []AuditEntry{}, nil
	}
	if err != nil {
		return nil, err
	}

	// Scan lines backward so we only JSON-unmarshal at most `limit` newest entries.
	all := make([]AuditEntry, 0, min(limit, 64))
	end := len(data)
	for end > 0 && len(all) < limit {
		idx := bytes.LastIndexByte(data[:end], '\n')
		raw := bytes.TrimSpace(data[idx+1 : end])
		if len(raw) > 0 {
			var e AuditEntry
			if json.Unmarshal(raw, &e) == nil {
				all = append(all, e)
			}
		}
		if idx < 0 {
			break
		}
		end = idx
	}
	return all, nil
}

// ClearAudit empties the local audit log file.
func ClearAudit() error {
	auditMu.Lock()
	defer auditMu.Unlock()
	p, err := auditFilePathLocked(false)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

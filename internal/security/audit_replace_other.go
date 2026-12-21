//go:build !windows

package security

import (
	"os"
	"path/filepath"
)

func writeAuditAtomic(dest string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".audit-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(data)
	if wErr == nil {
		wErr = tmp.Sync()
	}
	cErr := tmp.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpName)
		if wErr != nil {
			return wErr
		}
		return cErr
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

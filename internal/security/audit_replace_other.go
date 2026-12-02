//go:build !windows

package security

import "os"

func replaceAuditFile(tmpName, dest string) error {
	return os.Rename(tmpName, dest)
}

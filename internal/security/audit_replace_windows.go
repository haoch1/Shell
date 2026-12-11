//go:build windows

package security

import "github.com/haoch1/Shell/internal/winfs"

func replaceAuditFile(tmpName, dest string) error {
	return winfs.ReplaceFile(tmpName, dest)
}

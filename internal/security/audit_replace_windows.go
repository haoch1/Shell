//go:build windows

package security

import "github.com/haoch1/Shell/internal/winfs"

func writeAuditAtomic(dest string, data []byte) error {
	return winfs.WriteAtomic(dest, data)
}

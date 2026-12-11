// Package winfs holds small shared Windows filesystem and named-pipe security
// primitives used across local, remote, security, agentbridge, and main packages.
package winfs

import "strings"

// IsReservedName reports whether name is a Windows reserved DOS device name
// (CON, PRN, AUX, NUL, COM1-9, LPT1-9), ignoring any extension after the first dot.
func IsReservedName(name string) bool {
	base := strings.TrimSpace(name)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

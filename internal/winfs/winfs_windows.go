//go:build windows

package winfs

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// MoveFileAtomic moves from to to using Win32 MoveFileEx with WRITE_THROUGH
// and bounded linear retry on transient sharing/antivirus access conflicts.
func MoveFileAtomic(from, to string, overwrite bool, attempts int, baseDelay time.Duration) error {
	if attempts <= 0 {
		attempts = 1
	}
	oldPtr, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	newPtr, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	flags := uint32(windows.MOVEFILE_WRITE_THROUGH)
	if overwrite {
		flags |= windows.MOVEFILE_REPLACE_EXISTING
	}
	var moveErr error
	for attempt := 0; attempt < attempts; attempt++ {
		moveErr = windows.MoveFileEx(oldPtr, newPtr, flags)
		if moveErr == nil {
			return nil
		}
		if !errors.Is(moveErr, windows.ERROR_ACCESS_DENIED) && !errors.Is(moveErr, windows.ERROR_SHARING_VIOLATION) {
			return moveErr
		}
		if attempt+1 < attempts && baseDelay > 0 {
			time.Sleep(baseDelay * time.Duration(attempt+1))
		}
	}
	return moveErr
}

// ReplaceFile atomically moves from onto to, overwriting to if present.
func ReplaceFile(from, to string) error {
	return MoveFileAtomic(from, to, true, 6, 10*time.Millisecond)
}

// ReplaceFileMode atomically moves from onto to, optionally overwriting an existing file.
func ReplaceFileMode(from, to string, overwrite bool) error {
	return MoveFileAtomic(from, to, overwrite, 6, 10*time.Millisecond)
}

// WriteAtomic writes data to a sibling temporary file, fsyncs it, and atomically
// replaces path via MoveFileEx.
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	temp, err := os.CreateTemp(dir, ".shell-*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	_, writeErr := temp.Write(data)
	if writeErr == nil {
		writeErr = temp.Sync()
	}
	closeErr := temp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return ReplaceFile(tempName, path)
}

var (
	userSIDOnce sync.Once
	userSIDVal  *windows.SID
	userSIDStr  string
	userSIDErr  error
)

// CurrentUserSID returns the cached SID of the current process token owner.
func CurrentUserSID() (*windows.SID, error) {
	userSIDOnce.Do(func() {
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			userSIDErr = err
			return
		}
		if user == nil || user.User.Sid == nil {
			userSIDErr = errors.New("current user SID unavailable")
			return
		}
		// Copy the SID out of the TokenUser buffer so it remains valid for process lifetime.
		sid, err := user.User.Sid.Copy()
		if err != nil {
			userSIDErr = err
			return
		}
		userSIDVal = sid
		userSIDStr = sid.String()
	})
	return userSIDVal, userSIDErr
}

// CurrentUserPipeSDDL returns an SDDL granting full access only to the current
// Windows user while explicitly denying network logon clients.
func CurrentUserPipeSDDL() (string, error) {
	if _, err := CurrentUserSID(); err != nil {
		return "", err
	}
	return "O:" + userSIDStr + "D:P(D;;GA;;;NU)(A;;GA;;;" + userSIDStr + ")", nil
}

//go:build windows

package security

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func replaceAuditFile(tmpName, dest string) error {
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		err = os.Rename(tmpName, dest)
		if err == nil {
			return nil
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		time.Sleep(time.Duration(10*(attempt+1)) * time.Millisecond)
	}
	return err
}

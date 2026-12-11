// Package local stores the current Windows user's connection profiles and AI preferences.
package local

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/haoch1/Shell/internal/winfs"
	"golang.org/x/sys/windows"
)

var (
	settingsLock    sync.RWMutex
	ensuredStoreDir atomic.Pointer[string]
)

func ensureStoreDirs(dir string) error {
	if p := ensuredStoreDir.Load(); p != nil && *p == dir {
		return nil
	}
	for _, sub := range []string{
		dir,
		filepath.Join(dir, "config"),
		filepath.Join(dir, "security"),
		filepath.Join(dir, "runtime"),
	} {
		if err := os.MkdirAll(sub, 0700); err != nil {
			return err
		}
	}
	d := dir
	ensuredStoreDir.Store(&d)
	return nil
}

func withStore(op func(string) error) error {
	return withStoreMode(true, op)
}

func withStoreRead(op func(string) error) error {
	return withStoreMode(false, op)
}

func withStoreMode(exclusive bool, op func(string) error) error {
	if exclusive {
		settingsLock.Lock()
		defer settingsLock.Unlock()
	} else {
		settingsLock.RLock()
		defer settingsLock.RUnlock()
	}

	dir, err := DataDir()
	if err != nil {
		return err
	}
	if err := ensureStoreDirs(dir); err != nil {
		return err
	}
	lockPath := runtimePath(dir, "store.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrNotExist) {
		ensuredStoreDir.Store(nil)
		if err = ensureStoreDirs(dir); err == nil {
			f, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		}
	}
	if err != nil {
		return err
	}
	defer f.Close()
	handle := windows.Handle(f.Fd())
	var offset windows.Overlapped
	var flags uint32
	if exclusive {
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	if err := windows.LockFileEx(handle, flags, 0, 1, 0, &offset); err != nil {
		return err
	}
	defer windows.UnlockFileEx(handle, 0, 1, 0, &offset)
	return op(dir)
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBounded(f, limit)
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("设置文件过大")
	}
	return data, nil
}

func writeAtomic(path string, data []byte) error {
	return winfs.WriteAtomic(path, data)
}

type storeReplacement struct {
	path string
	data []byte
}

// commitStoreReplacements publishes fully serialized payloads under the store lock.
func commitStoreReplacements(replacements []storeReplacement) error {
	type snapshot struct {
		data   []byte
		exists bool
	}
	previous := make([]snapshot, len(replacements))
	for i, replacement := range replacements {
		data, err := os.ReadFile(replacement.path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取导入前的 %s：%w", filepath.Base(replacement.path), err)
		}
		previous[i] = snapshot{data: data, exists: err == nil}
	}
	for i, replacement := range replacements {
		if err := writeAtomic(replacement.path, replacement.data); err != nil {
			failure := fmt.Errorf("导入 %s：%w", filepath.Base(replacement.path), err)
			for j := i - 1; j >= 0; j-- {
				path := replacements[j].path
				var restoreErr error
				if previous[j].exists {
					restoreErr = writeAtomic(path, previous[j].data)
				} else {
					restoreErr = os.Remove(path)
					if errors.Is(restoreErr, os.ErrNotExist) {
						restoreErr = nil
					}
				}
				if restoreErr != nil {
					failure = errors.Join(failure, fmt.Errorf("恢复 %s：%w", filepath.Base(path), restoreErr))
				}
			}
			return failure
		}
	}
	return nil
}

// SetProfilesGroup updates Group atomically for all matching profile IDs under a single store lock.
func SetProfilesGroup(ids []string, group string) error {
	group = strings.TrimSpace(group)
	if utf8.RuneCountInString(group) > 128 {
		return errors.New("分组名称最多 128 字符")
	}
	if strings.IndexFunc(group, unicode.IsControl) >= 0 {
		return errors.New("连接资料中不能包含控制字符")
	}
	if len(ids) == 0 {
		return nil
	}
	target := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			target[id] = true
		}
	}
	if len(target) == 0 {
		return nil
	}
	return withStore(func(dir string) error {
		list, err := readProfiles(dir)
		if err != nil {
			return err
		}
		changed := false
		for i := range list {
			if target[list[i].ID] && list[i].Group != group {
				list[i].Group = group
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return writeProfiles(dir, list)
	})
}

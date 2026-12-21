package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/haoch1/Shell/internal/local"
	"golang.org/x/sys/windows"
)

var (
	cleanAutoStartRegistry = local.CleanAllRegistryResidue
	launchDataCleanup      = launchDetachedDataCleanup
)

func runUninstallCLI() int {
	regErr := cleanAutoStartRegistry()
	dataDir, dirErr := local.DataDir()
	var rmErr error
	if dirErr == nil && dataDir != "" {
		rmErr = os.RemoveAll(dataDir)
	}
	if err := errors.Join(regErr, dirErr, rmErr); err != nil {
		fmt.Fprintf(os.Stderr, "清理失败：%v\n", err)
		return 1
	}
	fmt.Printf("已清除开机自启注册表项并删除本地数据目录：%s\n现在可直接删除 Shell.exe 完成无残留卸载。\n", dataDir)
	return 0
}

func runCleanupDataCLI(args []string) int {
	flags, err := parseCLIFlags(args, map[string]bool{"cleanup-data": true}, map[string]bool{"pid": true, "dir": true})
	if err != nil || flags["cleanup-data"] != "true" {
		return 2
	}
	rawDir := strings.TrimSpace(flags["dir"])
	if rawDir == "" {
		return 2
	}
	pid := 0
	if rawPID := flags["pid"]; rawPID != "" {
		if pid, err = strconv.Atoi(rawPID); err != nil {
			return 2
		}
	}
	expectedDir, err := local.DataDir()
	if err != nil || expectedDir == "" {
		return 1
	}
	targetDir, err := filepath.Abs(rawDir)
	if err != nil {
		return 3
	}
	targetDir = filepath.Clean(targetDir)
	if fi, lErr := os.Lstat(targetDir); lErr == nil && fi.Mode()&os.ModeSymlink != 0 {
		fmt.Fprintln(os.Stderr, "拒绝清理符号链接目录")
		return 3
	}
	if !sameFilePath(targetDir, expectedDir) {
		fmt.Fprintln(os.Stderr, "拒绝清理非 Shell 本地数据目录")
		return 3
	}

	waitForProcessExit(pid, 12*time.Second)
	for attempt := range 24 {
		if os.RemoveAll(targetDir) == nil {
			if _, statErr := os.Stat(targetDir); os.IsNotExist(statErr) {
				return 0
			}
		}
		if attempt < 23 {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if _, statErr := os.Stat(targetDir); os.IsNotExist(statErr) {
		return 0
	}
	return 1
}

func launchDetachedDataCleanup(parentPID int, dataDir string) error {
	exePath, err := resolveCurrentExecutable()
	if err != nil || exePath == "" {
		return err
	}
	cmd := exec.Command(exePath, "--cleanup-data", "--pid", strconv.Itoa(parentPID), "--dir", dataDir)
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS | windows.CREATE_NO_WINDOW,
	}
	return cmd.Start()
}

func cleanupRuntimeLeftovers() {
	dataDir, err := local.DataDir()
	if err != nil || dataDir == "" {
		return
	}
	for _, sub := range []string{"config", "security", "runtime"} {
		subDir := filepath.Join(dataDir, sub)
		entries, err := os.ReadDir(subDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if (strings.HasPrefix(name, ".shell-") && strings.HasSuffix(name, ".tmp")) ||
				(sub == "security" && strings.HasPrefix(name, ".known_hosts-")) {
				_ = os.Remove(filepath.Join(subDir, name))
			}
		}
	}
	runtimeDir := filepath.Join(dataDir, "runtime")
	for _, name := range []string{"bridge.json", "store.lock", "known_hosts.lock"} {
		_ = os.Remove(filepath.Join(runtimeDir, name))
	}
}

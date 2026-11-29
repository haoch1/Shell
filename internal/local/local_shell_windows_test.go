package local

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestRunLocalShellCommandArgsAndExecution(t *testing.T) {
	// Verify per-shell argument builders.
	_, pwshArgs, isCmd := buildLocalShellExecArgs("pwsh.exe", "pwsh", []string{"-NoLogo"}, "Get-Date")
	if isCmd || len(pwshArgs) != 5 || pwshArgs[0] != "-NoLogo" || pwshArgs[3] != "-Command" || !strings.Contains(pwshArgs[4], "UTF8") || !strings.Contains(pwshArgs[4], "Get-Date") {
		t.Fatalf("unexpected pwsh exec args: %v isCmd=%v", pwshArgs, isCmd)
	}
	_, cmdArgs, isCmd := buildLocalShellExecArgs("cmd.exe", "cmd", nil, "echo hi")
	if !isCmd || !slices.Equal(cmdArgs, []string{"/d", "/s", "/c", "echo hi"}) {
		t.Fatalf("unexpected cmd exec args: %v isCmd=%v", cmdArgs, isCmd)
	}
	_, bashArgs, isCmd := buildLocalShellExecArgs("bash.exe", "git-bash", []string{"--login", "-i"}, "uname -a")
	if isCmd || !slices.Equal(bashArgs, []string{"-lc", "uname -a"}) {
		t.Fatalf("unexpected bash exec args: %v", bashArgs)
	}
	_, wslArgs, isCmd := buildLocalShellExecArgs("wsl.exe", "wsl:Ubuntu", []string{"-d", "Ubuntu", "--cd", "~"}, "ls -la")
	if isCmd || !slices.Equal(wslArgs, []string{"-d", "Ubuntu", "--", "sh", "-lc", "ls -la"}) {
		t.Fatalf("unexpected wsl exec args: %v", wslArgs)
	}

	// Execute real hidden cmd.exe command including quoted args & exit code propagation.
	stdout, stderr, code, _, err := RunLocalShellCommand(context.Background(), "cmd.exe", "cmd", nil, t.TempDir(), `echo "HELLO_LOCAL_SHELL" && echo ERR_LINE 1>&2`)
	if err != nil || code != 0 || !strings.Contains(stdout, "HELLO_LOCAL_SHELL") || !strings.Contains(stderr, "ERR_LINE") {
		t.Fatalf("RunLocalShellCommand failed: stdout=%q stderr=%q code=%d err=%v", stdout, stderr, code, err)
	}
	_, _, code, _, err = RunLocalShellCommand(context.Background(), "cmd.exe", "cmd", nil, "", "exit /b 7")
	if err != nil || code != 7 {
		t.Fatalf("expected non-zero exit code 7 without transport error, got code=%d err=%v", code, err)
	}
}

package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/windows"
)

func agentPipeEndpoint() string {
	endpoint := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	if !strings.HasPrefix(strings.ToLower(endpoint), `\\.\pipe\`) {
		endpoint = `\\.\pipe\openssh-ssh-agent`
	}
	return endpoint
}

func dialAgentPipeEndpoint(ctx context.Context, endpoint string) (io.ReadWriteCloser, error) {
	dial, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pipe, err := winio.DialPipeContext(dial, endpoint)
	if err != nil {
		return nil, fmt.Errorf("无法访问 Windows ssh-agent，请检查代理服务或改用私钥：%w", err)
	}
	return pipe, nil
}

func dialAgentPipe(ctx context.Context) (io.ReadWriteCloser, error) {
	return dialAgentPipeEndpoint(ctx, agentPipeEndpoint())
}

func agentMethod(ctx context.Context) (ssh.AuthMethod, func(), error) {
	pipe, err := dialAgentPipe(ctx)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { pipe.Close() })
	return ssh.PublicKeysCallback(agent.NewClient(pipe).Signers), func() {
		stop()
		pipe.Close()
	}, nil
}

// forwardWindowsAgentPipe registers an `auth-agent@openssh.com` handler on client that dials
// a fresh Windows named pipe for each forwarded agent channel and relays raw bytes bidirectionally.
// This avoids holding an idle long-lived pipe and survives ssh-agent / 1Password / KeePassXC restarts.
func forwardWindowsAgentPipe(ctx context.Context, client *ssh.Client, endpoint string) (func(), error) {
	channels := client.HandleChannelOpen("auth-agent@openssh.com")
	if channels == nil {
		return nil, errors.New("SSH Agent 转发处理器已注册")
	}

	if ctx == nil {
		ctx = context.Background()
	}
	fwdCtx, cancel := context.WithCancel(ctx)

	var (
		mu      sync.Mutex
		closed  bool
		closers = make(map[io.Closer]struct{})
		once    sync.Once
	)
	track := func(c io.Closer) bool {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			_ = c.Close()
			return false
		}
		closers[c] = struct{}{}
		return true
	}
	untrack := func(c io.Closer) {
		mu.Lock()
		delete(closers, c)
		mu.Unlock()
	}
	cleanup := func() {
		once.Do(func() {
			cancel()
			mu.Lock()
			closed = true
			for c := range closers {
				_ = c.Close()
			}
			clear(closers)
			mu.Unlock()
		})
	}

	go func() {
		for {
			select {
			case <-fwdCtx.Done():
				return
			case newChan, ok := <-channels:
				if !ok {
					return
				}
				go func(nc ssh.NewChannel) {
					if fwdCtx.Err() != nil {
						_ = nc.Reject(ssh.Prohibited, "agent forwarding closed")
						return
					}
					pipe, err := dialAgentPipeEndpoint(fwdCtx, endpoint)
					if err != nil {
						_ = nc.Reject(ssh.ConnectionFailed, "local ssh-agent unavailable")
						return
					}
					ch, reqs, err := nc.Accept()
					if err != nil {
						_ = pipe.Close()
						return
					}
					go ssh.DiscardRequests(reqs)

					if !track(pipe) || !track(ch) {
						untrack(pipe)
						untrack(ch)
						_ = pipe.Close()
						_ = ch.Close()
						return
					}
					defer func() {
						untrack(pipe)
						untrack(ch)
						_ = pipe.Close()
						_ = ch.Close()
					}()

					var wg sync.WaitGroup
					wg.Add(2)
					go func() {
						defer wg.Done()
						_, _ = io.Copy(pipe, ch)
						_ = pipe.Close()
					}()
					go func() {
						defer wg.Done()
						_, _ = io.Copy(ch, pipe)
						_ = ch.CloseWrite()
					}()
					wg.Wait()
				}(newChan)
			}
		}
	}()

	return cleanup, nil
}

func setupAgentForwarding(ctx context.Context, client *ssh.Client, pty *ssh.Session) (func(), error) {
	endpoint := agentPipeEndpoint()
	// Verify local agent pipe reachability immediately without retaining an idle pipe handle.
	probe, err := dialAgentPipeEndpoint(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	_ = probe.Close()

	cleanup, err := forwardWindowsAgentPipe(ctx, client, endpoint)
	if err != nil {
		return nil, err
	}
	if err := agent.RequestAgentForwarding(pty); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

func lockPins(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(f.Fd())
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	var state windows.Overlapped
	var retryTimer *time.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	for {
		err = windows.LockFileEx(handle, flags, 0, 1, 0, &state)
		if err == nil {
			return func() {
				windows.UnlockFileEx(handle, 0, 1, 0, &state)
				f.Close()
			}, nil
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			f.Close()
			return nil, err
		}
		if retryTimer == nil {
			retryTimer = time.NewTimer(40 * time.Millisecond)
		} else {
			retryTimer.Reset(40 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-retryTimer.C:
		}
	}
}

// publishDownload moves temp to dest without overwriting an existing file.
func publishDownload(temp, dest string) error {
	return publishDownloadMode(temp, dest, false)
}

func publishDownloadMode(temp, dest string, overwrite bool) error {
	oldName, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	newName, err := windows.UTF16PtrFromString(dest)
	if err != nil {
		return err
	}
	flags := uint32(windows.MOVEFILE_WRITE_THROUGH)
	if overwrite {
		flags |= windows.MOVEFILE_REPLACE_EXISTING
	}
	for attempt := 0; attempt < 6; attempt++ {
		err = windows.MoveFileEx(oldName, newName, flags)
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

func replaceFileAtomic(temp, dest string) error {
	return publishDownloadMode(temp, dest, true)
}

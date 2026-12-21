package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/remote"
	"github.com/haoch1/Shell/internal/winfs"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

var (
	modUpdaterOle32   = windows.NewLazySystemDLL("ole32.dll")
	procCoInitEx      = modUpdaterOle32.NewProc("CoInitializeEx")
	procCoUninit      = modUpdaterOle32.NewProc("CoUninitialize")
	procShellExecuteW = modShell32.NewProc("ShellExecuteW")
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	seErrAccessDenied       = 5
	githubRepoOwner         = "haoch1"
	githubRepoName          = "Shell"
	releaseAssetName        = "Shell-Windows-x64.exe"
	checksumAssetName       = "SHA256SUMS.txt"
	maxUpdateBytes          = 128 << 20
)

// UpdateInfo describes the latest available GitHub Release relative to the running binary.
type UpdateInfo struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	HasUpdate      bool   `json:"hasUpdate"`
	ReleaseURL     string `json:"releaseUrl"`
	Notes          string `json:"notes"`
	PublishedAt    string `json:"publishedAt"`
	AssetName      string `json:"assetName"`
	AssetSize      int64  `json:"assetSize"`
	DownloadURL    string `json:"downloadUrl"`
	ChecksumsURL   string `json:"checksumsUrl"`
}

// UpdateProgress is streamed via Wails event "update:progress" during in-app updates.
type UpdateProgress struct {
	Phase      string `json:"phase"`
	Downloaded int64  `json:"downloaded"`
	Total      int64  `json:"total"`
	Percent    int    `json:"percent"`
	Message    string `json:"message"`
}

// parseCLIFlags parses simple --flag / --key val / --key=val arguments without pulling stdlib flag.
func parseCLIFlags(args []string, boolFlags, valFlags map[string]bool) (map[string]string, error) {
	out := make(map[string]string, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
			return nil, fmt.Errorf("unexpected arg %q", arg)
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		name, val, hasEq := strings.Cut(trimmed, "=")
		if boolFlags[name] {
			if hasEq {
				if _, err := strconv.ParseBool(val); err != nil {
					return nil, err
				}
				out[name] = val
			} else {
				out[name] = "true"
			}
		} else if valFlags[name] {
			if !hasEq {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("missing value for -%s", name)
				}
				i++
				val = args[i]
			}
			out[name] = val
		} else {
			return nil, fmt.Errorf("unknown flag -%s", name)
		}
	}
	return out, nil
}

func resolveCurrentExecutable() (string, error) {
	exePath, err := os.Executable()
	if err != nil || exePath == "" {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		return resolved, nil
	}
	return exePath, nil
}

func resolveSettingsProxy(st local.AppSettings) *url.URL {
	switch mode := strings.ToLower(strings.TrimSpace(st.ProxyMode)); mode {
	case "socks5", "http":
		if st.ProxyHost != "" && st.ProxyPort > 0 {
			u := &url.URL{Scheme: mode, Host: net.JoinHostPort(st.ProxyHost, strconv.Itoa(st.ProxyPort))}
			if st.ProxyUser != "" {
				u.User = url.User(st.ProxyUser)
			}
			return u
		}
	}
	return nil
}

func resolveSystemProxyURL(sp remote.SystemProxyInfo, host string) *url.URL {
	if !sp.Enabled || sp.ShouldBypass(host) {
		return nil
	}
	scheme := strings.ToLower(strings.TrimSpace(sp.Protocol))
	if scheme == "" {
		scheme = "http"
	}
	u := &url.URL{Scheme: scheme, Host: net.JoinHostPort(sp.Host, strconv.Itoa(sp.Port))}
	if sp.User != "" || sp.Password != "" {
		u.User = url.UserPassword(sp.User, sp.Password)
	}
	return u
}

var (
	updaterProxyCacheMu   sync.Mutex
	updaterProxyCacheAt   time.Time
	updaterProxyCacheDir  string
	updaterSettingsProxy  *url.URL
	updaterSysProxyCached remote.SystemProxyInfo
)

func invalidateUpdaterProxyCache() {
	updaterProxyCacheMu.Lock()
	updaterProxyCacheAt, updaterProxyCacheDir, updaterSettingsProxy = time.Time{}, "", nil
	updaterSysProxyCached = remote.SystemProxyInfo{}
	updaterProxyCacheMu.Unlock()
}

func cachedUpdaterProxyConfig() (*url.URL, remote.SystemProxyInfo) {
	dataDir, _ := local.DataDir()
	updaterProxyCacheMu.Lock()
	if !updaterProxyCacheAt.IsZero() && updaterProxyCacheDir == dataDir && time.Since(updaterProxyCacheAt) < 3*time.Second {
		stURL, sp := updaterSettingsProxy, updaterSysProxyCached
		updaterProxyCacheMu.Unlock()
		return stURL, sp
	}
	updaterProxyCacheMu.Unlock()

	var stURL *url.URL
	if st, err := local.LoadSettings(); err == nil {
		stURL = resolveSettingsProxy(st)
	}
	var sp remote.SystemProxyInfo
	if stURL == nil {
		sp = remote.DetectSystemProxy()
	}
	updaterProxyCacheMu.Lock()
	updaterProxyCacheAt, updaterProxyCacheDir, updaterSettingsProxy, updaterSysProxyCached = time.Now(), dataDir, stURL, sp
	updaterProxyCacheMu.Unlock()
	return stURL, sp
}

func outboundHTTPProxy(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	host := req.URL.Hostname()
	if host == "" || strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1" {
		return nil, nil
	}
	if envURL, err := http.ProxyFromEnvironment(req); err == nil && envURL != nil {
		return envURL, nil
	}
	stURL, sp := cachedUpdaterProxyConfig()
	if stURL != nil {
		return stURL, nil
	}
	return resolveSystemProxyURL(sp, host), nil
}

var updaterTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = outboundHTTPProxy
	return t
}()

func newUpdaterHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout, Transport: updaterTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 6 {
				return errors.New("更新下载重定向次数过多")
			}
			if !isTrustedReleaseURL(req.URL) {
				return fmt.Errorf("拒绝跳转到非信任更新源：%s", req.URL.Hostname())
			}
			return nil
		},
	}
}

func httpGet(ctx context.Context, client *http.Client, rawURL, version, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Shell/"+version)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return client.Do(req)
}

func isTrustedReleaseURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost") {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	switch host {
	case "api.github.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return strings.HasSuffix(host, ".githubusercontent.com")
}

func compareSemver(a, b string) int {
	parse := func(v string) ([3]int, string) {
		v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
		v, _, _ = strings.Cut(v, "+")
		v, pre, _ := strings.Cut(v, "-")
		var nums [3]int
		for i, p := range strings.Split(v, ".") {
			if i >= 3 {
				break
			}
			nums[i], _ = strconv.Atoi(p)
		}
		return nums, pre
	}
	an, ap := parse(a)
	bn, bp := parse(b)
	for i := range 3 {
		if c := cmp.Compare(an[i], bn[i]); c != 0 {
			return c
		}
	}
	if (ap == "") != (bp == "") {
		if ap == "" {
			return 1
		}
		return -1
	}
	return cmp.Compare(ap, bp)
}

type githubReleaseResp struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func checkReleaseFromAPI(ctx context.Context, client *http.Client, apiURL, currentVersion string) (UpdateInfo, error) {
	info := UpdateInfo{
		CurrentVersion: strings.TrimPrefix(strings.TrimSpace(currentVersion), "v"),
		ReleaseURL:     fmt.Sprintf("https://github.com/%s/%s/releases", githubRepoOwner, githubRepoName),
	}
	resp, err := httpGet(ctx, client, apiURL, info.CurrentVersion, "application/vnd.github+json")
	if err != nil {
		return info, fmt.Errorf("检查更新失败，请检查网络或代理设置：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		info.LatestVersion = info.CurrentVersion
		return info, nil
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return info, errors.New("GitHub API 请求频率受限，请稍后再试")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return info, fmt.Errorf("检查更新返回异常状态码 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return info, fmt.Errorf("读取版本信息失败：%w", err)
	}
	var rel githubReleaseResp
	if err := json.Unmarshal(raw, &rel); err != nil {
		return info, errors.New("解析发布版本信息失败")
	}
	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	if latest == "" {
		info.LatestVersion = info.CurrentVersion
		return info, nil
	}
	info.LatestVersion, info.Notes, info.PublishedAt = latest, strings.TrimSpace(rel.Body), rel.PublishedAt
	if rel.HTMLURL != "" {
		info.ReleaseURL = rel.HTMLURL
	}
	info.HasUpdate = !rel.Draft && !rel.Prerelease && compareSemver(info.CurrentVersion, latest) < 0
	for _, a := range rel.Assets {
		switch a.Name {
		case releaseAssetName:
			info.AssetName, info.AssetSize, info.DownloadURL = a.Name, a.Size, a.BrowserDownloadURL
		case checksumAssetName:
			info.ChecksumsURL = a.BrowserDownloadURL
		}
	}
	return info, nil
}

func parseSHA256Sums(body, targetFile string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if strings.EqualFold(filepath.Base(name), targetFile) {
			if len(sum) != 64 {
				return "", errors.New("SHA256 校验值长度异常")
			}
			if _, err := hex.DecodeString(sum); err != nil {
				return "", errors.New("SHA256 校验值格式无效")
			}
			return sum, nil
		}
	}
	return "", fmt.Errorf("校验文件中未找到 %s 的 SHA-256 摘要", targetFile)
}

func downloadVerifiedExecutable(ctx context.Context, client *http.Client, info UpdateInfo, destPath string, onProgress func(UpdateProgress)) error {
	if info.DownloadURL == "" {
		return errors.New("当前发布版本缺少 Windows 可执行程序附件")
	}
	if info.ChecksumsURL == "" {
		return errors.New("当前发布版本缺少 SHA256SUMS.txt 校验文件，为确保安全已中止自动更新")
	}
	if dlURL, err := url.Parse(info.DownloadURL); err != nil || !isTrustedReleaseURL(dlURL) {
		return errors.New("更新包下载地址不在受信任的 GitHub 域名范围内")
	}
	if sumURL, err := url.Parse(info.ChecksumsURL); err != nil || !isTrustedReleaseURL(sumURL) {
		return errors.New("校验文件地址不在受信任的 GitHub 域名范围内")
	}
	emit := func(p UpdateProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}

	emit(UpdateProgress{Phase: "downloading", Message: "正在获取校验文件…"})
	sumResp, err := httpGet(ctx, client, info.ChecksumsURL, info.CurrentVersion, "")
	if err != nil {
		return fmt.Errorf("下载校验文件失败：%w", err)
	}
	sumRaw, sumReadErr := io.ReadAll(io.LimitReader(sumResp.Body, 64<<10))
	sumResp.Body.Close()
	if sumReadErr != nil {
		return fmt.Errorf("读取校验文件失败：%w", sumReadErr)
	}
	if sumResp.StatusCode < 200 || sumResp.StatusCode >= 300 {
		return fmt.Errorf("获取校验文件失败（HTTP %d）", sumResp.StatusCode)
	}
	expectedSum, err := parseSHA256Sums(string(sumRaw), releaseAssetName)
	if err != nil {
		return err
	}

	dlResp, err := httpGet(ctx, client, info.DownloadURL, info.CurrentVersion, "")
	if err != nil {
		return fmt.Errorf("下载更新包失败：%w", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
		return fmt.Errorf("下载更新包失败（HTTP %d）", dlResp.StatusCode)
	}
	total := dlResp.ContentLength
	if total <= 0 {
		total = info.AssetSize
	}
	if total > maxUpdateBytes {
		return errors.New("更新包体积超出安全上限")
	}

	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("无法创建更新暂存文件：%w", err)
	}
	success := false
	defer func() {
		f.Close()
		if !success {
			_ = os.Remove(destPath)
		}
	}()

	hasher := sha256.New()
	mw := io.MultiWriter(f, hasher)
	var downloaded int64
	var firstBytes [2]byte
	buf := make([]byte, 64<<10)
	var lastEmit time.Time

	for {
		n, rErr := dlResp.Body.Read(buf)
		if n > 0 {
			if downloaded < 2 {
				for i := 0; i < n && downloaded+int64(i) < 2; i++ {
					firstBytes[downloaded+int64(i)] = buf[i]
				}
			}
			downloaded += int64(n)
			if downloaded > maxUpdateBytes {
				return errors.New("更新包大小超出安全限制，已中止")
			}
			if _, wErr := mw.Write(buf[:n]); wErr != nil {
				return fmt.Errorf("写入更新文件失败：%w", wErr)
			}
			if time.Since(lastEmit) >= 120*time.Millisecond || errors.Is(rErr, io.EOF) {
				pct := 0
				if total > 0 {
					pct = min(100, int((downloaded*100)/total))
				}
				emit(UpdateProgress{
					Phase: "downloading", Downloaded: downloaded, Total: total, Percent: pct,
					Message: fmt.Sprintf("正在下载 v%s…", info.LatestVersion),
				})
				lastEmit = time.Now()
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			return fmt.Errorf("下载更新包中断：%w", rErr)
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	emit(UpdateProgress{Phase: "verifying", Downloaded: downloaded, Total: total, Percent: 100, Message: "正在校验 SHA-256 完整性…"})
	if downloaded < 64 || firstBytes[0] != 'M' || firstBytes[1] != 'Z' {
		return errors.New("下载的文件不是有效的 Windows 可执行程序")
	}
	if actualSum := hex.EncodeToString(hasher.Sum(nil)); !strings.EqualFold(actualSum, expectedSum) {
		return fmt.Errorf("SHA-256 校验不匹配（期望 %s…，实际 %s…），已中止更新", expectedSum[:12], actualSum[:12])
	}
	success = true
	return nil
}

func isRetryableMoveErr(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func isProcessElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".shell-writecheck-*.tmp")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func sanitizeVersionForFilename(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if c := v[i]; (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "latest"
	}
	return b.String()
}

func updateStagingDirPath() string {
	if dir, err := local.UpdatesDir(); err == nil && dir != "" {
		return dir
	}
	if tmp := os.TempDir(); tmp != "" {
		return filepath.Join(tmp, "Shell", "updates")
	}
	return ""
}

func ensureUpdateStagingDir() (string, error) {
	if dir, err := local.UpdatesDir(); err == nil && dir != "" {
		if os.MkdirAll(dir, 0700) == nil && isDirWritable(dir) {
			return dir, nil
		}
	}
	fallback := filepath.Join(os.TempDir(), "Shell", "updates")
	if err := os.MkdirAll(fallback, 0700); err != nil {
		return "", fmt.Errorf("无法创建更新暂存目录：%w", err)
	}
	return fallback, nil
}

func sameFilePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	clean := func(p string) string {
		c := filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(c); err == nil && r != "" {
			return filepath.Clean(r)
		}
		return c
	}
	return strings.EqualFold(clean(a), clean(b))
}

func validatePEFile(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	var hdr [2]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return errors.New("更新文件头部不完整")
	}
	if fi.Size() < 64 || hdr[0] != 'M' || hdr[1] != 'Z' {
		return errors.New("更新文件不是有效的 Windows 可执行程序")
	}
	return nil
}

func copyFileStrict(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	success := false
	defer func() {
		_ = out.Close()
		if !success {
			_ = os.Remove(dst)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	success = true
	return nil
}

func updateFileAttr(path string, bit uint32, set bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return
	}
	next := attrs
	if set {
		next |= bit
	} else {
		next &^= bit
		if next == 0 {
			next = windows.FILE_ATTRIBUTE_NORMAL
		}
	}
	if next != attrs {
		_ = windows.SetFileAttributes(p, next)
	}
}

func setFileHidden(path string, hidden bool) { updateFileAttr(path, windows.FILE_ATTRIBUTE_HIDDEN, hidden) }
func clearReadOnlyAttr(path string)          { updateFileAttr(path, windows.FILE_ATTRIBUTE_READONLY, false) }

func scheduleDeleteOnReboot(path string) {
	if p, err := windows.UTF16PtrFromString(path); err == nil {
		_ = windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
}

var delayDeleteOnReboot = scheduleDeleteOnReboot

func moveFileExOnce(from, to string) error { return winfs.MoveFileAtomic(from, to, true, 1, 0) }

func moveFileWithRetry(from, to string, attempts int, baseDelay, maxDelay time.Duration) error {
	attempts = max(1, attempts)
	var lastErr error
	for i := range attempts {
		if lastErr = moveFileExOnce(from, to); lastErr == nil || !isRetryableMoveErr(lastErr) || i == attempts-1 {
			return lastErr
		}
		delay := baseDelay * time.Duration(i+1)
		if maxDelay > 0 && delay > maxDelay {
			delay = maxDelay
		}
		time.Sleep(delay)
	}
	return lastErr
}

func uniqueOldBackupPath(exePath string) string {
	candidate := fmt.Sprintf("%s.old.%d", exePath, os.Getpid())
	if _, err := os.Stat(candidate); err == nil && os.Remove(candidate) != nil {
		return fmt.Sprintf("%s.old.%d.%d", exePath, os.Getpid(), time.Now().UnixNano())
	}
	return candidate
}

func joinWindowsArgs(args []string) string {
	parts := make([]string, len(args))
	for i, arg := range args {
		parts[i] = syscall.EscapeArg(arg)
	}
	return strings.Join(parts, " ")
}

func shellExecuteElevated(exePath string, args []string) error {
	errCh := make(chan error, 1)
	go func() {
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()
		if hr, _, _ := procCoInitEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE); hr == 0 || hr == 1 {
			defer procCoUninit.Call()
		}
		ptrs := make([]*uint16, 4)
		for i, s := range []string{"runas", exePath, joinWindowsArgs(args), filepath.Dir(exePath)} {
			p, err := windows.UTF16PtrFromString(s)
			if err != nil {
				errCh <- err
				return
			}
			ptrs[i] = p
		}
		r1, _, e1 := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(ptrs[0])), uintptr(unsafe.Pointer(ptrs[1])), uintptr(unsafe.Pointer(ptrs[2])), uintptr(unsafe.Pointer(ptrs[3])), uintptr(windows.SW_HIDE))
		if r1 <= 32 {
			if r1 == seErrAccessDenied || r1 == uintptr(windows.ERROR_CANCELLED) || errors.Is(e1, windows.ERROR_CANCELLED) || errors.Is(e1, windows.ERROR_ACCESS_DENIED) {
				errCh <- errors.New("已取消管理员授权，未能替换受保护目录中的程序文件")
			} else if errno, ok := e1.(syscall.Errno); ok && errno != 0 {
				errCh <- fmt.Errorf("无法以管理员权限启动更新程序：%w", errno)
			} else {
				errCh <- fmt.Errorf("无法以管理员权限启动更新程序（错误码 %d）", r1)
			}
			return
		}
		errCh <- nil
	}()
	return <-errCh
}

func launchDetachedUpdater(stagedPath string, args []string) error {
	cmd := exec.Command(stagedPath, args...)
	cmd.Dir = filepath.Dir(stagedPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
	return cmd.Start()
}

func relaunchExecutable(targetExe string, elevated bool) error {
	if elevated {
		cmd := exec.Command(explorerExePath(), targetExe)
		cmd.Dir = filepath.Dir(targetExe)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
		if cmd.Start() == nil {
			return nil
		}
	}
	cmd := exec.Command(targetExe, "--updated-cleanup")
	cmd.Dir = filepath.Dir(targetExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	return cmd.Start()
}

func waitForProcessExit(pid int, timeout time.Duration) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			time.Sleep(500 * time.Millisecond)
		}
		return
	}
	defer windows.CloseHandle(h)
	ms := max(uint32(1), uint32(timeout/time.Millisecond))
	if ev, _ := windows.WaitForSingleObject(h, ms); ev == windows.WAIT_OBJECT_0 {
		time.Sleep(100 * time.Millisecond)
	}
}

func applyStagedUpdate(parentPID int, stagedExe, targetExe string, relaunch bool) error {
	targetExe, stagedExe = strings.TrimSpace(targetExe), strings.TrimSpace(stagedExe)
	if targetExe == "" {
		return errors.New("未指定目标程序路径")
	}
	if stagedExe == "" {
		return errors.New("未指定暂存更新文件路径")
	}
	targetExe, stagedExe = filepath.Clean(targetExe), filepath.Clean(stagedExe)
	if resolved, err := filepath.EvalSymlinks(targetExe); err == nil && resolved != "" {
		targetExe = resolved
	}
	if err := validatePEFile(stagedExe); err != nil {
		return err
	}
	waitForProcessExit(parentPID, 20*time.Second)

	if !sameFilePath(stagedExe, targetExe) {
		targetDir := filepath.Dir(targetExe)
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			return fmt.Errorf("无法访问目标程序目录：%w", err)
		}
		sameDirTemp := fmt.Sprintf("%s.new.%d", targetExe, os.Getpid())
		if err := copyFileStrict(stagedExe, sameDirTemp); err != nil {
			return fmt.Errorf("复制更新文件至目标目录失败：%w", err)
		}
		setFileHidden(sameDirTemp, true)
		replaced := false
		defer func() {
			if !replaced {
				_ = os.Remove(sameDirTemp)
			}
		}()
		clearReadOnlyAttr(targetExe)

		var lastErr error
		// Phase 1: direct atomic replacement; Phase 2 (attempt >= 8): rename locked target aside.
		const directAttempts, totalAttempts = 8, 25
		for attempt := range totalAttempts {
			if lastErr = moveFileExOnce(sameDirTemp, targetExe); lastErr == nil {
				setFileHidden(targetExe, false)
				replaced = true
				break
			}
			if !isRetryableMoveErr(lastErr) {
				break
			}
			if attempt >= directAttempts {
				asidePath := uniqueOldBackupPath(targetExe)
				if moveFileExOnce(targetExe, asidePath) == nil {
					setFileHidden(asidePath, true)
					if err := moveFileExOnce(sameDirTemp, targetExe); err == nil {
						setFileHidden(targetExe, false)
						if os.Remove(asidePath) != nil {
							delayDeleteOnReboot(asidePath)
						}
						replaced = true
						break
					} else {
						lastErr = err
					}
					_ = moveFileWithRetry(asidePath, targetExe, 6, 100*time.Millisecond, 300*time.Millisecond)
					setFileHidden(targetExe, false)
				}
			}
			if attempt < totalAttempts-1 {
				delay := 250 * time.Millisecond
				if attempt < directAttempts {
					delay = min(250*time.Millisecond, time.Duration(100+50*attempt)*time.Millisecond)
				}
				time.Sleep(delay)
			}
		}
		if !replaced {
			return fmt.Errorf("替换目标程序失败：%w", lastErr)
		}
		_ = cleanupStaleUpdateFiles(targetDir, filepath.Base(targetExe))
	}

	if relaunch {
		if err := relaunchExecutable(targetExe, isProcessElevated()); err != nil {
			return fmt.Errorf("重启更新后的程序失败：%w", err)
		}
	}
	return nil
}

func runApplyUpdateCLI(args []string) int {
	flags, err := parseCLIFlags(args,
		map[string]bool{"apply-update": true, "relaunch": true},
		map[string]bool{"pid": true, "target": true},
	)
	if err != nil || flags["apply-update"] != "true" || strings.TrimSpace(flags["target"]) == "" {
		return 2
	}
	pid := 0
	if rawPID := flags["pid"]; rawPID != "" {
		if pid, err = strconv.Atoi(rawPID); err != nil {
			return 2
		}
	}
	selfExe, err := resolveCurrentExecutable()
	if err != nil || selfExe == "" {
		fmt.Fprintln(os.Stderr, "无法定位当前更新程序路径")
		return 1
	}
	if err := applyStagedUpdate(pid, selfExe, flags["target"], flags["relaunch"] == "true"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func isStaleExeSibling(name, exeBase string) bool {
	lowerName, lowerBase := strings.ToLower(name), strings.ToLower(exeBase)
	if lowerName == "" || lowerBase == "" || lowerName == lowerBase {
		return false
	}
	return lowerName == lowerBase+".old" || strings.HasPrefix(lowerName, lowerBase+".old.") ||
		lowerName == lowerBase+".new" || strings.HasPrefix(lowerName, lowerBase+".new.") ||
		(strings.HasPrefix(lowerName, ".shell-writecheck-") && strings.HasSuffix(lowerName, ".tmp"))
}

func cleanupStaleUpdateFiles(dir, exeBase string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	allRemoved := true
	for _, entry := range entries {
		if entry.IsDir() || !isStaleExeSibling(entry.Name(), exeBase) {
			continue
		}
		fullPath := filepath.Join(dir, entry.Name())
		if err := os.Remove(fullPath); err != nil && !os.IsNotExist(err) {
			clearReadOnlyAttr(fullPath)
			if retryErr := os.Remove(fullPath); retryErr != nil && !os.IsNotExist(retryErr) {
				allRemoved = false
			}
		}
	}
	return allRemoved
}

func isStagedUpdateFilename(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "shell-update-") && strings.HasSuffix(lower, ".exe")
}

func cleanupUpdateStagingDir(stageDir, currentExe string, minAge time.Duration) bool {
	if stageDir == "" {
		return true
	}
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return true
	}
	remaining := false
	for _, entry := range entries {
		if entry.IsDir() || !isStagedUpdateFilename(entry.Name()) {
			continue
		}
		fullPath := filepath.Join(stageDir, entry.Name())
		if sameFilePath(fullPath, currentExe) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if minAge > 0 && time.Since(info.ModTime()) < minAge {
			remaining = true
			continue
		}
		if err := os.Remove(fullPath); err != nil && !os.IsNotExist(err) {
			remaining = true
		}
	}
	return !remaining
}

func cleanupPreviousExecutable() {
	exePath, err := resolveCurrentExecutable()
	if err != nil || exePath == "" {
		return
	}
	dir, base, stageDir := filepath.Dir(exePath), filepath.Base(exePath), updateStagingDirPath()
	go func() {
		deadline := time.Now().Add(60 * time.Second)
		for attempt := 0; ; attempt++ {
			if cleanupStaleUpdateFiles(dir, base) && cleanupUpdateStagingDir(stageDir, exePath, 3*time.Second) || time.Now().After(deadline) {
				return
			}
			if attempt < 12 {
				time.Sleep(400 * time.Millisecond)
			} else {
				time.Sleep(2 * time.Second)
			}
		}
	}()
}

func (a *App) CheckForUpdate() (UpdateInfo, error) {
	ctx, cancel := context.WithTimeout(a.baseContext(), 15*time.Second)
	defer cancel()
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", githubRepoOwner, githubRepoName)
	return checkReleaseFromAPI(ctx, newUpdaterHTTPClient(15*time.Second), apiURL, appVersion)
}

func (a *App) DownloadAndApplyUpdate() error {
	a.updateMu.Lock()
	if a.updating {
		a.updateMu.Unlock()
		return errors.New("正在下载或安装更新，请稍候")
	}
	a.updating = true
	a.updateMu.Unlock()
	defer func() {
		a.updateMu.Lock()
		a.updating = false
		a.updateMu.Unlock()
	}()

	emit := func(p UpdateProgress) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "update:progress", p)
		}
	}
	fail := func(err error) error {
		emit(UpdateProgress{Phase: "error", Message: err.Error()})
		return err
	}

	exePath, err := resolveCurrentExecutable()
	if err != nil || exePath == "" {
		return errors.New("无法定位当前程序路径")
	}
	emit(UpdateProgress{Phase: "checking", Message: "正在获取最新版本信息…"})
	info, err := a.CheckForUpdate()
	if err != nil {
		return fail(err)
	}
	if !info.HasUpdate {
		return errors.New("当前已是最新版本，无需更新")
	}
	stageDir, err := ensureUpdateStagingDir()
	if err != nil {
		return fail(err)
	}
	stagedPath := filepath.Join(stageDir, fmt.Sprintf("Shell-update-%s-%d.exe", sanitizeVersionForFilename(info.LatestVersion), os.Getpid()))

	ctx, cancel := context.WithTimeout(a.baseContext(), 5*time.Minute)
	defer cancel()
	if err := downloadVerifiedExecutable(ctx, newUpdaterHTTPClient(5*time.Minute), info, stagedPath, emit); err != nil {
		return fail(err)
	}

	applyArgs := []string{"--apply-update", "--pid", strconv.Itoa(os.Getpid()), "--target", exePath, "--relaunch"}
	var launchErr error
	if !isDirWritable(filepath.Dir(exePath)) && !isProcessElevated() {
		emit(UpdateProgress{Phase: "applying", Percent: 100, Message: "正在请求管理员权限以替换程序文件…"})
		launchErr = shellExecuteElevated(stagedPath, applyArgs)
	} else {
		emit(UpdateProgress{Phase: "applying", Percent: 100, Message: "正在准备替换程序文件…"})
		launchErr = launchDetachedUpdater(stagedPath, applyArgs)
	}
	if launchErr != nil {
		_ = os.Remove(stagedPath)
		return fail(launchErr)
	}

	emit(UpdateProgress{Phase: "restarting", Percent: 100, Message: fmt.Sprintf("已更新至 v%s，正在重启…", info.LatestVersion)})
	go func() { time.Sleep(120 * time.Millisecond); a.quitApp() }()
	return nil
}

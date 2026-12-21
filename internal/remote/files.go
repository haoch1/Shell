package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/haoch1/Shell/internal/winfs"
	"github.com/pkg/sftp"
)

type Entry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsDir     bool   `json:"isDir"`
	IsSymlink bool   `json:"isSymlink"`
	Size      int64  `json:"size"`
	Mode      uint32 `json:"mode"`
	Perm      string `json:"perm"`
	ModTime   int64  `json:"modTime"`
}

type EntryDetail struct {
	Entry
	LinkTarget string `json:"linkTarget,omitempty"`
	Octal      string `json:"octal"`
	UID        uint32 `json:"uid"`
	GID        uint32 `json:"gid"`
	AccessTime int64  `json:"accessTime,omitempty"`
	ItemCount  int    `json:"itemCount,omitempty"`
}

const (
	maxDirWalkDepth     = 64
	dirTransferWorkers  = 4
	sftpLeafOpWorkers   = 8
	sftpPacketSize      = 32 << 10
	maxEditableFileSize = 4 << 20
)

type DirectoryListing struct {
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
}

type ProgressFunc func(transferred, total int64)

func (s *Session) fileClient() (*sftp.Client, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if s.closed.Load() {
		return nil, net.ErrClosed
	}
	if s.files == nil {
		c, err := sftp.NewClient(s.client, sftp.UseFstat(true))
		if err != nil {
			return nil, fmt.Errorf("启动 SFTP 子系统失败：%w", err)
		}
		s.files = c
	}
	return s.files, nil
}

func isSFTPConnectionBroken(err error) bool {
	const wsaECONNRESET = syscall.Errno(10054)
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET) ||
		(runtime.GOOS == "windows" && errors.Is(err, wsaECONNRESET)) {
		return true
	}
	var st *sftp.StatusError
	return errors.As(err, &st) && st != nil && st.FxCode() == sftp.ErrSSHFxConnectionLost
}

func isSFTPOpUnsupported(err error) bool {
	if errors.Is(err, sftp.ErrSSHFxOpUnsupported) {
		return true
	}
	var st *sftp.StatusError
	return errors.As(err, &st) && st != nil && st.FxCode() == sftp.ErrSSHFxOpUnsupported
}

func isSafeEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func validRemotePath(p string, allowTrailingSlash bool) bool {
	return p != "" && !strings.ContainsRune(p, 0) && (allowTrailingSlash || !strings.HasSuffix(p, "/"))
}

func nonNilCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (s *Session) resetFileClientOnErr(c *sftp.Client, err error) {
	if c == nil || err == nil || s.closed.Load() || !isSFTPConnectionBroken(err) {
		return
	}
	s.fileMu.Lock()
	if s.files == c {
		s.files = nil
	}
	s.fileMu.Unlock()
	_ = c.Close()
}

func (s *Session) withFileClient(ctx context.Context, fn func(context.Context, *sftp.Client) error) error {
	ctx = nonNilCtx(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	err = fn(ctx, c)
	if err != nil && ctx.Err() == nil {
		s.resetFileClientOnErr(c, err)
	}
	return err
}

func withFileClientVal[T any](s *Session, ctx context.Context, fn func(context.Context, *sftp.Client) (T, error)) (T, error) {
	var zero T
	ctx = nonNilCtx(ctx)
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	c, err := s.fileClient()
	if err != nil {
		return zero, err
	}
	val, err := fn(ctx, c)
	if err != nil && ctx.Err() == nil {
		s.resetFileClientOnErr(c, err)
	}
	return val, err
}

func createRemoteTemp(c *sftp.Client, dir, prefix, suffix string) (string, *sftp.File, error) {
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", nil, err
	}
	tmp := path.Join(dir, prefix+hex.EncodeToString(id[:])+suffix)
	f, err := c.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return "", nil, err
	}
	return tmp, f, nil
}

// RealPath resolves `.` or `~` or relative paths to the canonical remote absolute path.
func (s *Session) RealPath(dir string) (string, error) {
	if dir == "" || dir == "~" {
		dir = "."
	}
	resolved, err := withFileClientVal(s, nil, func(_ context.Context, c *sftp.Client) (string, error) {
		return c.RealPath(dir)
	})
	if err != nil {
		return dir, err
	}
	return resolved, nil
}

type directoryMode uint8

const (
	browseDirectory directoryMode = iota
	listDirectory
	listCanonicalDirectory
)

func (s *Session) List(dir string) ([]Entry, error) {
	listing, err := s.readDirectory(context.Background(), dir, listDirectory)
	return listing.Entries, err
}

func (s *Session) ListCanonical(ctx context.Context, dir string) ([]Entry, error) {
	if !path.IsAbs(dir) {
		return nil, errors.New("远端目录必须是绝对路径")
	}
	listing, err := s.readDirectory(ctx, dir, listCanonicalDirectory)
	return listing.Entries, err
}

func (s *Session) BrowseDirectory(ctx context.Context, dir string) (DirectoryListing, error) {
	return s.readDirectory(ctx, dir, browseDirectory)
}

func (s *Session) readDirectory(ctx context.Context, dir string, mode directoryMode) (DirectoryListing, error) {
	return withFileClientVal(s, ctx, func(ctx context.Context, c *sftp.Client) (DirectoryListing, error) {
		if dir == "" || dir == "~" {
			dir = "."
		}
		base := dir
		if mode != listCanonicalDirectory {
			if resolved, err := c.RealPath(dir); err == nil && resolved != "" {
				base = resolved
			}
		}
		if err := ctx.Err(); err != nil {
			return DirectoryListing{}, err
		}
		items, err := c.ReadDirContext(ctx, base)
		if err != nil {
			return DirectoryListing{}, err
		}
		result := make([]Entry, 0, len(items))
		var linkIdxs []int
		for _, item := range items {
			name := item.Name()
			if !isSafeEntryName(name) {
				continue
			}
			entry := directoryEntry(path.Join(base, name), item)
			if mode != browseDirectory && entry.IsSymlink {
				linkIdxs = append(linkIdxs, len(result))
			}
			result = append(result, entry)
		}
		if mode != browseDirectory {
			if err := runWorkerPool(ctx, linkIdxs, sftpLeafOpWorkers, func(_ context.Context, idx int) error {
				if target, err := c.Stat(result[idx].Path); err == nil {
					result[idx].IsDir, result[idx].Size = target.IsDir(), target.Size()
				}
				return nil
			}); err != nil {
				return DirectoryListing{}, err
			}
			sort.SliceStable(result, func(i, j int) bool {
				a, b := result[i], result[j]
				if a.IsDir != b.IsDir {
					return a.IsDir
				}
				return strings.ToLower(a.Name) < strings.ToLower(b.Name)
			})
		}
		return DirectoryListing{Path: base, Entries: result}, nil
	})
}

func directoryEntry(fullPath string, item os.FileInfo) Entry {
	mode := item.Mode()
	return Entry{
		Name: path.Base(fullPath), Path: fullPath, IsDir: item.IsDir(),
		IsSymlink: mode&os.ModeSymlink != 0, Size: item.Size(),
		Mode: uint32(mode.Perm()), Perm: mode.String(), ModTime: item.ModTime().Unix(),
	}
}

func (s *Session) ResolveFileLink(fullPath string) (Entry, error) {
	entry, err := s.StatEntry(fullPath)
	if err == nil {
		entry.IsSymlink = true
	}
	return entry, err
}

func (s *Session) StatEntry(fullPath string) (Entry, error) {
	return withFileClientVal(s, nil, func(_ context.Context, c *sftp.Client) (Entry, error) {
		target, err := c.Stat(fullPath)
		if err != nil {
			return Entry{}, err
		}
		return directoryEntry(fullPath, target), nil
	})
}

func checkDestination(_ os.FileInfo, err error) error {
	if err == nil {
		return errors.New("目标已存在，请选择其他文件名")
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func replaceRemote(c *sftp.Client, tmp, target string) error {
	if _, ok := c.HasExtension("posix-rename@openssh.com"); ok {
		if err := c.PosixRename(tmp, target); !isSFTPOpUnsupported(err) {
			return err
		}
	}
	info, err := c.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return c.Rename(tmp, target)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return errors.New("只允许覆盖普通文件或符号链接")
	}
	backup := tmp + ".old"
	if err := c.Rename(target, backup); err != nil {
		return err
	}
	if err := c.Rename(tmp, target); err != nil {
		if restoreErr := c.Rename(backup, target); restoreErr != nil {
			return fmt.Errorf("写入失败：%w；恢复失败：%v。原文件备份路径：%s", err, restoreErr, backup)
		}
		return err
	}
	if err := c.Remove(backup); err != nil {
		return fmt.Errorf("新文件已保存，未能清理原文件备份 %s：%w", backup, err)
	}
	return nil
}

type transferProgress struct {
	ctx      context.Context
	total    int64
	done     int64
	lastEmit time.Time
	onProg   ProgressFunc
}

func (p *transferProgress) advance(n int) {
	p.done += int64(n)
	if n > 0 && p.onProg != nil && p.total > 0 && p.done < p.total && time.Since(p.lastEmit) >= 80*time.Millisecond {
		p.lastEmit = time.Now()
		p.onProg(p.done, p.total)
	}
}

type progressReader struct {
	*transferProgress
	r io.Reader
}

func (p *progressReader) Read(buf []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := p.r.Read(buf)
	p.advance(n)
	return n, err
}

type progressWriter struct {
	*transferProgress
	w io.Writer
}

func (p *progressWriter) Write(buf []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := p.w.Write(buf)
	p.advance(n)
	return n, err
}

func (p *transferProgress) upload(dst *sftp.File, src io.Reader) (int64, error) {
	reader := &progressReader{p, src}
	if p.total <= sftpPacketSize {
		return dst.ReadFrom(reader)
	}
	workers := min(int64(64), 1+(p.total-1)/sftpPacketSize)
	return dst.ReadFromWithConcurrency(reader, int(workers))
}

func (p *transferProgress) download(dst io.Writer, src *sftp.File) (int64, error) {
	writer := &progressWriter{p, dst}
	if p.total <= sftpPacketSize {
		return copyWithPool(writer, src)
	}
	return src.WriteTo(writer)
}

func (s *Session) Upload(local, remote string) error {
	return s.UploadFile(context.Background(), local, remote, false, nil)
}

func (s *Session) UploadFile(ctx context.Context, localPath, remotePath string, overwrite bool, onProgress ProgressFunc) error {
	if !validRemotePath(remotePath, false) {
		return errors.New("请输入远端目标文件名")
	}
	src, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("只能上传普通文件")
	}
	return s.withFileClient(ctx, func(ctx context.Context, c *sftp.Client) (err error) {
		var preservePerm os.FileMode
		if !overwrite {
			if err = checkDestination(c.Lstat(remotePath)); err != nil {
				return err
			}
		} else if existing, statErr := c.Lstat(remotePath); statErr == nil && existing.Mode().IsRegular() {
			preservePerm = existing.Mode().Perm()
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) && isSFTPConnectionBroken(statErr) {
			return statErr
		}

		tmp, dst, err := createRemoteTemp(c, path.Dir(remotePath), ".shell-upload-", ".part")
		if err != nil {
			return err
		}
		defer func() {
			if err != nil {
				_ = c.Remove(tmp)
			}
		}()

		if preservePerm != 0 {
			if chmodErr := c.Chmod(tmp, preservePerm); chmodErr != nil && !isSFTPOpUnsupported(chmodErr) {
				_ = dst.Close()
				return fmt.Errorf("无法保留目标文件权限：%w", chmodErr)
			}
		}
		stopCancel := context.AfterFunc(ctx, func() { _ = dst.Close() })
		if onProgress != nil {
			onProgress(0, info.Size())
		}
		n, copyErr := (&transferProgress{ctx: ctx, total: info.Size(), onProg: onProgress}).upload(dst, src)
		stopped := stopCancel()
		closeErr := dst.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil && stopped {
			return closeErr
		}
		if n != info.Size() {
			return errors.New("上传期间本地文件的大小发生变化")
		}
		if overwrite {
			err = replaceRemote(c, tmp, remotePath)
		} else {
			err = c.Rename(tmp, remotePath)
		}
		if err == nil && onProgress != nil {
			onProgress(info.Size(), info.Size())
		}
		return err
	})
}

func (s *Session) Download(remote, local string) error {
	return s.DownloadFile(context.Background(), remote, local, false, nil)
}

func (s *Session) DownloadFile(ctx context.Context, remotePath, localPath string, overwrite bool, onProgress ProgressFunc) error {
	return s.downloadFile(ctx, remotePath, localPath, overwrite, false, onProgress)
}

func (s *Session) downloadFile(ctx context.Context, remotePath, localPath string, overwrite, skipFsync bool, onProgress ProgressFunc) error {
	if !overwrite {
		if err := checkDestination(os.Lstat(localPath)); err != nil {
			return err
		}
	}
	return s.withFileClient(ctx, func(ctx context.Context, c *sftp.Client) error {
		src, err := c.Open(remotePath)
		if err != nil {
			return err
		}
		defer src.Close()
		info, err := src.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("只能下载普通文件")
		}
		temp, err := os.CreateTemp(filepath.Dir(localPath), ".shell-download-*.part")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())

		stopCancel := context.AfterFunc(ctx, func() { _ = src.Close() })
		if onProgress != nil {
			onProgress(0, info.Size())
		}
		n, dlErr := (&transferProgress{ctx: ctx, total: info.Size(), onProg: onProgress}).download(temp, src)
		stopCancel()
		if ctx.Err() != nil {
			_ = temp.Close()
			return ctx.Err()
		}
		err = dlErr
		if err == nil && info.Size() > 0 && n < info.Size() {
			err = errors.New("传输未完成，远端文件大小可能已变化")
		}
		if err == nil && !skipFsync {
			err = temp.Sync()
		}
		closeErr := temp.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = publishDownloadMode(temp.Name(), localPath, overwrite); err != nil {
			return err
		}
		if onProgress != nil {
			onProgress(n, max(info.Size(), n))
		}
		return nil
	})
}

func (s *Session) Mkdir(remoteDir string) error {
	if !validRemotePath(remoteDir, true) {
		return errors.New("请输入有效的目录路径")
	}
	return s.withFileClient(nil, func(_ context.Context, c *sftp.Client) error { return c.MkdirAll(remoteDir) })
}

func (s *Session) CreateEmptyFile(remotePath string) error {
	if !validRemotePath(remotePath, false) {
		return errors.New("请输入有效的文件路径")
	}
	return s.withFileClient(nil, func(_ context.Context, c *sftp.Client) error {
		f, err := c.OpenFile(remotePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
		if err != nil {
			return err
		}
		return f.Close()
	})
}

func (s *Session) Rename(oldPath, newPath string) error {
	if !validRemotePath(oldPath, true) || !validRemotePath(newPath, true) {
		return errors.New("请输入有效的路径")
	}
	return s.withFileClient(nil, func(_ context.Context, c *sftp.Client) error { return c.Rename(oldPath, newPath) })
}

func posixToFileMode(mode uint32) os.FileMode {
	fm := os.FileMode(mode & 0o777)
	if mode&0o4000 != 0 {
		fm |= os.ModeSetuid
	}
	if mode&0o2000 != 0 {
		fm |= os.ModeSetgid
	}
	if mode&0o1000 != 0 {
		fm |= os.ModeSticky
	}
	return fm
}

func (s *Session) Chmod(remotePath string, mode uint32) error {
	if mode > 0o7777 {
		return errors.New("权限值必须在 0000 到 7777 之间")
	}
	return s.withFileClient(nil, func(_ context.Context, c *sftp.Client) error { return c.Chmod(remotePath, posixToFileMode(mode)) })
}

func (s *Session) Delete(targetPath string) error {
	return s.DeleteContext(context.Background(), targetPath)
}

func (s *Session) DeleteContext(ctx context.Context, remotePath string) error {
	cleaned := path.Clean(remotePath)
	if cleaned == "/" || cleaned == "." || cleaned == ".." || strings.ContainsRune(remotePath, 0) {
		return errors.New("禁止删除根目录或相对当前目录")
	}
	return s.withFileClient(ctx, func(ctx context.Context, c *sftp.Client) error {
		info, err := c.Lstat(cleaned)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return c.Remove(cleaned)
		}
		return removeDirRecursive(ctx, c, cleaned, 0)
	})
}

func runWorkerPool[T any](ctx context.Context, items []T, maxWorkers int, op func(context.Context, T) error) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		if err := ctx.Err(); err != nil {
			return err
		}
		return op(ctx, items[0])
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var next atomic.Int64
	var errOnce sync.Once
	var firstErr error
	workers := min(maxWorkers, len(items))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for workCtx.Err() == nil {
				idx := int(next.Add(1) - 1)
				if idx >= len(items) {
					return
				}
				if err := op(workCtx, items[idx]); err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return firstErr
	}
	return ctx.Err()
}

func readRemoteChildren(ctx context.Context, c *sftp.Client, dir string, skipSymlinks bool) (leaves, subdirs []string, err error) {
	entries, err := c.ReadDirContext(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isSafeEntryName(name) {
			continue
		}
		isLink := entry.Mode()&os.ModeSymlink != 0
		if skipSymlinks && isLink {
			continue
		}
		child := path.Join(dir, name)
		if entry.IsDir() && !isLink {
			subdirs = append(subdirs, child)
		} else {
			leaves = append(leaves, child)
		}
	}
	return leaves, subdirs, nil
}

func removeDirRecursive(ctx context.Context, c *sftp.Client, dir string, depth int) error {
	if depth > maxDirWalkDepth {
		return errors.New("目录嵌套过深，已停止递归删除")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	leaves, subdirs, err := readRemoteChildren(ctx, c, dir, false)
	if err != nil {
		return err
	}
	if err := runWorkerPool(ctx, leaves, sftpLeafOpWorkers, func(_ context.Context, p string) error { return c.Remove(p) }); err != nil {
		return err
	}
	for _, sub := range subdirs {
		if err := removeDirRecursive(ctx, c, sub, depth+1); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.RemoveDirectory(dir)
}

func (s *Session) ReadText(remotePath string) (string, error) {
	return withFileClientVal(s, nil, func(_ context.Context, c *sftp.Client) (string, error) {
		f, err := c.Open(remotePath)
		if err != nil {
			return "", err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("仅支持编辑普通文本文件")
		}
		if info.Size() > maxEditableFileSize {
			return "", errors.New("文件超过 4 MiB，请下载后在本地编辑")
		}
		data, err := io.ReadAll(io.LimitReader(f, maxEditableFileSize+1))
		if err != nil {
			return "", err
		}
		if len(data) > maxEditableFileSize {
			return "", errors.New("文件超过 4 MiB，请下载后在本地编辑")
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return "", errors.New("该文件包含二进制空字节（NUL），暂不支持内置编辑")
		}
		if !utf8.Valid(data) {
			return "", errors.New("该文件不是有效的 UTF-8 文本编码，暂不支持内置编辑")
		}
		return string(data), nil
	})
}

func editorTarget(c *sftp.Client, remotePath string, followLinks bool) (string, os.FileMode, error) {
	if !validRemotePath(remotePath, false) {
		return "", 0, errors.New("请输入有效的远端文件路径")
	}
	var seen map[string]bool
	for hops := 0; hops <= 40; hops++ {
		info, err := c.Lstat(remotePath)
		if hops == 0 && errors.Is(err, os.ErrNotExist) {
			return remotePath, 0644, nil
		}
		if err != nil {
			return "", 0, err
		}
		if info.Mode().IsRegular() {
			return remotePath, info.Mode().Perm(), nil
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return "", 0, errors.New("仅支持编辑普通文本文件")
		}
		if !followLinks {
			return "", 0, errors.New("所选文件是符号链接，请直接指定目标文件")
		}
		if seen[remotePath] {
			return "", 0, errors.New("符号链接循环，请检查远端文件")
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		seen[remotePath] = true
		target, err := c.ReadLink(remotePath)
		if err != nil {
			return "", 0, err
		}
		if !path.IsAbs(target) {
			dir, _ := path.Split(remotePath)
			target = dir + target
		}
		remotePath = target
	}
	return "", 0, errors.New("符号链接层级过深，请检查远端文件")
}

func (s *Session) WriteText(remotePath, content string) error {
	return s.writeText(remotePath, content, false)
}

func (s *Session) EditText(remotePath, content string) error {
	return s.writeText(remotePath, content, true)
}

func (s *Session) writeText(remotePath, content string, followLinks bool) error {
	if len(content) > maxEditableFileSize {
		return errors.New("文本内容超过 4 MiB 限制")
	}
	return s.withFileClient(nil, func(_ context.Context, c *sftp.Client) (err error) {
		remotePath, perm, err := editorTarget(c, remotePath, followLinks)
		if err != nil {
			return err
		}
		parent, base := path.Split(remotePath)
		if parent == "" {
			parent = "."
		}
		canonicalDir, err := c.RealPath(parent)
		if err != nil {
			return err
		}
		target := path.Join(canonicalDir, base)
		tmp, f, err := createRemoteTemp(c, canonicalDir, ".shell-edit-", ".tmp")
		if err != nil {
			return err
		}
		defer func() {
			if err != nil {
				_ = c.Remove(tmp)
			}
		}()
		if err = c.Chmod(tmp, perm); err != nil {
			f.Close()
			return fmt.Errorf("无法保留文件权限：%w", err)
		}
		if _, err = io.WriteString(f, content); err != nil {
			f.Close()
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
		if _, _, err = editorTarget(c, target, false); err != nil {
			return err
		}
		if resolved, resolveErr := c.RealPath(parent); resolveErr != nil {
			return resolveErr
		} else if resolved != canonicalDir {
			return errors.New("远端目标目录已变更，已取消写入")
		}
		return replaceRemote(c, tmp, target)
	})
}

func posixPermBits(info os.FileInfo) uint32 {
	if st, ok := info.Sys().(*sftp.FileStat); ok && st != nil && st.Mode != 0 {
		return st.Mode & 0o7777
	}
	m := uint32(info.Mode().Perm())
	if info.Mode()&os.ModeSetuid != 0 {
		m |= 0o4000
	}
	if info.Mode()&os.ModeSetgid != 0 {
		m |= 0o2000
	}
	if info.Mode()&os.ModeSticky != 0 {
		m |= 0o1000
	}
	return m
}

func (s *Session) StatDetail(remotePath string) (EntryDetail, error) {
	if !validRemotePath(remotePath, true) {
		return EntryDetail{}, errors.New("请输入有效的远端路径")
	}
	return withFileClientVal(s, nil, func(_ context.Context, c *sftp.Client) (EntryDetail, error) {
		cleanPath := path.Clean(remotePath)
		if remotePath == "~" || remotePath == "." {
			if resolved, rpErr := c.RealPath("."); rpErr == nil && resolved != "" {
				cleanPath = resolved
			}
		}
		info, err := c.Lstat(cleanPath)
		if err != nil {
			return EntryDetail{}, err
		}
		detail := EntryDetail{Entry: directoryEntry(cleanPath, info), Octal: fmt.Sprintf("%04o", posixPermBits(info))}
		if st, ok := info.Sys().(*sftp.FileStat); ok && st != nil {
			detail.UID, detail.GID = st.UID, st.GID
			if st.Atime > 0 {
				detail.AccessTime = int64(st.Atime)
			}
		}
		if detail.IsSymlink {
			detail.LinkTarget, _ = c.ReadLink(cleanPath)
		}
		if detail.IsDir && !detail.IsSymlink {
			if items, dirErr := c.ReadDir(cleanPath); dirErr == nil {
				for _, it := range items {
					if name := it.Name(); name != "" && name != "." && name != ".." {
						detail.ItemCount++
					}
				}
			}
		}
		return detail, nil
	})
}

func isWindowsReservedName(name string) bool { return winfs.IsReservedName(name) }

func validateLocalEntryName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("远端文件名无效：%q", name)
	}
	if strings.ContainsAny(name, `<>:"/\|?*`) || strings.ContainsRune(name, 0) {
		return fmt.Errorf("远端文件名不适用于 Windows：%s", name)
	}
	for _, r := range name {
		if r < 0x20 {
			return fmt.Errorf("远端文件名包含非法控制字符：%s", name)
		}
	}
	if strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return fmt.Errorf("远端文件名以空格或点号结尾，不适用于 Windows：%s", name)
	}
	if isWindowsReservedName(name) {
		return fmt.Errorf("远端文件名为 Windows 保留设备名：%s", name)
	}
	return nil
}

func ensureWithinDir(baseDir, targetPath string) error {
	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return fmt.Errorf("无效的本地目标路径：%w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("检测到非法路径穿越：%s", targetPath)
	}
	return nil
}

type localUploadItem struct {
	localPath string
	relPath   string
	size      int64
}

func (s *Session) UploadDir(ctx context.Context, localDir, remoteDir string, overwrite bool, onProgress func(done, total int64, currentItem string)) (int, error) {
	ctx = nonNilCtx(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	localDir = filepath.Clean(strings.TrimSpace(localDir))
	if localDir == "" || localDir == "." {
		return 0, errors.New("请输入有效的本地目录路径")
	}
	if !validRemotePath(remoteDir, true) {
		return 0, errors.New("请输入有效的远端目录路径")
	}
	rootInfo, err := os.Stat(localDir)
	if err != nil {
		return 0, err
	}
	if !rootInfo.IsDir() {
		return 0, errors.New("只能上传本地目录")
	}
	c, err := s.fileClient()
	if err != nil {
		return 0, err
	}

	var dirs []string
	var files []localUploadItem
	var totalBytes int64
	if err := filepath.WalkDir(localDir, func(curPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(localDir, curPath)
		if err != nil || rel == "." {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if strings.ContainsRune(relSlash, 0) {
			return fmt.Errorf("文件名包含非法空字符：%s", d.Name())
		}
		if strings.Count(relSlash, "/")+1 > maxDirWalkDepth {
			return errors.New("目录嵌套过深，已停止递归上传")
		}
		if d.IsDir() {
			dirs = append(dirs, relSlash)
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		files = append(files, localUploadItem{localPath: curPath, relPath: relSlash, size: info.Size()})
		totalBytes += info.Size()
		return nil
	}); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := c.MkdirAll(remoteDir); err != nil {
		s.resetFileClientOnErr(c, err)
		return 0, err
	}
	if onProgress != nil {
		onProgress(0, totalBytes, "")
	}
	for _, relDir := range dirs {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		dirPath := path.Join(remoteDir, relDir)
		if c.Mkdir(dirPath) != nil {
			if err := c.MkdirAll(dirPath); err != nil {
				s.resetFileClientOnErr(c, err)
				return 0, err
			}
		}
	}
	return runDirTransferPool(ctx, files, totalBytes,
		func(item localUploadItem) (string, int64) { return item.relPath, item.size },
		func(workCtx context.Context, item localUploadItem, onProg ProgressFunc) error {
			return s.UploadFile(workCtx, item.localPath, path.Join(remoteDir, item.relPath), overwrite, onProg)
		}, onProgress)
}

func runDirTransferPool[T any](
	ctx context.Context, items []T, totalBytes int64,
	itemInfo func(T) (relPath string, size int64),
	transfer func(workCtx context.Context, item T, onProg ProgressFunc) error,
	onProgress func(done, total int64, currentItem string),
) (int, error) {
	if len(items) == 0 {
		if onProgress != nil {
			onProgress(totalBytes, totalBytes, "")
		}
		return 0, nil
	}
	var aggBytes, completed atomic.Int64
	var progMu sync.Mutex
	var lastReported int64
	emitProgress := func(item string) {
		if onProgress == nil {
			return
		}
		progMu.Lock()
		cur := aggBytes.Load()
		if totalBytes > 0 && cur >= totalBytes {
			cur = totalBytes - 1
		}
		if cur < lastReported {
			cur = lastReported
		} else {
			lastReported = cur
		}
		onProgress(cur, totalBytes, item)
		progMu.Unlock()
	}
	err := runWorkerPool(ctx, items, dirTransferWorkers, func(workCtx context.Context, item T) error {
		relPath, size := itemInfo(item)
		emitProgress(relPath)
		var prevFileDone int64
		if txErr := transfer(workCtx, item, func(fileDone, _ int64) {
			if fileDone <= prevFileDone {
				return
			}
			delta := fileDone - prevFileDone
			if size > 0 && prevFileDone+delta > size {
				delta = size - prevFileDone
			}
			if delta > 0 {
				prevFileDone += delta
				aggBytes.Add(delta)
				emitProgress(relPath)
			}
		}); txErr != nil {
			return txErr
		}
		if size > prevFileDone {
			aggBytes.Add(size - prevFileDone)
		}
		completed.Add(1)
		emitProgress(relPath)
		return nil
	})
	if err != nil {
		return int(completed.Load()), err
	}
	if onProgress != nil {
		onProgress(totalBytes, totalBytes, "")
	}
	return int(completed.Load()), nil
}

type remoteDownloadItem struct {
	remotePath string
	relPath    string
	size       int64
}

func walkRemoteDir(ctx context.Context, c *sftp.Client, curRemote, relPrefix string, depth int, dirs *[]string, files *[]remoteDownloadItem, totalBytes *int64) error {
	if depth > maxDirWalkDepth {
		return errors.New("目录嵌套过深，已停止递归下载")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	items, err := c.ReadDirContext(ctx, curRemote)
	if err != nil {
		return err
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Name() < items[j].Name() })
	localNames := make(map[string]bool, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := item.Name()
		if name == "." || name == ".." || (!item.IsDir() && !item.Mode().IsRegular()) {
			continue
		}
		if err := validateLocalEntryName(name); err != nil {
			return err
		}
		key := strings.ToUpper(name)
		if localNames[key] {
			return fmt.Errorf("目录 %q 包含在 Windows 下同名的条目 %q，请分别下载", curRemote, name)
		}
		localNames[key] = true
		childRemote := path.Join(curRemote, name)
		childRel := name
		if relPrefix != "" {
			childRel = relPrefix + "/" + name
		}
		if item.IsDir() {
			*dirs = append(*dirs, childRel)
			if err := walkRemoteDir(ctx, c, childRemote, childRel, depth+1, dirs, files, totalBytes); err != nil {
				return err
			}
		} else {
			*files = append(*files, remoteDownloadItem{remotePath: childRemote, relPath: childRel, size: item.Size()})
			*totalBytes += item.Size()
		}
	}
	return nil
}

func (s *Session) DownloadDir(ctx context.Context, remoteDir, localDir string, overwrite bool, onProgress func(done, total int64, currentItem string)) (int, error) {
	ctx = nonNilCtx(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	localDir = filepath.Clean(strings.TrimSpace(localDir))
	if !validRemotePath(remoteDir, true) {
		return 0, errors.New("请输入有效的远端目录路径")
	}
	if localDir == "" || localDir == "." {
		return 0, errors.New("请输入有效的本地保存目录")
	}
	var dirs []string
	var files []remoteDownloadItem
	var totalBytes int64
	if err := s.withFileClient(ctx, func(ctx context.Context, c *sftp.Client) error {
		return walkRemoteDir(ctx, c, path.Clean(remoteDir), "", 0, &dirs, &files, &totalBytes)
	}); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(localDir, 0755); err != nil {
		return 0, err
	}
	for _, relDir := range dirs {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		targetDir := filepath.Join(localDir, filepath.FromSlash(relDir))
		if err := ensureWithinDir(localDir, targetDir); err != nil {
			return 0, err
		}
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			return 0, err
		}
	}
	if onProgress != nil {
		onProgress(0, totalBytes, "")
	}
	skipFsync := len(files) > 1
	return runDirTransferPool(ctx, files, totalBytes,
		func(item remoteDownloadItem) (string, int64) { return item.relPath, item.size },
		func(workCtx context.Context, item remoteDownloadItem, onProg ProgressFunc) error {
			destPath := filepath.Join(localDir, filepath.FromSlash(item.relPath))
			if err := ensureWithinDir(localDir, destPath); err != nil {
				return err
			}
			return s.downloadFile(workCtx, item.remotePath, destPath, overwrite, skipFsync, onProg)
		}, onProgress)
}

func (s *Session) ChmodRecursive(ctx context.Context, remotePath string, mode uint32, recursive bool) error {
	if !validRemotePath(remotePath, true) {
		return errors.New("请输入有效的远端路径")
	}
	if mode > 0o7777 {
		return errors.New("权限值必须在 0000 到 7777 之间")
	}
	if !recursive {
		return s.Chmod(remotePath, mode)
	}
	return s.withFileClient(ctx, func(ctx context.Context, c *sftp.Client) error {
		return chmodRecursiveWalk(ctx, c, path.Clean(remotePath), posixToFileMode(mode), 0)
	})
}

func chmodRecursiveWalk(ctx context.Context, c *sftp.Client, target string, perm os.FileMode, depth int) error {
	if depth > maxDirWalkDepth {
		return errors.New("目录嵌套过深，已停止递归修改权限")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := c.Lstat(target)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if depth > 0 {
			return nil
		}
		return errors.New("不支持对符号链接递归修改权限，请直接指定目标路径")
	}
	if !info.IsDir() {
		return c.Chmod(target, perm)
	}
	if perm&0o500 == 0o500 {
		if err := c.Chmod(target, perm); err != nil {
			return err
		}
	}
	leaves, subdirs, err := readRemoteChildren(ctx, c, target, true)
	if err != nil {
		return err
	}
	if err := runWorkerPool(ctx, leaves, sftpLeafOpWorkers, func(_ context.Context, p string) error { return c.Chmod(p, perm) }); err != nil {
		return err
	}
	for _, sub := range subdirs {
		if err := chmodRecursiveWalk(ctx, c, sub, perm, depth+1); err != nil {
			return err
		}
	}
	if perm&0o500 != 0o500 {
		return c.Chmod(target, perm)
	}
	return nil
}

func shellQuotePOSIX(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (s *Session) CopyRemote(ctx context.Context, srcPath, dstPath string) error {
	if !validRemotePath(strings.TrimSpace(srcPath), true) || !validRemotePath(strings.TrimSpace(dstPath), true) {
		return errors.New("请输入有效的源路径和目标路径")
	}
	srcClean, dstClean := path.Clean(srcPath), path.Clean(dstPath)
	if srcClean == dstClean {
		return errors.New("目标路径不能与源路径相同")
	}
	srcPrefix := srcClean
	if !strings.HasSuffix(srcPrefix, "/") {
		srcPrefix += "/"
	}
	if strings.HasPrefix(dstClean+"/", srcPrefix) {
		return errors.New("不能将目录复制到其自身或子目录中")
	}
	return s.withFileClient(ctx, func(ctx context.Context, c *sftp.Client) error {
		srcInfo, err := c.Lstat(srcClean)
		if err != nil {
			return err
		}
		if srcInfo.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := c.ReadLink(srcClean)
			if err != nil {
				return err
			}
			return c.Symlink(linkTarget, dstClean)
		}
		if !srcInfo.IsDir() && !srcInfo.Mode().IsRegular() {
			return errors.New("仅支持复制普通文件、目录或符号链接")
		}
		dstInfo, dstStatErr := c.Lstat(dstClean)
		if dstStatErr == nil {
			if srcInfo.Mode().IsRegular() && !dstInfo.Mode().IsRegular() {
				return errors.New("只允许覆盖普通文件")
			}
			if srcInfo.IsDir() && !dstInfo.IsDir() {
				return errors.New("目标路径已存在且不是目录")
			}
		} else if !errors.Is(dstStatErr, os.ErrNotExist) {
			return dstStatErr
		}
		if s.client != nil && !s.closed.Load() {
			if srcInfo.Mode().IsRegular() {
				if copied, copyErr := s.copyRemoteFileFast(ctx, c, srcClean, dstClean, dstInfo, dstStatErr); copied || copyErr != nil {
					return copyErr
				}
			} else if errors.Is(dstStatErr, os.ErrNotExist) {
				cpCmd := "cp -R -P -p -- " + shellQuotePOSIX(srcClean) + " " + shellQuotePOSIX(dstClean)
				res, execErr := s.ExecDetailed(ctx, cpCmd, 4096)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if execErr == nil && res.ExitCode == 0 {
					if _, verifyErr := c.Lstat(dstClean); verifyErr == nil {
						return nil
					} else if isSFTPConnectionBroken(verifyErr) {
						return verifyErr
					}
				}
			}
		}
		if srcInfo.IsDir() {
			return copyRemoteDir(ctx, c, srcClean, dstClean, srcInfo, 0)
		}
		return copyRemoteFile(ctx, c, srcClean, dstClean, srcInfo)
	})
}

func (s *Session) copyRemoteFileFast(ctx context.Context, c *sftp.Client, src, dst string, dstInfo os.FileInfo, dstStatErr error) (copied bool, err error) {
	dstDir, srcDir := path.Dir(dst), path.Dir(src)
	dstParent, err := c.RealPath(dstDir)
	if err != nil {
		return false, err
	}
	srcParent := dstParent
	if srcDir != dstDir {
		if srcParent, err = c.RealPath(srcDir); err != nil {
			return false, err
		}
	}
	origDst := dst
	dst, src = path.Join(dstParent, path.Base(dst)), path.Join(srcParent, path.Base(src))
	_, posixRename := c.HasExtension("posix-rename@openssh.com")
	if dst != origDst {
		dstInfo, dstStatErr = c.Lstat(dst)
	}
	if dstStatErr == nil {
		if !dstInfo.Mode().IsRegular() {
			return false, errors.New("只允许覆盖普通文件")
		}
		if !posixRename {
			return false, nil
		}
	} else if !errors.Is(dstStatErr, os.ErrNotExist) {
		return false, dstStatErr
	}

	tmp, f, err := createRemoteTemp(c, dstParent, ".shell-copy-tmp-", "")
	if err != nil {
		return false, err
	}
	defer func() {
		if !copied {
			_ = c.Remove(tmp)
		}
	}()
	if err := f.Close(); err != nil {
		return false, err
	}
	res, execErr := s.ExecDetailed(ctx, "cp -P -p -- "+shellQuotePOSIX(src)+" "+shellQuotePOSIX(tmp), 4096)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if execErr != nil || res.ExitCode != 0 {
		return false, nil
	}
	info, err := c.Lstat(tmp)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("远端复制没有生成普通文件")
	}
	if info, err := c.Lstat(dst); err == nil && !info.Mode().IsRegular() {
		return false, errors.New("只允许覆盖普通文件")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if posixRename {
		if err = c.PosixRename(tmp, dst); isSFTPOpUnsupported(err) {
			return false, nil
		}
	} else {
		err = c.Rename(tmp, dst)
	}
	return err == nil, err
}

func copyRemoteFile(ctx context.Context, c *sftp.Client, srcPath, dstPath string, srcInfo os.FileInfo) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if dstInfo, statErr := c.Lstat(dstPath); statErr == nil && !dstInfo.Mode().IsRegular() {
		return errors.New("只允许覆盖普通文件")
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	src, err := c.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmp, dst, err := createRemoteTemp(c, path.Dir(dstPath), ".shell-copy-", ".tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = c.Remove(tmp)
		}
	}()

	stopCancel := context.AfterFunc(ctx, func() { _ = src.Close(); _ = dst.Close() })
	_, copyErr := dst.ReadFromWithConcurrency(&ctxReader{ctx: ctx, r: src}, 32)
	stopped := stopCancel()
	closeErr := dst.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil && stopped {
		return closeErr
	}
	perm := srcInfo.Mode().Perm()
	if perm == 0 {
		perm = 0644
	}
	_ = c.Chmod(tmp, perm)
	return replaceRemote(c, tmp, dstPath)
}

func copyRemoteDir(ctx context.Context, c *sftp.Client, srcDir, dstDir string, srcInfo os.FileInfo, depth int) error {
	if depth > maxDirWalkDepth {
		return errors.New("目录嵌套过深，已停止递归复制")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if dstInfo, statErr := c.Lstat(dstDir); statErr == nil && !dstInfo.IsDir() {
		return errors.New("目标路径已存在且不是目录")
	}
	if err := c.MkdirAll(dstDir); err != nil {
		return err
	}
	entries, err := c.ReadDirContext(ctx, srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !isSafeEntryName(name) || entry.Mode()&os.ModeSymlink != 0 {
			continue
		}
		childSrc, childDst := path.Join(srcDir, name), path.Join(dstDir, name)
		if entry.IsDir() {
			if err := copyRemoteDir(ctx, c, childSrc, childDst, entry, depth+1); err != nil {
				return err
			}
		} else if entry.Mode().IsRegular() {
			if err := copyRemoteFile(ctx, c, childSrc, childDst, entry); err != nil {
				return err
			}
		}
	}
	if perm := srcInfo.Mode().Perm(); perm != 0 {
		_ = c.Chmod(dstDir, perm)
	}
	return nil
}

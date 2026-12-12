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
	maxDirWalkDepth    = 64
	dirTransferWorkers = 4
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
	// Winsock reports connection resets with a different errno than ECONNRESET.
	const wsaECONNRESET = syscall.Errno(10054)
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		(runtime.GOOS == "windows" && errors.Is(err, wsaECONNRESET)) {
		return true
	}
	var statusErr *sftp.StatusError
	return errors.As(err, &statusErr) && statusErr != nil && statusErr.FxCode() == sftp.ErrSSHFxConnectionLost
}

// resetFileClientOnErr clears a dead SFTP subsystem client so subsequent operations reopen it cleanly.
func (s *Session) resetFileClientOnErr(c *sftp.Client, err error) {
	if c == nil || err == nil || s.closed.Load() {
		return
	}
	if !isSFTPConnectionBroken(err) {
		return
	}
	s.fileMu.Lock()
	if s.files == c {
		s.files = nil
	}
	s.fileMu.Unlock()
	_ = c.Close()
}

// RealPath resolves `.` or `~` or relative paths to the canonical remote absolute path.
func (s *Session) RealPath(dir string) (string, error) {
	c, err := s.fileClient()
	if err != nil {
		return "", err
	}
	if dir == "" || dir == "~" {
		dir = "."
	}
	resolved, err := c.RealPath(dir)
	if err != nil {
		s.resetFileClientOnErr(c, err)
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

// ListCanonical lists an absolute path already resolved and checked by the caller.
func (s *Session) ListCanonical(ctx context.Context, dir string) ([]Entry, error) {
	if !path.IsAbs(dir) {
		return nil, errors.New("远端目录必须是绝对路径")
	}
	listing, err := s.readDirectory(ctx, dir, listCanonicalDirectory)
	return listing.Entries, err
}

// BrowseDirectory returns READDIR attributes. The GUI sorts them and resolves a link only when opened.
func (s *Session) BrowseDirectory(ctx context.Context, dir string) (DirectoryListing, error) {
	return s.readDirectory(ctx, dir, browseDirectory)
}

func (s *Session) readDirectory(ctx context.Context, dir string, mode directoryMode) (DirectoryListing, error) {
	if err := ctx.Err(); err != nil {
		return DirectoryListing{}, err
	}
	c, err := s.fileClient()
	if err != nil {
		return DirectoryListing{}, err
	}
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
		if ctx.Err() == nil {
			s.resetFileClientOnErr(c, err)
		}
		return DirectoryListing{}, err
	}
	result := make([]Entry, 0, len(items))
	var linkIdxs []int
	for _, item := range items {
		name := item.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			continue
		}
		fullPath := path.Join(base, name)
		entry := directoryEntry(fullPath, item)
		if mode != browseDirectory && entry.IsSymlink {
			linkIdxs = append(linkIdxs, len(result))
		}
		result = append(result, entry)
	}
	if mode != browseDirectory {
		if err := runLeafOps(ctx, linkIdxs, func(idx int) error {
			entry := &result[idx]
			if target, err := c.Stat(entry.Path); err == nil {
				entry.IsDir = target.IsDir()
				entry.Size = target.Size()
			}
			return nil // Keep broken links in the listing.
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
}

func directoryEntry(fullPath string, item os.FileInfo) Entry {
	mode := item.Mode()
	return Entry{
		Name:      path.Base(fullPath),
		Path:      fullPath,
		IsDir:     item.IsDir(),
		IsSymlink: mode&os.ModeSymlink != 0,
		Size:      item.Size(),
		Mode:      uint32(mode.Perm()),
		Perm:      mode.String(),
		ModTime:   item.ModTime().Unix(),
	}
}

func (s *Session) ResolveFileLink(fullPath string) (Entry, error) {
	entry, err := s.StatEntry(fullPath)
	if err == nil {
		entry.IsSymlink = true
	}
	return entry, err
}

// StatEntry follows a selected link without reading its target or listing a directory.
func (s *Session) StatEntry(fullPath string) (Entry, error) {
	c, err := s.fileClient()
	if err != nil {
		return Entry{}, err
	}
	target, err := c.Stat(fullPath)
	if err != nil {
		s.resetFileClientOnErr(c, err)
		return Entry{}, err
	}
	return directoryEntry(fullPath, target), nil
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

// replaceRemote publishes a completed sibling file. A server without POSIX
// rename can only replace a file in steps, so retain the old contents until
// the final name is in place and report the recovery name on rollback failure.
func replaceRemote(c *sftp.Client, tmp, target string) error {
	if _, ok := c.HasExtension("posix-rename@openssh.com"); ok {
		err := c.PosixRename(tmp, target)
		var status *sftp.StatusError
		if !errors.As(err, &status) || status.FxCode() != sftp.ErrSSHFxOpUnsupported {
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

// pkg/sftp's default packet payload is 32 KiB. One packet never needs a pipeline.
const sftpPacketSize = 32 << 10

type transferProgress struct {
	ctx      context.Context
	total    int64
	done     int64
	lastEmit time.Time
	onProg   ProgressFunc
}

func (p *transferProgress) advance(n int) {
	p.done += int64(n)
	// Only the caller can report completion after closing and publishing the temporary file.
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
	// Limit in-flight writes on this exclusive temporary file. Other SFTP writes stay sequential.
	workers := min(int64(64), 1+(p.total-1)/sftpPacketSize)
	return dst.ReadFromWithConcurrency(reader, int(workers))
}

func (p *transferProgress) download(dst io.Writer, src *sftp.File) (int64, error) {
	writer := &progressWriter{p, dst}
	if p.total <= sftpPacketSize {
		// Stream to EOF so /proc virtual files (Size()==0) and live growing files transfer cleanly.
		return copyWithPool(writer, src)
	}
	return src.WriteTo(writer)
}

// Upload uploads a local regular file without overwriting existing remote targets (backward-compatible signature).
func (s *Session) Upload(local, remote string) error {
	return s.UploadFile(context.Background(), local, remote, false, nil)
}

// UploadFile uploads a local regular file to remote path with progress reporting and optional overwrite.
func (s *Session) UploadFile(ctx context.Context, localPath, remotePath string, overwrite bool, onProgress ProgressFunc) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return err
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
	if remotePath == "" || strings.HasSuffix(remotePath, "/") || strings.ContainsRune(remotePath, 0) {
		return errors.New("请输入远端目标文件名")
	}
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() {
		if ctx.Err() == nil {
			s.resetFileClientOnErr(c, err)
		}
	}()

	var preservePerm os.FileMode
	hasPreservePerm := false
	if !overwrite {
		if err = checkDestination(c.Lstat(remotePath)); err != nil {
			return err
		}
	} else if existingInfo, statErr := c.Lstat(remotePath); statErr == nil && existingInfo.Mode().IsRegular() {
		if perm := existingInfo.Mode().Perm(); perm != 0 {
			preservePerm = perm
			hasPreservePerm = true
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) && isSFTPConnectionBroken(statErr) {
		err = statErr
		return err
	}

	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(remotePath), ".shell-upload-"+hex.EncodeToString(id[:])+".part")
	dst, err := c.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = c.Remove(tmp)
		}
	}()

	if hasPreservePerm {
		if chmodErr := c.Chmod(tmp, preservePerm); chmodErr != nil {
			var stErr *sftp.StatusError
			if !errors.Is(chmodErr, sftp.ErrSSHFxOpUnsupported) && (!errors.As(chmodErr, &stErr) || stErr.FxCode() != sftp.ErrSSHFxOpUnsupported) {
				_ = dst.Close()
				err = fmt.Errorf("无法保留目标文件权限：%w", chmodErr)
				return err
			}
		}
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = dst.Close()
	})

	if onProgress != nil {
		onProgress(0, info.Size())
	}
	progress := &transferProgress{ctx: ctx, total: info.Size(), onProg: onProgress}
	n, copyErr := progress.upload(dst, src)
	stopped := stopCancel()
	closeErr := dst.Close()
	if ctx.Err() != nil {
		err = ctx.Err()
		return err
	}
	if copyErr != nil {
		err = copyErr
		return err
	}
	if closeErr != nil && stopped {
		err = closeErr
		return err
	}
	if n != info.Size() {
		err = errors.New("上传期间本地文件的大小发生变化")
		return err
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
}

// Download downloads a remote regular file without overwriting existing local targets (backward-compatible signature).
func (s *Session) Download(remote, local string) error {
	return s.DownloadFile(context.Background(), remote, local, false, nil)
}

// DownloadFile downloads a remote regular file with progress reporting and optional overwrite.
func (s *Session) DownloadFile(ctx context.Context, remotePath, localPath string, overwrite bool, onProgress ProgressFunc) error {
	return s.downloadFile(ctx, remotePath, localPath, overwrite, false, onProgress)
}

func (s *Session) downloadFile(ctx context.Context, remotePath, localPath string, overwrite, skipFsync bool, onProgress ProgressFunc) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if !overwrite {
		if err = checkDestination(os.Lstat(localPath)); err != nil {
			return err
		}
	}
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() {
		if ctx.Err() == nil {
			s.resetFileClientOnErr(c, err)
		}
	}()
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

	stopCancel := context.AfterFunc(ctx, func() {
		_ = src.Close()
	})

	if onProgress != nil {
		onProgress(0, info.Size())
	}
	progress := &transferProgress{ctx: ctx, total: info.Size(), onProg: onProgress}
	n, dlErr := progress.download(temp, src)
	stopCancel()
	if ctx.Err() != nil {
		_ = temp.Close()
		err = ctx.Err()
		return err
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
		err = closeErr
		return err
	}
	if ctx.Err() != nil {
		err = ctx.Err()
		return err
	}
	if err = publishDownloadMode(temp.Name(), localPath, overwrite); err != nil {
		return err
	}
	if onProgress != nil {
		finalTotal := info.Size()
		if n > finalTotal {
			finalTotal = n
		}
		onProgress(n, finalTotal)
	}
	return nil
}

func (s *Session) Mkdir(remoteDir string) (err error) {
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() { s.resetFileClientOnErr(c, err) }()
	if remoteDir == "" || strings.ContainsRune(remoteDir, 0) {
		return errors.New("请输入有效的目录路径")
	}
	err = c.MkdirAll(remoteDir)
	return err
}

func (s *Session) CreateEmptyFile(remotePath string) (err error) {
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() { s.resetFileClientOnErr(c, err) }()
	if remotePath == "" || strings.HasSuffix(remotePath, "/") || strings.ContainsRune(remotePath, 0) {
		return errors.New("请输入有效的文件路径")
	}
	f, err := c.OpenFile(remotePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	err = f.Close()
	return err
}

func (s *Session) Rename(oldPath, newPath string) (err error) {
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() { s.resetFileClientOnErr(c, err) }()
	if oldPath == "" || newPath == "" || strings.ContainsRune(oldPath, 0) || strings.ContainsRune(newPath, 0) {
		return errors.New("请输入有效的路径")
	}
	err = c.Rename(oldPath, newPath)
	return err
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

func (s *Session) Chmod(remotePath string, mode uint32) (err error) {
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() { s.resetFileClientOnErr(c, err) }()
	if mode > 0o7777 {
		return errors.New("权限值必须在 0000 到 7777 之间")
	}
	err = c.Chmod(remotePath, posixToFileMode(mode))
	return err
}

func (s *Session) Delete(targetPath string) error {
	return s.DeleteContext(context.Background(), targetPath)
}

// DeleteContext deletes a remote file, symlink, or directory tree while honoring context cancellation.
func (s *Session) DeleteContext(ctx context.Context, remotePath string) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() {
		if ctx.Err() == nil {
			s.resetFileClientOnErr(c, err)
		}
	}()
	cleaned := path.Clean(remotePath)
	if cleaned == "/" || cleaned == "." || cleaned == ".." || strings.ContainsRune(remotePath, 0) {
		return errors.New("禁止删除根目录或相对当前目录")
	}
	info, err := c.Lstat(cleaned)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		err = c.Remove(cleaned)
		return err
	}
	err = removeDirRecursive(ctx, c, cleaned, 0)
	return err
}

const sftpLeafOpWorkers = 8

func runLeafOps[T any](ctx context.Context, items []T, op func(T) error) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		if err := ctx.Err(); err != nil {
			return err
		}
		return op(items[0])
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var next atomic.Int64
	var errOnce sync.Once
	var firstErr error
	workers := min(sftpLeafOpWorkers, len(items))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if workCtx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= len(items) {
					return
				}
				if err := op(items[idx]); err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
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

func removeDirRecursive(ctx context.Context, c *sftp.Client, dir string, depth int) error {
	if depth > 64 {
		return errors.New("目录嵌套过深，已停止递归删除")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := c.ReadDirContext(ctx, dir)
	if err != nil {
		return err
	}
	var leaves []string
	var subdirs []string
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			continue
		}
		child := path.Join(dir, name)
		if entry.IsDir() && entry.Mode()&os.ModeSymlink == 0 {
			subdirs = append(subdirs, child)
		} else {
			leaves = append(leaves, child)
		}
	}
	if err := runLeafOps(ctx, leaves, c.Remove); err != nil {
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

const maxEditableFileSize = 4 << 20

// ReadText reads a UTF-8 text file up to 4 MiB for the built-in quick config editor.
func (s *Session) ReadText(remotePath string) (text string, err error) {
	c, err := s.fileClient()
	if err != nil {
		return "", err
	}
	defer func() { s.resetFileClientOnErr(c, err) }()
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
}

// A staged save must publish beside the final target to preserve links opened in the editor.
func editorTarget(c *sftp.Client, remotePath string, followLinks bool) (string, os.FileMode, error) {
	if remotePath == "" || strings.HasSuffix(remotePath, "/") || strings.ContainsRune(remotePath, 0) {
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
			target = dir + target // Keep ".." for the server to resolve across directory symlinks.
		}
		remotePath = target
	}
	return "", 0, errors.New("符号链接层级过深，请检查远端文件")
}

// WriteText publishes at the specified path and rejects a final symbolic link.
func (s *Session) WriteText(remotePath, content string) error {
	return s.writeText(remotePath, content, false)
}

// EditText saves to the same file the interactive editor opened through a link.
func (s *Session) EditText(remotePath, content string) error {
	return s.writeText(remotePath, content, true)
}

func (s *Session) writeText(remotePath, content string, followLinks bool) (err error) {
	if len(content) > maxEditableFileSize {
		return errors.New("文本内容超过 4 MiB 限制")
	}
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() { s.resetFileClientOnErr(c, err) }()
	remotePath, perm, err := editorTarget(c, remotePath, followLinks)
	if err != nil {
		return err
	}
	var id [12]byte
	if _, err = rand.Read(id[:]); err != nil {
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
	tmp := path.Join(canonicalDir, ".shell-edit-"+hex.EncodeToString(id[:])+".tmp")
	f, err := c.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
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
	err = replaceRemote(c, tmp, target)
	return err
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

// StatDetail inspects a remote path via Lstat and collects symlink target, octal mode, UID/GID, access time, and direct child count.
func (s *Session) StatDetail(remotePath string) (EntryDetail, error) {
	if remotePath == "" || strings.ContainsRune(remotePath, 0) {
		return EntryDetail{}, errors.New("请输入有效的远端路径")
	}
	c, err := s.fileClient()
	if err != nil {
		return EntryDetail{}, err
	}
	cleanPath := path.Clean(remotePath)
	if remotePath == "~" || remotePath == "." {
		if resolved, rpErr := c.RealPath("."); rpErr == nil && resolved != "" {
			cleanPath = resolved
		}
	}
	info, err := c.Lstat(cleanPath)
	if err != nil {
		s.resetFileClientOnErr(c, err)
		return EntryDetail{}, err
	}
	permBits := posixPermBits(info)
	detail := EntryDetail{
		Entry: directoryEntry(cleanPath, info),
		Octal: fmt.Sprintf("%04o", permBits),
	}
	if st, ok := info.Sys().(*sftp.FileStat); ok && st != nil {
		detail.UID = st.UID
		detail.GID = st.GID
		if st.Atime > 0 {
			detail.AccessTime = int64(st.Atime)
		}
	}
	if detail.IsSymlink {
		if target, linkErr := c.ReadLink(cleanPath); linkErr == nil {
			detail.LinkTarget = target
		}
	}
	if detail.IsDir && !detail.IsSymlink {
		if items, dirErr := c.ReadDir(cleanPath); dirErr == nil {
			count := 0
			for _, it := range items {
				name := it.Name()
				if name == "" || name == "." || name == ".." {
					continue
				}
				count++
			}
			detail.ItemCount = count
		}
	}
	return detail, nil
}

func isWindowsReservedName(name string) bool {
	return winfs.IsReservedName(name)
}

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

// UploadDir recursively uploads a local directory to remoteDir, skipping symlinks and reporting aggregate progress.
func (s *Session) UploadDir(ctx context.Context, localDir, remoteDir string, overwrite bool, onProgress func(done, total int64, currentItem string)) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	localDir = filepath.Clean(strings.TrimSpace(localDir))
	if localDir == "" || localDir == "." {
		return 0, errors.New("请输入有效的本地目录路径")
	}
	if remoteDir == "" || strings.ContainsRune(remoteDir, 0) {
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
	walkErr := filepath.WalkDir(localDir, func(curPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		rel, relErr := filepath.Rel(localDir, curPath)
		if relErr != nil {
			return relErr
		}
		if rel == "." {
			return nil
		}
		// Skip symlinks (both files and symlinked directories) to avoid cycles.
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
		depth := strings.Count(relSlash, "/") + 1
		if depth > maxDirWalkDepth {
			return errors.New("目录嵌套过深，已停止递归上传")
		}
		if d.IsDir() {
			dirs = append(dirs, relSlash)
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, localUploadItem{
			localPath: curPath,
			relPath:   relSlash,
			size:      info.Size(),
		})
		totalBytes += info.Size()
		return nil
	})
	if walkErr != nil {
		return 0, walkErr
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
		// WalkDir visits parents before children; try a single-RTT Mkdir first and fall back to MkdirAll on conflict/missing ancestor.
		if err := c.Mkdir(dirPath); err != nil {
			if err := c.MkdirAll(dirPath); err != nil {
				s.resetFileClientOnErr(c, err)
				return 0, err
			}
		}
	}

	return runDirTransferPool(
		ctx,
		files,
		totalBytes,
		func(item localUploadItem) (string, int64) { return item.relPath, item.size },
		func(workCtx context.Context, item localUploadItem, onProg ProgressFunc) error {
			return s.UploadFile(workCtx, item.localPath, path.Join(remoteDir, item.relPath), overwrite, onProg)
		},
		onProgress,
	)
}

func runDirTransferPool[T any](
	ctx context.Context,
	items []T,
	totalBytes int64,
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

	var aggBytes atomic.Int64
	var completed atomic.Int64
	var nextIdx atomic.Int64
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

	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	var errOnce sync.Once
	var firstErr error
	setErr := func(e error) {
		if e != nil {
			errOnce.Do(func() {
				firstErr = e
				cancelWork()
			})
		}
	}

	numWorkers := min(dirTransferWorkers, len(items))
	var wg sync.WaitGroup
	wg.Add(numWorkers)
	for range numWorkers {
		go func() {
			defer wg.Done()
			for {
				if workCtx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(items) {
					return
				}
				item := items[idx]
				relPath, size := itemInfo(item)
				emitProgress(relPath)
				var prevFileDone int64
				txErr := transfer(workCtx, item, func(fileDone, _ int64) {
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
				})
				if txErr != nil {
					setErr(txErr)
					return
				}
				if size > prevFileDone {
					aggBytes.Add(size - prevFileDone)
				}
				completed.Add(1)
				emitProgress(relPath)
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		if ctx.Err() != nil {
			return int(completed.Load()), ctx.Err()
		}
		return int(completed.Load()), firstErr
	}
	if ctx.Err() != nil {
		return int(completed.Load()), ctx.Err()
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
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Name() < items[j].Name()
	})
	localNames := make(map[string]bool, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := item.Name()
		if name == "." || name == ".." {
			continue
		}
		// Skip symlinks to avoid cycles or unexpected escapes.
		if !item.IsDir() && !item.Mode().IsRegular() {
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
			*files = append(*files, remoteDownloadItem{
				remotePath: childRemote,
				relPath:    childRel,
				size:       item.Size(),
			})
			*totalBytes += item.Size()
		}
	}
	return nil
}

// DownloadDir recursively downloads a remote directory to localDir, validating Windows filenames and reporting aggregate progress.
func (s *Session) DownloadDir(ctx context.Context, remoteDir, localDir string, overwrite bool, onProgress func(done, total int64, currentItem string)) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	localDir = filepath.Clean(strings.TrimSpace(localDir))
	if remoteDir == "" || strings.ContainsRune(remoteDir, 0) {
		return 0, errors.New("请输入有效的远端目录路径")
	}
	if localDir == "" || localDir == "." {
		return 0, errors.New("请输入有效的本地保存目录")
	}
	c, err := s.fileClient()
	if err != nil {
		return 0, err
	}
	var dirs []string
	var files []remoteDownloadItem
	var totalBytes int64
	if err := walkRemoteDir(ctx, c, path.Clean(remoteDir), "", 0, &dirs, &files, &totalBytes); err != nil {
		if ctx.Err() == nil {
			s.resetFileClientOnErr(c, err)
		}
		return 0, err
	}
	if err := ctx.Err(); err != nil {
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
	return runDirTransferPool(
		ctx,
		files,
		totalBytes,
		func(item remoteDownloadItem) (string, int64) { return item.relPath, item.size },
		func(workCtx context.Context, item remoteDownloadItem, onProg ProgressFunc) error {
			destPath := filepath.Join(localDir, filepath.FromSlash(item.relPath))
			if err := ensureWithinDir(localDir, destPath); err != nil {
				return err
			}
			return s.downloadFile(workCtx, item.remotePath, destPath, overwrite, skipFsync, onProg)
		},
		onProgress,
	)
}

// ChmodRecursive changes permissions on remotePath and optionally recursively across subdirectories (skipping symlinks).
func (s *Session) ChmodRecursive(ctx context.Context, remotePath string, mode uint32, recursive bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if remotePath == "" || strings.ContainsRune(remotePath, 0) {
		return errors.New("请输入有效的远端路径")
	}
	if mode > 0o7777 {
		return errors.New("权限值必须在 0000 到 7777 之间")
	}
	if !recursive {
		return s.Chmod(remotePath, mode)
	}
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	err = chmodRecursiveWalk(ctx, c, path.Clean(remotePath), posixToFileMode(mode), 0)
	if err != nil && ctx.Err() == nil {
		s.resetFileClientOnErr(c, err)
	}
	return err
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
	// Apply directory chmod before descending when read+exec are present, or after descending when restricting access.
	if perm&0o500 == 0o500 {
		if err := c.Chmod(target, perm); err != nil {
			return err
		}
	}
	entries, err := c.ReadDirContext(ctx, target)
	if err != nil {
		return err
	}
	var leaves []string
	var subdirs []string
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			continue
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			continue
		}
		child := path.Join(target, name)
		if entry.IsDir() {
			subdirs = append(subdirs, child)
		} else {
			leaves = append(leaves, child)
		}
	}
	if err := runLeafOps(ctx, leaves, func(p string) error { return c.Chmod(p, perm) }); err != nil {
		return err
	}
	for _, sub := range subdirs {
		if err := chmodRecursiveWalk(ctx, c, sub, perm, depth+1); err != nil {
			return err
		}
	}
	if perm&0o500 != 0o500 {
		if err := c.Chmod(target, perm); err != nil {
			return err
		}
	}
	return nil
}

func shellQuotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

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

// CopyRemote copies a remote file or directory (recursively, skipping symlink loops) to dstPath.
// When POSIX exec is available on the session, it first attempts a fast server-side copy before
// falling back to pipelined SFTP copy.
func (s *Session) CopyRemote(ctx context.Context, srcPath, dstPath string) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(srcPath) == "" || strings.TrimSpace(dstPath) == "" ||
		strings.ContainsRune(srcPath, 0) || strings.ContainsRune(dstPath, 0) {
		return errors.New("请输入有效的源路径和目标路径")
	}
	srcClean := path.Clean(srcPath)
	dstClean := path.Clean(dstPath)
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
	c, err := s.fileClient()
	if err != nil {
		return err
	}
	defer func() {
		if ctx.Err() == nil {
			s.resetFileClientOnErr(c, err)
		}
	}()
	srcInfo, err := c.Lstat(srcClean)
	if err != nil {
		return err
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		linkTarget, linkErr := c.ReadLink(srcClean)
		if linkErr != nil {
			err = linkErr
			return err
		}
		err = c.Symlink(linkTarget, dstClean)
		return err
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
		err = dstStatErr
		return err
	}

	// Fast server-side POSIX cp path (0 payload round-trips over WAN).
	if s.client != nil && !s.closed.Load() {
		if srcInfo.Mode().IsRegular() {
			if copied, copyErr := s.copyRemoteFileFast(ctx, c, srcClean, dstClean, dstInfo, dstStatErr); copied || copyErr != nil {
				err = copyErr
				return err
			}
		} else if errors.Is(dstStatErr, os.ErrNotExist) {
			cpCmd := "cp -R -P -p -- " + shellQuotePOSIX(srcClean) + " " + shellQuotePOSIX(dstClean)
			res, execErr := s.ExecDetailed(ctx, cpCmd, 4096)
			if ctx.Err() != nil {
				err = ctx.Err()
				return err
			}
			if execErr == nil && res.ExitCode == 0 {
				if _, verifyErr := c.Lstat(dstClean); verifyErr == nil {
					return nil
				} else if isSFTPConnectionBroken(verifyErr) {
					err = verifyErr
					return err
				}
			}
		}
	}

	if srcInfo.IsDir() {
		err = copyRemoteDir(ctx, c, srcClean, dstClean, srcInfo, 0)
	} else {
		err = copyRemoteFile(ctx, c, srcClean, dstClean, srcInfo)
	}
	return err
}

func (s *Session) copyRemoteFileFast(ctx context.Context, c *sftp.Client, src, dst string, dstInfo os.FileInfo, dstStatErr error) (copied bool, err error) {
	dstDir := path.Dir(dst)
	srcDir := path.Dir(src)
	dstParent, err := c.RealPath(dstDir)
	if err != nil {
		return false, err
	}
	srcParent := dstParent
	if srcDir != dstDir {
		srcParent, err = c.RealPath(srcDir)
		if err != nil {
			return false, err
		}
	}
	origDst := dst
	dst = path.Join(dstParent, path.Base(dst))
	src = path.Join(srcParent, path.Base(src))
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

	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return false, err
	}
	tmp := path.Join(dstParent, ".shell-copy-tmp-"+hex.EncodeToString(id[:]))
	f, err := c.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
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
	cmd := "cp -P -p -- " + shellQuotePOSIX(src) + " " + shellQuotePOSIX(tmp)
	res, execErr := s.ExecDetailed(ctx, cmd, 4096)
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
		err = c.PosixRename(tmp, dst)
		var status *sftp.StatusError
		if errors.As(err, &status) && status.FxCode() == sftp.ErrSSHFxOpUnsupported {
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

	var id [12]byte
	if _, err = rand.Read(id[:]); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(dstPath), ".shell-copy-"+hex.EncodeToString(id[:])+".tmp")
	dst, err := c.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = c.Remove(tmp)
		}
	}()

	stopCancel := context.AfterFunc(ctx, func() {
		_ = src.Close()
		_ = dst.Close()
	})
	_, copyErr := dst.ReadFromWithConcurrency(&ctxReader{ctx: ctx, r: src}, 32)
	stopped := stopCancel()
	closeErr := dst.Close()
	if ctx.Err() != nil {
		err = ctx.Err()
		return err
	}
	if copyErr != nil {
		err = copyErr
		return err
	}
	if closeErr != nil && stopped {
		err = closeErr
		return err
	}
	perm := srcInfo.Mode().Perm()
	if perm == 0 {
		perm = 0644
	}
	_ = c.Chmod(tmp, perm)
	err = replaceRemote(c, tmp, dstPath)
	return err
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
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			continue
		}
		// Skip symlinks inside copied directories to prevent symlink loops.
		if entry.Mode()&os.ModeSymlink != 0 {
			continue
		}
		childSrc := path.Join(srcDir, name)
		childDst := path.Join(dstDir, name)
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

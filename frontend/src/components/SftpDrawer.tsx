import React, { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowDownWideNarrow,
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  ArrowUpNarrowWide,
  ChevronRight,
  Eye,
  EyeOff,
  FilePlus,
  FileUp,
  Folder,
  FolderPlus,
  FolderSync,
  FolderUp,
  Home,
  Link2,
  RefreshCw,
  Search,
  Terminal,
  Upload,
  X,
} from 'lucide-react';
import type { RemoteEntry, SessionRecord } from '../types/shell';
import { copyToClipboard, errorMessage, getApi, onDesktopEvent } from '../lib/bridge';
import { useDismissibleLayer } from '../hooks/useDismissibleLayer';
import { useLatestRef } from '../hooks/useLatestRef';
import { formatBytes } from '../lib/utils';
import {
  basenameRemotePath,
  bitsToMode,
  getBookmarkStorageKey,
  joinRemotePath,
  modeToBits,
  modeToOctal,
  normalizeRemotePath,
  octalToMode,
  parentRemotePath,
  parseStoredBookmarks,
  pushNavHistory,
  resolveDestinationPath,
  sortRemoteEntries,
  stepNavHistory,
  suggestCopyName,
  type ChmodBits,
  type SftpNavHistory,
  type SftpSortDir,
  type SftpSortKey,
} from '../lib/sftpUtils';
import { Select } from './ui/Select';
import {
  SftpEntryList,
  type SftpBatchAction,
  type SftpEmptyAction,
  type SftpRowAction,
} from './SftpEntryList';
import { SftpTransferDock } from './sftp/SftpTransferDock';
import { SftpBookmarksPopover } from './sftp/SftpBookmarksPopover';
import { SftpActionModal, type ActionModalState } from './sftp/SftpActionModal';
import '../styles/sftp.css';

export interface SftpDrawerProps {
  session: SessionRecord;
  termCwd?: string;
  refreshToken?: number;
  onClose: () => void;
  onUpdateDir: (dir: string) => void;
  onCdInTerminal: (dir: string) => void;
  onInsertPathToTerminal?: (quotedPaths: string) => void;
  onEditFile: (remotePath: string) => void;
  onToast: (msg: string) => void;
}

const FOLLOW_TERM_CWD_KEY = 'shell:sftp:followTermCwd';

const SORT_OPTIONS = [
  { value: 'name', label: '按名称' },
  { value: 'size', label: '按大小' },
  { value: 'modTime', label: '按时间' },
  { value: 'type', label: '按类型' },
];

function dataTransferHasFiles(types: readonly string[] | DOMStringList | undefined): boolean {
  if (!types) return false;
  for (let i = 0; i < types.length; i++) {
    if (types[i] === 'Files') return true;
  }
  return false;
}

export const SftpDrawer: React.FC<SftpDrawerProps> = React.memo(({
  session,
  termCwd,
  refreshToken,
  onClose,
  onUpdateDir,
  onCdInTerminal,
  onInsertPathToTerminal,
  onEditFile,
  onToast,
}) => {
  const initialSessionDir = session.sftpDir || session.dir || '.';
  const [dir, setDir] = useState(initialSessionDir);
  const [pathInput, setPathInput] = useState(initialSessionDir);
  const [{ entries, byPath }, setListing] = useState(() => ({
    entries: [] as RemoteEntry[],
    byPath: new Map<string, RemoteEntry>(),
  }));
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState('');
  const [filter, setFilter] = useState('');
  const [showHidden, setShowHidden] = useState(false);
  const [sortBy, setSortBy] = useState<SftpSortKey>('name');
  const [sortDir, setSortDir] = useState<SftpSortDir>('asc');
  const deferredFilter = useDeferredValue(filter.trim().toLowerCase());
  const filterInputRef = useRef<HTMLInputElement>(null);
  const [dropActive, setDropActive] = useState(false);
  const [followTermCwd, setFollowTermCwd] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem(FOLLOW_TERM_CWD_KEY) === '1';
    } catch {
      return false;
    }
  });

  const [navHistory, setNavHistory] = useState<SftpNavHistory>({ stack: [], index: -1 });
  const currentDirRef = useRef(dir);
  const paneRef = useRef<HTMLElement>(null);
  const pathInputRef = useRef<HTMLInputElement>(null);

  const normalizedTermCwd = useMemo(() => {
    const raw = (termCwd ?? session.termCwd ?? '').trim();
    return raw ? normalizeRemotePath(raw) : '';
  }, [termCwd, session.termCwd]);
  const followTermCwdRef = useLatestRef(followTermCwd);
  const normalizedTermCwdRef = useLatestRef(normalizedTermCwd);
  const lastFollowedCwdRef = useRef('');
  const prevRefreshTokenRef = useRef(refreshToken);

  const bookmarkStorageKey = useMemo(
    () => getBookmarkStorageKey(session.profile.id || session.profile.host),
    [session.profile.id, session.profile.host],
  );
  const [bookmarksOpen, setBookmarksOpen] = useState(false);
  const [pinnedBookmarks, setPinnedBookmarks] = useState<string[]>(() => {
    try {
      return parseStoredBookmarks(window.localStorage.getItem(bookmarkStorageKey));
    } catch {
      return [];
    }
  });
  const breadcrumbsRef = useRef<HTMLDivElement>(null);

  const [selectedPaths, setSelectedPaths] = useState<Set<string>>(() => new Set());

  const [actionModal, setActionModal] = useState<ActionModalState>(null);
  const [modalBusy, setModalBusy] = useState(false);
  const [modalErr, setModalErr] = useState('');

  const openActionModal = useCallback((next: ActionModalState) => {
    setModalErr('');
    setActionModal(next);
  }, []);

  const closeActionModal = useCallback(() => {
    setModalErr('');
    setActionModal(null);
  }, []);

  const directoryRequest = useRef(0);
  const silentDirectoryRequest = useRef(0);
  const pendingDirectory = useRef('');
  const activationRequest = useRef(0);
  const statRequest = useRef(0);

  useEffect(() => {
    try {
      setPinnedBookmarks(parseStoredBookmarks(window.localStorage.getItem(bookmarkStorageKey)));
    } catch {
      setPinnedBookmarks([]);
    }
  }, [bookmarkStorageKey]);

  useDismissibleLayer(Boolean(actionModal && !modalBusy), closeActionModal, {
    closeOnResize: false,
    closeOnOutsideClick: false,
    closeOnWindowBlur: false,
    capture: true,
  });

  useEffect(() => {
    const el = breadcrumbsRef.current;
    if (el) {
      el.scrollLeft = el.scrollWidth;
    }
  }, [dir]);

  const loadDir = useCallback(
    async (
      target: string,
      options?: { afterMutation?: boolean; historyMode?: 'push' | 'replace' | 'none'; silent?: boolean },
    ) => {
      const normalizedTarget = target || '.';
      const afterMutation = options?.afterMutation ?? false;
      const historyMode = options?.historyMode ?? 'push';
      const silent = options?.silent ?? false;

      const pendingTarget = pendingDirectory.current;
      if (pendingTarget && (silent || (pendingTarget === normalizedTarget && !afterMutation))) return;
      const request = silent ? directoryRequest.current : ++directoryRequest.current;
      const silentRequest = silent ? ++silentDirectoryRequest.current : 0;
      const prevDir = currentDirRef.current;
      if (!silent) {
        pendingDirectory.current = normalizedTarget;
        setLoading(true);
        setErr('');
      }
      try {
        const { path: canonical, entries: list } = await getApi().BrowseDirectory(
          session.id,
          normalizedTarget,
        );
        if (request !== directoryRequest.current) return;
        if (silent) {
          if (
            silentRequest !== silentDirectoryRequest.current ||
            pendingDirectory.current ||
            currentDirRef.current !== prevDir ||
            canonical !== prevDir
          ) {
            return;
          }
        } else {
          currentDirRef.current = canonical;
          setDir(canonical);
          setPathInput(canonical);
          onUpdateDir(canonical);
          if (historyMode === 'push') {
            setNavHistory((prev) => pushNavHistory(prev, canonical));
          } else if (historyMode === 'replace') {
            setNavHistory({ stack: [canonical], index: 0 });
          }
        }

        const nextEntries = list || [];
        const dirChanged = canonical !== prevDir;
        const nextByPath = new Map<string, RemoteEntry>();
        for (const item of nextEntries) nextByPath.set(item.path, item);
        setListing({ entries: nextEntries, byPath: nextByPath });

        if (dirChanged) {
          setSelectedPaths(new Set());
          setFilter('');
        } else {
          setSelectedPaths((prev) => {
            if (prev.size === 0) return prev;
            const pruned = new Set<string>();
            prev.forEach((p) => {
              if (nextByPath.has(p)) pruned.add(p);
            });
            return pruned.size === prev.size ? prev : pruned;
          });
        }
      } catch (e) {
        if (!silent && request === directoryRequest.current) setErr(errorMessage(e));
      } finally {
        if (!silent && request === directoryRequest.current) {
          pendingDirectory.current = '';
          setLoading(false);
        }
      }
    },
    [session.id, onUpdateDir],
  );

  useEffect(() => {
    const targetCwd = followTermCwdRef.current && normalizedTermCwdRef.current && normalizedTermCwdRef.current !== '.'
      ? normalizedTermCwdRef.current
      : '';
    lastFollowedCwdRef.current = targetCwd;
    const initTarget = targetCwd || session.sftpDir || session.dir || '.';
    void loadDir(initTarget, { historyMode: 'replace', afterMutation: true });
    return () => {
      directoryRequest.current++;
      pendingDirectory.current = '';
    };
  }, [session.id]);

  useEffect(() => {
    if (!followTermCwd) {
      lastFollowedCwdRef.current = '';
      return;
    }
    if (!normalizedTermCwd || normalizedTermCwd === '.') return;
    if (normalizedTermCwd === lastFollowedCwdRef.current) return;
    lastFollowedCwdRef.current = normalizedTermCwd;
    if (normalizedTermCwd !== normalizeRemotePath(currentDirRef.current)) {
      void loadDir(normalizedTermCwd);
    }
  }, [followTermCwd, normalizedTermCwd, loadDir]);

  useEffect(() => {
    if (refreshToken === undefined || refreshToken === prevRefreshTokenRef.current) return;
    prevRefreshTokenRef.current = refreshToken;
    void loadDir(currentDirRef.current, { afterMutation: true, historyMode: 'none', silent: true });
  }, [refreshToken, loadDir]);

  useEffect(() => {
    if (!dropActive) return;
    const clear = () => setDropActive(false);
    window.addEventListener('dragend', clear);
    window.addEventListener('blur', clear);
    return () => {
      window.removeEventListener('dragend', clear);
      window.removeEventListener('blur', clear);
    };
  }, [dropActive]);

  useEffect(() => {
    const off = onDesktopEvent<[{ x?: number; y?: number; paths: string[] }]>(
      'shell:filedrop',
      async (payload) => {
        if (!payload?.paths?.length) return;
        if (document.querySelector('.modal-backdrop, dialog[open]')) {
          setDropActive(false);
          return;
        }
        const paneEl = paneRef.current ?? document.getElementById('filesPane');
        if (
          paneEl &&
          typeof payload.x === 'number' &&
          typeof payload.y === 'number' &&
          Number.isFinite(payload.x) &&
          Number.isFinite(payload.y)
        ) {
          const rect = paneEl.getBoundingClientRect();
          if (
            payload.x < rect.left ||
            payload.x > rect.right ||
            payload.y < rect.top ||
            payload.y > rect.bottom
          ) {
            setDropActive(false);
            return;
          }
        }
        const request = directoryRequest.current;
        const targetDir = currentDirRef.current;
        setDropActive(false);
        try {
          const done = await getApi().UploadLocalPaths(session.id, targetDir, payload.paths, true);
          if (done?.length) {
            onToast(`已上传 ${done.length} 项`);
            if (request === directoryRequest.current) {
              void loadDir(targetDir, { afterMutation: true, historyMode: 'none' });
            }
          }
        } catch (e) {
          setErr(errorMessage(e));
        }
      },
    );
    return off;
  }, [session.id, loadDir, onToast]);

  const canGoBack = navHistory.index > 0;
  const canGoForward = navHistory.index >= 0 && navHistory.index < navHistory.stack.length - 1;

  const handleHistoryBack = useCallback(() => {
    const step = stepNavHistory(navHistory, -1);
    if (!step.path) return;
    setNavHistory(step.history);
    void loadDir(step.path, { afterMutation: true, historyMode: 'none' });
  }, [navHistory, loadDir]);

  const handleHistoryForward = useCallback(() => {
    const step = stepNavHistory(navHistory, 1);
    if (!step.path) return;
    setNavHistory(step.history);
    void loadDir(step.path, { afterMutation: true, historyMode: 'none' });
  }, [navHistory, loadDir]);

  const handleGoParent = useCallback(() => {
    const target = parentRemotePath(currentDirRef.current);
    if (target !== currentDirRef.current) {
      void loadDir(target);
    }
  }, [loadDir]);

  const handleRefresh = useCallback(() => {
    void loadDir(currentDirRef.current, { historyMode: 'none' });
  }, [loadDir]);

  const persistBookmarks = (next: string[]) => {
    setPinnedBookmarks(next);
    try {
      window.localStorage.setItem(bookmarkStorageKey, JSON.stringify(next));
    } catch {
      // Ignore storage write errors.
    }
  };

  const normalizedDir = normalizeRemotePath(dir);
  const isCurrentPinned = pinnedBookmarks.includes(normalizedDir);
  const canSyncTermCwd = Boolean(
    normalizedTermCwd && normalizedTermCwd !== '.' && normalizedTermCwd !== normalizedDir,
  );

  const toggleFollowTermCwd = () => {
    setFollowTermCwd((prev) => {
      const next = !prev;
      try {
        window.localStorage.setItem(FOLLOW_TERM_CWD_KEY, next ? '1' : '0');
      } catch {
        // Ignore storage write errors.
      }
      onToast(next ? '已开启跟随终端目录' : '已关闭跟随终端目录');
      return next;
    });
  };

  const togglePinCurrentDir = () => {
    if (!normalizedDir || normalizedDir === '.') return;
    if (isCurrentPinned) {
      persistBookmarks(pinnedBookmarks.filter((p) => p !== normalizedDir));
      onToast('已取消收藏当前目录');
    } else {
      persistBookmarks([normalizedDir, ...pinnedBookmarks.filter((p) => p !== normalizedDir)].slice(0, 24));
      onToast('已收藏当前目录');
    }
  };

  const removeBookmark = (pathToRemove: string) => {
    persistBookmarks(pinnedBookmarks.filter((p) => p !== pathToRemove));
  };

  const breadcrumbs = useMemo(() => {
    if (!dir || dir === '.') return [{ label: '~', path: '.' }];
    if (dir === '/') return [{ label: '/', path: '/' }];
    const parts = dir.split('/').filter(Boolean);
    const out = [{ label: '/', path: '/' }];
    let acc = '';
    for (const part of parts) {
      acc += `/${part}`;
      out.push({ label: part, path: acc });
    }
    return out;
  }, [dir]);

  const sortedEntries = useMemo(
    () => sortRemoteEntries(entries, sortBy, sortDir),
    [entries, sortBy, sortDir],
  );

  const matches = useCallback(
    (entry: RemoteEntry) =>
      (showHidden || !entry.name.startsWith('.')) &&
      (!deferredFilter || entry.name.toLowerCase().includes(deferredFilter)),
    [showHidden, deferredFilter],
  );
  const { visibleEntries, dirs } = useMemo(() => {
    const visibleEntries = showHidden && !deferredFilter ? sortedEntries : sortedEntries.filter(matches);
    const firstFile = visibleEntries.findIndex((entry) => !entry.isDir);
    return { visibleEntries, dirs: firstFile < 0 ? visibleEntries.length : firstFile };
  }, [sortedEntries, showHidden, deferredFilter, matches]);
  const summary = `${dirs} 目录 · ${visibleEntries.length - dirs} 文件`;

  const resetScrollKey = `${dir}\0${deferredFilter}\0${sortBy}\0${sortDir}\0${showHidden ? '1' : '0'}`;

  const { selectedVisibleEntries, selectedBytes } = useMemo(() => {
    const selectedVisibleEntries: RemoteEntry[] = [];
    let selectedBytes = 0;
    for (const path of selectedPaths) {
      const entry = byPath.get(path);
      if (!entry || !matches(entry)) continue;
      selectedVisibleEntries.push(entry);
      if (!entry.isDir && !entry.isSymlink) selectedBytes += entry.size;
    }
    return { selectedVisibleEntries, selectedBytes };
  }, [byPath, selectedPaths, matches]);

  const handleUploadFiles = useCallback(async () => {
    const request = directoryRequest.current;
    const targetDir = currentDirRef.current;
    try {
      const paths = await getApi().PickUploadFiles();
      if (!paths?.length || request !== directoryRequest.current) return;
      const done = await getApi().UploadLocalPaths(session.id, targetDir, paths, true);
      if (done?.length) {
        onToast(`已上传 ${done.length} 个文件`);
        if (request === directoryRequest.current) {
          void loadDir(targetDir, { afterMutation: true, historyMode: 'none' });
        }
      }
    } catch (e) {
      setErr(errorMessage(e));
    }
  }, [session.id, loadDir, onToast]);

  const handleUploadFolder = useCallback(async () => {
    const request = directoryRequest.current;
    const targetDir = currentDirRef.current;
    try {
      const folder = await getApi().PickUploadFolder();
      if (!folder || request !== directoryRequest.current) return;
      const done = await getApi().UploadLocalPaths(session.id, targetDir, [folder], true);
      if (done?.length) {
        onToast(`已上传文件夹：${basenameRemotePath(done[0])}`);
      } else {
        onToast('已上传文件夹');
      }
      if (request === directoryRequest.current) {
        void loadDir(targetDir, { afterMutation: true, historyMode: 'none' });
      }
    } catch (e) {
      setErr(errorMessage(e));
    }
  }, [session.id, loadDir, onToast]);

  const openPropertiesModal = useCallback(
    (entry: RemoteEntry) => {
      const reqId = ++statRequest.current;
      openActionModal({ kind: 'properties', entry, loading: true, detail: null, error: '' });
      void getApi()
        .StatRemote(session.id, entry.path)
        .then((detail) => {
          if (reqId !== statRequest.current) return;
          setActionModal((prev) =>
            prev && prev.kind === 'properties' && prev.entry.path === entry.path
              ? { ...prev, loading: false, detail, error: '' }
              : prev,
          );
        })
        .catch((e) => {
          if (reqId !== statRequest.current) return;
          setActionModal((prev) =>
            prev && prev.kind === 'properties' && prev.entry.path === entry.path
              ? { ...prev, loading: false, detail: null, error: errorMessage(e) }
              : prev,
          );
        });
    },
    [session.id, openActionModal],
  );

  const openChmodModal = useCallback(
    (targets: RemoteEntry[]) => {
      if (!targets.length) return;
      const baseMode = (targets[0].mode || 0o644) & 0o7777;
      openActionModal({
        kind: 'chmod',
        entries: targets,
        mode: baseMode,
        octal: modeToOctal(baseMode),
        recursive: false,
      });
    },
    [openActionModal],
  );

  const rowActionRef = useLatestRef(async (action: SftpRowAction, entry: RemoteEntry) => {
    setErr('');
    try {
      switch (action) {
        case 'copyPath': {
          await copyToClipboard(entry.path);
          onToast('已复制远端路径');
          return;
        }
        case 'cd': {
          onCdInTerminal(entry.isDir ? entry.path : parentRemotePath(entry.path));
          return;
        }
        case 'duplicate': {
          const suggested = suggestCopyName(
            entry.name,
            entry.isDir,
            entries.map((item) => item.name),
          );
          openActionModal({ kind: 'copy', entry, value: suggested });
          return;
        }
        case 'rename': {
          openActionModal({ kind: 'rename', entry, value: entry.name });
          return;
        }
        case 'chmod': {
          openChmodModal([entry]);
          return;
        }
        case 'properties': {
          openPropertiesModal(entry);
          return;
        }
        case 'delete': {
          openActionModal({ kind: 'delete', entries: [entry] });
          return;
        }
        case 'open':
        case 'edit':
        case 'download':
          break;
      }

      const request = directoryRequest.current;
      const activation = ++activationRequest.current;
      const target = entry.isSymlink ? await getApi().ResolveFileLink(session.id, entry.path) : entry;
      if (request !== directoryRequest.current || activation !== activationRequest.current) return;

      if (target.isDir) {
        if (action === 'download') {
          const saved = await getApi().DownloadDirectory(session.id, entry.path);
          if (saved) onToast(`已下载文件夹：${entry.name}`);
        } else {
          void loadDir(entry.path);
        }
      } else if (action === 'download') {
        const saved = await getApi().DownloadFile(session.id, entry.path, true);
        if (saved) onToast(`已下载：${entry.name}`);
      } else {
        onEditFile(entry.path);
      }
    } catch (e) {
      setErr(errorMessage(e));
    }
  });

  const handleRowAction = useCallback(
    (action: SftpRowAction, entry: RemoteEntry) => {
      void rowActionRef.current(action, entry);
    },
    [rowActionRef],
  );

  const batchActionRef = useLatestRef(async (action: SftpBatchAction, items: RemoteEntry[]) => {
    if (!items.length) return;
    setErr('');
    try {
      switch (action) {
        case 'batchDownload': {
          const savedDir = await getApi().BatchDownloadRemote(
            session.id,
            items.map((item) => item.path),
          );
          if (savedDir) onToast(`已批量下载 ${items.length} 项`);
          return;
        }
        case 'batchChmod': {
          openChmodModal(items);
          return;
        }
        case 'batchCopyPaths': {
          await copyToClipboard(items.map((item) => item.path).join('\n'));
          onToast(`已复制 ${items.length} 条远端路径`);
          return;
        }
        case 'batchDelete': {
          openActionModal({ kind: 'delete', entries: items });
          return;
        }
      }
    } catch (e) {
      setErr(errorMessage(e));
    }
  });

  const handleBatchAction = useCallback(
    (action: SftpBatchAction, items: RemoteEntry[]) => {
      void batchActionRef.current(action, items);
    },
    [batchActionRef],
  );

  const handleEmptyAction = useCallback(
    (action: SftpEmptyAction) => {
      switch (action) {
        case 'uploadFiles':
          void handleUploadFiles();
          break;
        case 'uploadFolder':
          void handleUploadFolder();
          break;
        case 'newFile':
          openActionModal({ kind: 'newfile', value: '', openAfterCreate: true });
          break;
        case 'newFolder':
          openActionModal({ kind: 'mkdir', value: '' });
          break;
        case 'refresh':
          handleRefresh();
          break;
        case 'cdCurrent':
          onCdInTerminal(currentDirRef.current);
          break;
      }
    },
    [handleUploadFiles, handleUploadFolder, handleRefresh, onCdInTerminal, openActionModal],
  );

  const submitAction = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!actionModal || actionModal.kind === 'properties' || modalBusy) return;
    const request = directoryRequest.current;
    const targetDir = currentDirRef.current;
    const api = getApi();

    setModalBusy(true);
    setModalErr('');
    try {
      if (actionModal.kind === 'mkdir') {
        const name = actionModal.value;
        if (!name.trim()) return;
        const target = joinRemotePath(targetDir, name);
        await api.MakeDir(session.id, target);
        onToast(`已创建文件夹 ${name}`);
      } else if (actionModal.kind === 'newfile') {
        const name = actionModal.value;
        if (!name.trim()) return;
        const target = joinRemotePath(targetDir, name);
        await api.CreateRemoteFile(session.id, target);
        onToast(`已创建文件 ${name}`);
        const shouldOpen = actionModal.openAfterCreate;
        closeActionModal();
        if (request === directoryRequest.current) {
          void loadDir(targetDir, { afterMutation: true, historyMode: 'none' });
        }
        if (shouldOpen) {
          onEditFile(target);
        }
        return;
      } else if (actionModal.kind === 'rename') {
        const rawInput = actionModal.value;
        if (!rawInput.trim()) return;
        const nextPath = resolveDestinationPath(actionModal.entry.path, rawInput);
        if (nextPath === actionModal.entry.path) {
          closeActionModal();
          return;
        }
        await api.RenameRemote(session.id, actionModal.entry.path, nextPath);
        onToast(rawInput.includes('/') ? `已移动到 ${nextPath}` : `已重命名为 ${rawInput}`);
      } else if (actionModal.kind === 'copy') {
        const rawInput = actionModal.value;
        if (!rawInput.trim()) return;
        const dstPath = resolveDestinationPath(actionModal.entry.path, rawInput);
        if (dstPath === actionModal.entry.path) {
          setModalErr('目标路径不能与源路径相同');
          return;
        }
        await api.CopyRemote(session.id, actionModal.entry.path, dstPath);
        onToast(`已创建副本 ${rawInput}`);
      } else if (actionModal.kind === 'chmod') {
        const parsed = octalToMode(actionModal.octal);
        if (parsed === null) {
          setModalErr('请输入有效的 3~4 位八进制权限，例如 755 或 644');
          return;
        }
        let succeededCount = 0;
        try {
          for (const item of actionModal.entries) {
            if (actionModal.recursive && item.isDir) {
              await api.ChmodRemoteRecursive(session.id, item.path, parsed, true);
            } else {
              await api.ChmodRemote(session.id, item.path, parsed);
            }
            succeededCount++;
          }
        } catch (chmodErr) {
          if (succeededCount > 0 && request === directoryRequest.current) {
            void loadDir(targetDir, { afterMutation: true, historyMode: 'none' });
          }
          throw chmodErr;
        }
        onToast(
          actionModal.entries.length > 1
            ? `已更新 ${actionModal.entries.length} 项权限为 ${modeToOctal(parsed)}`
            : `权限已更新为 ${modeToOctal(parsed)}`,
        );
      } else if (actionModal.kind === 'delete') {
        if (actionModal.entries.length === 1) {
          await api.DeleteRemote(session.id, actionModal.entries[0].path);
          onToast(`已删除 ${actionModal.entries[0].name}`);
        } else {
          const deleted = await api.DeleteRemoteBatch(
            session.id,
            actionModal.entries.map((item) => item.path),
          );
          onToast(`已删除 ${deleted} 项`);
        }
        setSelectedPaths(new Set());
      }

      closeActionModal();
      if (request === directoryRequest.current) {
        void loadDir(targetDir, { afterMutation: true, historyMode: 'none' });
      }
    } catch (ex) {
      setModalErr(errorMessage(ex));
    } finally {
      setModalBusy(false);
    }
  };

  const handleDrawerKeyDown = (e: React.KeyboardEvent<HTMLElement>) => {
    if (actionModal || e.nativeEvent.isComposing || e.defaultPrevented) return;
    if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'l') {
      e.preventDefault();
      e.stopPropagation();
      pathInputRef.current?.focus();
      pathInputRef.current?.select();
    } else if (e.altKey && e.key === 'ArrowLeft') {
      e.preventDefault();
      handleHistoryBack();
    } else if (e.altKey && e.key === 'ArrowRight') {
      e.preventDefault();
      handleHistoryForward();
    } else if (e.key === 'F5') {
      e.preventDefault();
      handleRefresh();
    }
  };

  const handleRevealLocalPath = useCallback(async (localPath: string) => {
    try {
      await getApi().RevealLocalPath(localPath);
    } catch (e) {
      setErr(errorMessage(e));
    }
  }, []);

  const toggleChmodBit = (who: keyof ChmodBits, bit: 'r' | 'w' | 'x') => {
    setModalErr('');
    setActionModal((prev) => {
      if (!prev || prev.kind !== 'chmod') return prev;
      const nextBits = modeToBits(prev.mode);
      nextBits[who] = { ...nextBits[who], [bit]: !nextBits[who][bit] };
      const nextMode = bitsToMode(nextBits, prev.mode & 0o7000);
      return {
        ...prev,
        mode: nextMode,
        octal: modeToOctal(nextMode),
      };
    });
  };

  return (
    <section
      ref={paneRef}
      id="filesPane"
      className="right-drawer sftp-drawer"
      style={{
        ['--wails-drop-target' as string]: 'drop',
      }}
      aria-label="SFTP 远程文件"
      onKeyDown={handleDrawerKeyDown}
      onDragOver={(e) => {
        if (!dataTransferHasFiles(e.dataTransfer?.types)) return;
        e.preventDefault();
        if (!dropActive) setDropActive(true);
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) {
          setDropActive(false);
        }
      }}
      onDrop={(e) => {
        e.preventDefault();
        setDropActive(false);
      }}
    >
      <div className="sftp-header">
        <div className="sftp-header-title" title="远程文件 (SFTP)">
          <Folder size={15} strokeWidth={1.8} />
          <span>远程文件</span>
        </div>
        <div className="sftp-header-actions">
          {canSyncTermCwd && (
            <button
              type="button"
              className="sftp-tool-btn"
              title={`同步当前终端目录 (${normalizedTermCwd})`}
              aria-label="同步当前终端目录"
              onClick={() => void loadDir(normalizedTermCwd)}
            >
              <FolderSync size={14} />
            </button>
          )}
          <button
            type="button"
            className={`sftp-tool-btn ${followTermCwd ? 'active' : ''}`}
            title={followTermCwd ? '跟随终端目录（已开启）' : '跟随终端目录'}
            aria-label="跟随终端目录"
            aria-pressed={followTermCwd}
            onClick={toggleFollowTermCwd}
          >
            <Link2 size={14} />
          </button>
          <button
            type="button"
            className="sftp-tool-btn"
            title="在终端 cd 到此目录"
            aria-label="在终端 cd 到此目录"
            onClick={() => onCdInTerminal(dir)}
          >
            <Terminal size={14} />
          </button>
          <button
            type="button"
            className="sftp-tool-btn"
            title="上传文件"
            aria-label="上传文件"
            onClick={() => void handleUploadFiles()}
          >
            <FileUp size={14} />
          </button>
          <button
            type="button"
            className="sftp-tool-btn"
            title="上传文件夹"
            aria-label="上传文件夹"
            onClick={() => void handleUploadFolder()}
          >
            <FolderUp size={14} />
          </button>
          <button
            type="button"
            className="sftp-tool-btn"
            title="新建文件夹"
            aria-label="新建文件夹"
            onClick={() => openActionModal({ kind: 'mkdir', value: '' })}
          >
            <FolderPlus size={14} />
          </button>
          <button
            type="button"
            className="sftp-tool-btn"
            title="新建文件"
            aria-label="新建文件"
            onClick={() => openActionModal({ kind: 'newfile', value: '', openAfterCreate: true })}
          >
            <FilePlus size={14} />
          </button>
          <span className="sftp-header-sep" aria-hidden="true" />
          <button
            type="button"
            className="sftp-tool-btn"
            title="关闭"
            aria-label="关闭"
            onClick={onClose}
          >
            <X size={14} />
          </button>
        </div>
      </div>

      <div className="sftp-toolbar-pro">
        <form
          className="sftp-nav-row"
          onSubmit={(e) => {
            e.preventDefault();
            void loadDir(pathInput);
          }}
        >
          <div className="sftp-nav-cluster">
            <button
              type="button"
              className="sftp-nav-btn"
              title="后退 (Alt+←)"
              aria-label="后退"
              disabled={!canGoBack}
              onClick={handleHistoryBack}
            >
              <ArrowLeft size={13} />
            </button>
            <button
              type="button"
              className="sftp-nav-btn"
              title="前进 (Alt+→)"
              aria-label="前进"
              disabled={!canGoForward}
              onClick={handleHistoryForward}
            >
              <ArrowRight size={13} />
            </button>
            <button
              type="button"
              className="sftp-nav-btn"
              title="上一级 (Backspace)"
              aria-label="上一级"
              disabled={dir === '/'}
              onClick={handleGoParent}
            >
              <ArrowUp size={13} />
            </button>
            <button
              type="button"
              className="sftp-nav-btn"
              title="主目录 (~)"
              aria-label="主目录"
              onClick={() => void loadDir('.')}
            >
              <Home size={13} />
            </button>
            <SftpBookmarksPopover
              open={bookmarksOpen}
              onOpenChange={setBookmarksOpen}
              normalizedDir={normalizedDir}
              isCurrentPinned={isCurrentPinned}
              pinnedBookmarks={pinnedBookmarks}
              onTogglePinCurrent={togglePinCurrentDir}
              onRemoveBookmark={removeBookmark}
              onNavigate={(target) => void loadDir(target)}
            />
          </div>

          <input
            ref={pathInputRef}
            className="input input-sm mono sftp-path-input"
            value={pathInput}
            onChange={(e) => setPathInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Escape') {
                e.preventDefault();
                e.stopPropagation();
                setPathInput(dir);
                e.currentTarget.blur();
              }
            }}
            aria-label="远程路径"
          />

          <button
            type="button"
            className="sftp-nav-btn"
            title="刷新 (F5)"
            aria-label="刷新"
            onClick={handleRefresh}
          >
            <RefreshCw size={13} className={loading ? 'spin' : ''} />
          </button>
        </form>

        <div className="sftp-breadcrumbs" ref={breadcrumbsRef}>
          {breadcrumbs.map((c, idx) => (
            <React.Fragment key={c.path}>
              {idx > 0 && <ChevronRight size={11} style={{ color: 'var(--ink-tertiary)', flexShrink: 0 }} />}
              <button
                type="button"
                className={`crumb-btn ${idx === breadcrumbs.length - 1 ? 'current' : ''}`}
                onClick={() => void loadDir(c.path)}
              >
                {c.label}
              </button>
            </React.Fragment>
          ))}
        </div>

        <div className="sftp-filter-row">
          <div className="sftp-search-box">
            <Search size={12} className="sftp-search-icon" />
            <input
              ref={filterInputRef}
              className="input input-sm sftp-search-input"
              placeholder="筛选当前目录…"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Escape') {
                  e.preventDefault();
                  e.stopPropagation();
                  if (filter) {
                    setFilter('');
                  } else {
                    e.currentTarget.blur();
                  }
                }
              }}
              aria-label="筛选当前目录"
            />
            {filter && (
              <button
                type="button"
                className="sftp-search-clear"
                title="清空筛选"
                aria-label="清空筛选"
                onClick={() => {
                  setFilter('');
                  filterInputRef.current?.focus();
                }}
              >
                <X size={11.5} />
              </button>
            )}
          </div>

          <Select
            size="sm"
            className="sftp-sort-select"
            value={sortBy}
            onValueChange={(val) => setSortBy(val as SftpSortKey)}
            options={SORT_OPTIONS}
            ariaLabel="排序方式"
          />

          <button
            type="button"
            className="sftp-nav-btn"
            title={sortDir === 'asc' ? '当前升序（点击切换降序）' : '当前降序（点击切换升序）'}
            aria-label={sortDir === 'asc' ? '切换为降序' : '切换为升序'}
            onClick={() => setSortDir((d) => (d === 'asc' ? 'desc' : 'asc'))}
          >
            {sortDir === 'asc' ? <ArrowUpNarrowWide size={13.5} /> : <ArrowDownWideNarrow size={13.5} />}
          </button>

          <button
            type="button"
            className={`sftp-nav-btn ${showHidden ? 'active' : ''}`}
            title={showHidden ? '隐藏点文件' : '显示隐藏文件'}
            aria-label={showHidden ? '隐藏点文件' : '显示隐藏文件'}
            onClick={() => setShowHidden((v) => !v)}
          >
            {showHidden ? <Eye size={13.5} /> : <EyeOff size={13.5} />}
          </button>
        </div>

        {err && (
          <div className="sftp-err-banner" role="alert">
            <span>{err}</span>
            <button
              type="button"
              className="sftp-err-close"
              aria-label="关闭错误提示"
              onClick={() => setErr('')}
            >
              <X size={12} />
            </button>
          </div>
        )}
      </div>

      <SftpEntryList
        entries={visibleEntries}
        busy={loading && entries.length === 0}
        filtered={Boolean(deferredFilter)}
        resetScrollKey={resetScrollKey}
        selectedPaths={selectedPaths}
        selectedEntries={selectedVisibleEntries}
        onSelectedPathsChange={setSelectedPaths}
        onRowAction={handleRowAction}
        onBatchAction={handleBatchAction}
        onEmptyAction={handleEmptyAction}
        onGoParent={handleGoParent}
        onInsertPathToTerminal={onInsertPathToTerminal}
      />

      <SftpTransferDock
        sessionId={session.id}
        onRevealLocalPath={handleRevealLocalPath}
      />

      <div className="sftp-footer tabular" title={summary}>
        <span className="tabular">
          {visibleEntries.length} 项
          {entries.length !== visibleEntries.length ? ` / 共 ${entries.length} 项` : ''}
        </span>
        {selectedVisibleEntries.length ? (
          <span className="sftp-footer-pill">
            已选 {selectedVisibleEntries.length} 项
            {selectedBytes > 0 ? ` · ${formatBytes(selectedBytes)}` : ''}
          </span>
        ) : <span>{summary}</span>}
      </div>

      {dropActive && (
        <div className="drop-overlay">
          <Upload size={26} />
          <span>松开即可上传文件或文件夹到当前目录</span>
        </div>
      )}

      <SftpActionModal
        modal={actionModal}
        busy={modalBusy}
        error={modalErr}
        onClearError={() => setModalErr('')}
        onChange={openActionModal}
        onToggleChmodBit={toggleChmodBit}
        onOpenChmod={openChmodModal}
        onRetryProperties={openPropertiesModal}
        onClose={closeActionModal}
        onSubmit={submitAction}
        onToast={onToast}
      />
    </section>
  );
});

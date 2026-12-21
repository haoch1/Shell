import React, {
  memo,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { defaultRangeExtractor, useVirtualizer, type Range } from '@tanstack/react-virtual';
import {
  Copy,
  CopyPlus,
  CornerDownRight,
  Download,
  File,
  FileArchive,
  FileCode2,
  FileCog,
  FileImage,
  FilePlus,
  FileTerminal,
  FileText,
  FileUp,
  Folder,
  FolderOpen,
  FolderPlus,
  FolderUp,
  Info,
  KeyRound,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  ScrollText,
  Shield,
  Terminal,
  Trash2,
  X,
} from 'lucide-react';
import type { RemoteEntry } from '../types/shell';
import { formatBytes, formatModTime, shellQuoteArg } from '../lib/utils';
import { classifyFileKind, getFileKindToneClass, type FileKind } from '../lib/sftpUtils';
import { useLatestRef } from '../hooks/useLatestRef';
import { ContextMenu, type ContextMenuItem } from './ui/ContextMenu';

export type SftpRowAction =
  | 'open'
  | 'edit'
  | 'download'
  | 'cd'
  | 'copyPath'
  | 'duplicate'
  | 'rename'
  | 'chmod'
  | 'properties'
  | 'delete';

export type SftpBatchAction =
  | 'batchDownload'
  | 'batchChmod'
  | 'batchCopyPaths'
  | 'batchDelete';

export type SftpEmptyAction =
  | 'uploadFiles'
  | 'uploadFolder'
  | 'newFile'
  | 'newFolder'
  | 'refresh'
  | 'cdCurrent';

export interface SftpEntryListProps {
  entries: RemoteEntry[];
  busy: boolean;
  filtered: boolean;
  resetScrollKey?: string;
  selectedPaths: ReadonlySet<string>;
  selectedEntries: RemoteEntry[];
  onSelectedPathsChange: (next: Set<string>) => void;
  onRowAction: (action: SftpRowAction, entry: RemoteEntry) => void;
  onBatchAction: (action: SftpBatchAction, entries: RemoteEntry[]) => void;
  onEmptyAction: (action: SftpEmptyAction) => void;
  onGoParent: () => void;
  onInsertPathToTerminal?: (quotedPaths: string) => void;
}

type ContextMenuState =
  | null
  | { kind: 'single'; x: number; y: number; entry: RemoteEntry }
  | { kind: 'multi'; x: number; y: number; entries: RemoteEntry[] }
  | { kind: 'empty'; x: number; y: number };

const ROW_HEIGHT = 46;
const estimateSize = () => ROW_HEIGHT;

export function EntryKindIcon({
  name,
  isDir,
  isSymlink,
  size = 15,
}: {
  name: string;
  isDir: boolean;
  isSymlink: boolean;
  size?: number;
}) {
  const kind: FileKind = classifyFileKind(name, isDir, isSymlink);
  const className = `sftp-row-icon ${getFileKindToneClass(kind)}`;
  const props = { size, strokeWidth: 1.7, className };

  switch (kind) {
    case 'dir':
      return <Folder {...props} />;
    case 'code':
      return <FileCode2 {...props} />;
    case 'config':
      return <FileCog {...props} />;
    case 'shell':
      return <FileTerminal {...props} />;
    case 'archive':
      return <FileArchive {...props} />;
    case 'image':
      return <FileImage {...props} />;
    case 'log':
      return <ScrollText {...props} />;
    case 'key':
      return <KeyRound {...props} />;
    case 'doc':
      return <FileText {...props} />;
    case 'file':
    default:
      return <File {...props} />;
  }
}

export const SftpEntryList = memo(function SftpEntryList({
  entries,
  busy,
  filtered,
  resetScrollKey,
  selectedPaths,
  selectedEntries,
  onSelectedPathsChange,
  onRowAction,
  onBatchAction,
  onEmptyAction,
  onGoParent,
  onInsertPathToTerminal,
}: SftpEntryListProps) {
  const viewportRef = useRef<HTMLDivElement>(null);
  const id = useId();
  const [activeIndex, setActiveIndex] = useState(-1);
  const anchorIndexRef = useRef(-1);
  const [contextMenu, setContextMenu] = useState<ContextMenuState>(null);

  const entriesRef = useLatestRef(entries);
  const selectedPathsRef = useLatestRef(selectedPaths);
  const selectedEntriesRef = useLatestRef(selectedEntries);
  const onSelectedPathsChangeRef = useLatestRef(onSelectedPathsChange);

  useEffect(() => {
    if (activeIndex >= entries.length) {
      setActiveIndex(entries.length - 1);
    }
    if (anchorIndexRef.current >= entries.length) {
      anchorIndexRef.current = entries.length - 1;
    }
  }, [entries.length, activeIndex]);

  const getKey = useCallback((index: number) => entries[index].path, [entries]);

  const rangeExtractor = useCallback(
    (range: Range) => {
      const visible = defaultRangeExtractor(range);
      if (activeIndex >= 0 && activeIndex < range.count && !visible.includes(activeIndex)) {
        visible.push(activeIndex);
        visible.sort((a, b) => a - b);
      }
      return visible;
    },
    [activeIndex],
  );

  const list = useVirtualizer({
    count: entries.length,
    getScrollElement: () => viewportRef.current,
    getItemKey: getKey,
    estimateSize,
    overscan: 6,
    rangeExtractor,
  });

  const prevResetScrollKeyRef = useRef(resetScrollKey);
  useLayoutEffect(() => {
    if (resetScrollKey !== undefined && prevResetScrollKeyRef.current !== resetScrollKey) {
      prevResetScrollKeyRef.current = resetScrollKey;
      setActiveIndex(-1);
      anchorIndexRef.current = -1;
      setContextMenu(null);
      list.scrollToOffset(0);
    }
  }, [resetScrollKey, list]);

  const closeContextMenu = useCallback(() => setContextMenu(null), []);

  const handleRowClick = useCallback(
    (index: number, e: React.MouseEvent) => {
      const curEntries = entriesRef.current;
      const entry = curEntries[index];
      if (!entry) return;
      setContextMenu(null);

      const curSelected = selectedPathsRef.current;
      const isMod = e.ctrlKey || e.metaKey;
      if (e.shiftKey) {
        const anchor = anchorIndexRef.current >= 0 ? anchorIndexRef.current : index;
        const start = Math.min(anchor, index);
        const end = Math.max(anchor, index);
        const next = isMod ? new Set(curSelected) : new Set<string>();
        for (let i = start; i <= end; i++) {
          if (curEntries[i]) next.add(curEntries[i].path);
        }
        onSelectedPathsChangeRef.current(next);
        setActiveIndex(index);
      } else if (isMod) {
        const next = new Set(curSelected);
        if (next.has(entry.path)) {
          next.delete(entry.path);
        } else {
          next.add(entry.path);
        }
        onSelectedPathsChangeRef.current(next);
        anchorIndexRef.current = index;
        setActiveIndex(index);
      } else {
        onSelectedPathsChangeRef.current(new Set([entry.path]));
        anchorIndexRef.current = index;
        setActiveIndex(index);
      }

      viewportRef.current?.focus({ preventScroll: true });
    },
    [entriesRef, onSelectedPathsChangeRef, selectedPathsRef],
  );

  const handleRowContextMenu = useCallback(
    (index: number, e: React.MouseEvent) => {
      e.preventDefault();
      e.stopPropagation();
      const curEntries = entriesRef.current;
      const entry = curEntries[index];
      if (!entry) return;

      const curSelected = selectedPathsRef.current;
      if (curSelected.has(entry.path) && selectedEntriesRef.current.length > 1) {
        setContextMenu({ kind: 'multi', x: e.clientX, y: e.clientY, entries: selectedEntriesRef.current });
        return;
      }

      if (!curSelected.has(entry.path)) {
        onSelectedPathsChangeRef.current(new Set([entry.path]));
        anchorIndexRef.current = index;
        setActiveIndex(index);
      }
      setContextMenu({ kind: 'single', x: e.clientX, y: e.clientY, entry });
    },
    [entriesRef, onSelectedPathsChangeRef, selectedEntriesRef, selectedPathsRef],
  );

  const handleRowMoreButton = useCallback(
    (index: number, entry: RemoteEntry, rect: DOMRect) => {
      if (!selectedPathsRef.current.has(entry.path)) {
        onSelectedPathsChangeRef.current(new Set([entry.path]));
        anchorIndexRef.current = index;
        setActiveIndex(index);
      }
      setContextMenu({
        kind: 'single',
        x: Math.max(8, rect.right - 196),
        y: rect.bottom + 4,
        entry,
      });
    },
    [onSelectedPathsChangeRef, selectedPathsRef],
  );

  const handleViewportClick = (e: React.MouseEvent<HTMLDivElement>) => {
    const target = e.target as HTMLElement;
    if (target === viewportRef.current || target.classList.contains('sftp-rows') || target.closest('.sftp-empty')) {
      if (selectedPaths.size > 0) {
        onSelectedPathsChange(new Set());
      }
      setActiveIndex(-1);
      anchorIndexRef.current = -1;
      setContextMenu(null);
    }
  };

  const handleViewportContextMenu = (e: React.MouseEvent<HTMLDivElement>) => {
    e.preventDefault();
    setContextMenu({ kind: 'empty', x: e.clientX, y: e.clientY });
  };

  const handleKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    const tag = (event.target as HTMLElement | null)?.tagName;
    if (event.nativeEvent.isComposing || tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
    if (tag === 'BUTTON' && (event.key === 'Enter' || event.key === ' ')) return;

    const isMod = event.ctrlKey || event.metaKey;

    if (isMod && event.key.toLowerCase() === 'a') {
      if (!entries.length) return;
      event.preventDefault();
      onSelectedPathsChange(new Set(entries.map((e) => e.path)));
      if (activeIndex < 0) setActiveIndex(0);
      if (anchorIndexRef.current < 0) anchorIndexRef.current = 0;
      return;
    }

    if (event.key === 'Escape') {
      if (contextMenu) {
        event.preventDefault();
        setContextMenu(null);
        return;
      }
      if (selectedPaths.size > 0) {
        event.preventDefault();
        onSelectedPathsChange(new Set());
        setActiveIndex(-1);
        anchorIndexRef.current = -1;
      }
      return;
    }

    if (event.altKey || isMod) return;

    if (event.key === 'Backspace') {
      event.preventDefault();
      onGoParent();
      return;
    }

    if (event.key === 'F2') {
      if (selectedEntries.length === 1) {
        event.preventDefault();
        onRowAction('rename', selectedEntries[0]);
      }
      return;
    }

    if (event.key === 'Delete') {
      if (selectedEntries.length === 1) {
        event.preventDefault();
        onRowAction('delete', selectedEntries[0]);
      } else if (selectedEntries.length > 1) {
        event.preventDefault();
        onBatchAction('batchDelete', selectedEntries);
      }
      return;
    }

    if (event.key === 'Enter') {
      if (selectedEntries.length === 1) {
        event.preventDefault();
        onRowAction('open', selectedEntries[0]);
      } else if (activeIndex >= 0 && entries[activeIndex]) {
        event.preventDefault();
        onRowAction('open', entries[activeIndex]);
      }
      return;
    }

    if (!entries.length) return;
    const page = Math.max(1, Math.floor((viewportRef.current?.clientHeight || ROW_HEIGHT) / ROW_HEIGHT));
    const current = activeIndex >= 0 ? activeIndex : 0;
    let next: number;
    switch (event.key) {
      case 'ArrowDown':
        next = activeIndex < 0 ? 0 : activeIndex + 1;
        break;
      case 'ArrowUp':
        next = activeIndex < 0 ? entries.length - 1 : activeIndex - 1;
        break;
      case 'PageDown':
        next = current + page;
        break;
      case 'PageUp':
        next = current - page;
        break;
      case 'Home':
        next = 0;
        break;
      case 'End':
        next = entries.length - 1;
        break;
      default:
        return;
    }

    event.preventDefault();
    next = Math.max(0, Math.min(entries.length - 1, next));

    if (event.shiftKey) {
      const anchor = anchorIndexRef.current >= 0 ? anchorIndexRef.current : current;
      const start = Math.min(anchor, next);
      const end = Math.max(anchor, next);
      const rangeSet = new Set<string>();
      for (let i = start; i <= end; i++) {
        if (entries[i]) rangeSet.add(entries[i].path);
      }
      onSelectedPathsChange(rangeSet);
    } else {
      onSelectedPathsChange(new Set([entries[next].path]));
      anchorIndexRef.current = next;
    }

    setActiveIndex(next);
    list.scrollToIndex(next, { align: 'auto' });
  };

  const runInsertPaths = useCallback(
    (items: RemoteEntry[]) => {
      if (!onInsertPathToTerminal || !items.length) return;
      const quoted = items.map((item) => shellQuoteArg(item.path)).join(' ');
      onInsertPathToTerminal(quoted);
    },
    [onInsertPathToTerminal],
  );

  const menuItems = useMemo<ContextMenuItem[]>(() => {
    if (!contextMenu) return [];

    if (contextMenu.kind === 'single') {
      const { entry } = contextMenu;
      const items: ContextMenuItem[] = entry.isDir
        ? [
            { kind: 'item', id: 'open', label: '打开目录', icon: <FolderOpen size={13.5} />, onSelect: () => onRowAction('open', entry) },
            { kind: 'item', id: 'download', label: '下载文件夹', icon: <Download size={13.5} />, onSelect: () => onRowAction('download', entry) },
            { kind: 'item', id: 'cd', label: '在终端打开 (cd)', icon: <Terminal size={13.5} />, onSelect: () => onRowAction('cd', entry) },
          ]
        : [
            { kind: 'item', id: 'edit', label: '在线编辑', icon: <FileCode2 size={13.5} />, onSelect: () => onRowAction('edit', entry) },
            { kind: 'item', id: 'download', label: '下载', icon: <Download size={13.5} />, onSelect: () => onRowAction('download', entry) },
          ];

      items.push(
        { kind: 'sep', id: 'sep-ops' },
        { kind: 'item', id: 'copy-path', label: '复制路径', icon: <Copy size={13.5} />, onSelect: () => onRowAction('copyPath', entry) },
      );
      if (onInsertPathToTerminal) {
        items.push({
          kind: 'item',
          id: 'insert-path',
          label: '插入路径到终端',
          icon: <CornerDownRight size={13.5} />,
          onSelect: () => runInsertPaths([entry]),
        });
      }
      items.push(
        { kind: 'item', id: 'duplicate', label: '创建副本', icon: <CopyPlus size={13.5} />, onSelect: () => onRowAction('duplicate', entry) },
        { kind: 'item', id: 'rename', label: '移动 / 重命名', shortcut: 'F2', icon: <Pencil size={13.5} />, onSelect: () => onRowAction('rename', entry) },
        { kind: 'item', id: 'chmod', label: '修改权限', icon: <Shield size={13.5} />, onSelect: () => onRowAction('chmod', entry) },
        { kind: 'item', id: 'properties', label: '属性详情', icon: <Info size={13.5} />, onSelect: () => onRowAction('properties', entry) },
        { kind: 'sep', id: 'sep-danger' },
        { kind: 'item', id: 'delete', label: '删除', shortcut: 'Del', danger: true, icon: <Trash2 size={13.5} />, onSelect: () => onRowAction('delete', entry) },
      );
      return items;
    }

    if (contextMenu.kind === 'multi') {
      const items: ContextMenuItem[] = [
        {
          kind: 'item',
          id: 'batch-download',
          label: `批量下载 (${contextMenu.entries.length} 项)`,
          icon: <Download size={13.5} />,
          onSelect: () => onBatchAction('batchDownload', contextMenu.entries),
        },
        {
          kind: 'item',
          id: 'batch-chmod',
          label: '批量修改权限',
          icon: <Shield size={13.5} />,
          onSelect: () => onBatchAction('batchChmod', contextMenu.entries),
        },
        {
          kind: 'item',
          id: 'batch-copy',
          label: '复制全部路径',
          icon: <Copy size={13.5} />,
          onSelect: () => onBatchAction('batchCopyPaths', contextMenu.entries),
        },
      ];
      if (onInsertPathToTerminal) {
        items.push({
          kind: 'item',
          id: 'batch-insert',
          label: '插入路径到终端',
          icon: <CornerDownRight size={13.5} />,
          onSelect: () => runInsertPaths(contextMenu.entries),
        });
      }
      items.push(
        { kind: 'sep', id: 'sep-batch-danger' },
        {
          kind: 'item',
          id: 'batch-delete',
          label: `批量删除 (${contextMenu.entries.length} 项)`,
          danger: true,
          icon: <Trash2 size={13.5} />,
          onSelect: () => onBatchAction('batchDelete', contextMenu.entries),
        },
      );
      return items;
    }

    return [
      { kind: 'item', id: 'upload-files', label: '上传文件', icon: <FileUp size={13.5} />, onSelect: () => onEmptyAction('uploadFiles') },
      { kind: 'item', id: 'upload-folder', label: '上传文件夹', icon: <FolderUp size={13.5} />, onSelect: () => onEmptyAction('uploadFolder') },
      { kind: 'sep', id: 'sep-create' },
      { kind: 'item', id: 'new-file', label: '新建文件', icon: <FilePlus size={13.5} />, onSelect: () => onEmptyAction('newFile') },
      { kind: 'item', id: 'new-folder', label: '新建文件夹', icon: <FolderPlus size={13.5} />, onSelect: () => onEmptyAction('newFolder') },
      { kind: 'sep', id: 'sep-nav' },
      { kind: 'item', id: 'refresh', label: '刷新', shortcut: 'F5', icon: <RefreshCw size={13.5} />, onSelect: () => onEmptyAction('refresh') },
      { kind: 'item', id: 'cd-current', label: '在终端 cd 到此目录', icon: <Terminal size={13.5} />, onSelect: () => onEmptyAction('cdCurrent') },
    ];
  }, [contextMenu, onBatchAction, onEmptyAction, onInsertPathToTerminal, onRowAction, runInsertPaths]);

  return (
    <div className="sftp-list-wrap">
      {selectedEntries.length > 1 && (
        <div className="sftp-batch-bar" role="toolbar" aria-label="批量文件操作">
          <span className="sftp-batch-count">已选 {selectedEntries.length} 项</span>
          <div className="sftp-batch-actions">
            <button
              type="button"
              className="sftp-batch-btn"
              onClick={() => onBatchAction('batchDownload', selectedEntries)}
            >
              <Download size={12.5} />
              <span>下载</span>
            </button>
            <button
              type="button"
              className="sftp-batch-btn"
              onClick={() => onBatchAction('batchChmod', selectedEntries)}
            >
              <Shield size={12.5} />
              <span>改权限</span>
            </button>
            <button
              type="button"
              className="sftp-batch-btn danger"
              onClick={() => onBatchAction('batchDelete', selectedEntries)}
            >
              <Trash2 size={12.5} />
              <span>删除</span>
            </button>
            <button
              type="button"
              className="sftp-batch-close"
              title="取消选择 (Esc)"
              aria-label="取消选择"
              onClick={() => onSelectedPathsChange(new Set())}
            >
              <X size={13} />
            </button>
          </div>
        </div>
      )}

      <div
        className={`drawer-body sftp-grid ${selectedEntries.length > 1 ? 'has-multi' : ''}`}
        ref={viewportRef}
        role="grid"
        aria-label="远程文件列表"
        aria-multiselectable="true"
        aria-rowcount={entries.length}
        aria-busy={busy}
        tabIndex={0}
        onClick={handleViewportClick}
        onContextMenu={handleViewportContextMenu}
        onKeyDown={handleKeyDown}
        aria-activedescendant={activeIndex >= 0 && activeIndex < entries.length ? `${id}-${activeIndex}` : undefined}
      >
        {entries.length === 0 ? (
          <div className="drawer-empty sftp-empty" role="status">
            <span className="drawer-empty-icon" aria-hidden="true">
              <FolderOpen size={17} strokeWidth={1.6} />
            </span>
            <span className="drawer-empty-title">
              {busy ? '正在读取目录…' : filtered ? '没有匹配的文件' : '目录为空'}
            </span>
            {!busy && !filtered && (
              <span className="drawer-empty-sub">可拖放文件或文件夹到此处上传</span>
            )}
          </div>
        ) : (
          <div role="rowgroup" className="sftp-rows" style={{ height: list.getTotalSize() }}>
            {list.getVirtualItems().map(({ index, key, start, size }) => {
              const entry = entries[index];
              const isSelected = selectedPaths.has(entry.path);
              return (
                <FileRow
                  key={key}
                  id={`${id}-${index}`}
                  index={index}
                  start={start}
                  size={size}
                  entry={entry}
                  selected={isSelected}
                  isActive={activeIndex === index}
                  onRowClick={handleRowClick}
                  onRowContextMenu={handleRowContextMenu}
                  onMoreClick={handleRowMoreButton}
                  onRowAction={onRowAction}
                />
              );
            })}
          </div>
        )}
      </div>

      <ContextMenu
        open={Boolean(contextMenu)}
        x={contextMenu?.x ?? 0}
        y={contextMenu?.y ?? 0}
        items={menuItems}
        onClose={closeContextMenu}
        className="sftp-ctx-menu"
      />
    </div>
  );
});

const FileRow = memo(function FileRow({
  id,
  index,
  start,
  size,
  entry,
  selected,
  isActive,
  onRowClick,
  onRowContextMenu,
  onMoreClick,
  onRowAction,
}: {
  id: string;
  index: number;
  start: number;
  size: number;
  entry: RemoteEntry;
  selected: boolean;
  isActive: boolean;
  onRowClick: (index: number, e: React.MouseEvent) => void;
  onRowContextMenu: (index: number, e: React.MouseEvent) => void;
  onMoreClick: (index: number, entry: RemoteEntry, rect: DOMRect) => void;
  onRowAction: (action: SftpRowAction, entry: RemoteEntry) => void;
}) {
  return (
    <div
      id={id}
      role="row"
      aria-rowindex={index + 1}
      aria-selected={selected}
      className={`sftp-row ${selected ? 'selected' : ''} ${isActive ? 'active-focus' : ''}`}
      style={{ height: size, transform: `translateY(${start}px)` }}
      onClick={(e) => onRowClick(index, e)}
      onContextMenu={(e) => onRowContextMenu(index, e)}
      onDoubleClick={() => onRowAction('open', entry)}
    >
      <EntryKindIcon name={entry.name} isDir={entry.isDir} isSymlink={entry.isSymlink} size={15.5} />

      <div role="gridcell" className="sftp-row-main">
        <div className="sftp-row-title">
          <span className="sftp-row-name" title={entry.name}>
            {entry.name}
          </span>
          {entry.isSymlink && (
            <span className="sftp-symlink-badge" title="符号链接">
              ↗
            </span>
          )}
        </div>
        <div className="mono sftp-row-sub">
          {entry.perm} · {formatModTime(entry.modTime)}
        </div>
      </div>

      <span role="gridcell" className="sftp-row-meta mono">
        {entry.isDir ? '目录' : entry.isSymlink ? '链接' : formatBytes(entry.size)}
      </span>

      <div role="gridcell" className="sftp-row-actions" onDoubleClick={(e) => e.stopPropagation()}>
        {!entry.isDir && (
          <button
            type="button"
            className="sftp-row-btn"
            title="在线编辑"
            aria-label="在线编辑"
            tabIndex={selected ? 0 : -1}
            onClick={(e) => {
              e.stopPropagation();
              onRowAction('edit', entry);
            }}
          >
            <FileCode2 size={13.5} />
          </button>
        )}
        <button
          type="button"
          className="sftp-row-btn"
          title={entry.isDir ? '下载文件夹' : '下载'}
          aria-label={entry.isDir ? '下载文件夹' : '下载'}
          tabIndex={selected ? 0 : -1}
          onClick={(e) => {
            e.stopPropagation();
            onRowAction('download', entry);
          }}
        >
          <Download size={13.5} />
        </button>
        <button
          type="button"
          className="sftp-row-btn"
          title="更多操作"
          aria-label="更多操作"
          tabIndex={selected ? 0 : -1}
          onClick={(e) => {
            e.stopPropagation();
            onMoreClick(index, entry, e.currentTarget.getBoundingClientRect());
          }}
        >
          <MoreHorizontal size={14} />
        </button>
      </div>
    </div>
  );
});

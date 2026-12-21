import React, { useMemo, type RefObject } from 'react';
import { createPortal } from 'react-dom';
import {
  Check,
  CheckSquare,
  Code2,
  Copy,
  CopyPlus,
  Download,
  Folder,
  FolderMinus,
  Pencil,
  Pin,
  Terminal,
  Trash2,
  Upload,
} from 'lucide-react';
import type { Profile } from '../../types/shell';
import type { connectedProfilePanes } from '../../lib/paneLayout';
import { copyToClipboard } from '../../lib/bridge';
import { formatSSHCommand } from '../../lib/utils';
import { ContextMenu, type ContextMenuItem } from '../ui/ContextMenu';
import { ConfirmDialog } from '../ui/ConfirmDialog';

export type HostSortMode = 'default' | 'name-asc' | 'name-desc' | 'recent' | 'host';

export const SIDEBAR_SORT_OPTIONS: { id: HostSortMode; label: string }[] = [
  { id: 'default', label: '默认顺序' },
  { id: 'name-asc', label: '名称 A → Z' },
  { id: 'name-desc', label: '名称 Z → A' },
  { id: 'recent', label: '最近使用' },
  { id: 'host', label: '主机地址' },
];

interface SidebarPopoversProps {
  profiles: Profile[];
  livePanes: ReturnType<typeof connectedProfilePanes>;
  existingGroups: string[];
  sortMode: HostSortMode;
  onChangeSortMode: (mode: HostSortMode) => void;
  groupMenuPos: { left: number; bottom: number } | null;
  onCloseGroupMenu: () => void;
  groupInputRef: RefObject<HTMLInputElement | null>;
  newGroupName: string;
  onNewGroupNameChange: (val: string) => void;
  groupingBatch: boolean;
  onCommitBatchGroup: (group: string) => Promise<void>;
  addMenuPos: { left: number; top: number; width: number } | null;
  onCloseAddMenu: () => void;
  onOpenImportSSH: () => void;
  onOpenExportHosts: (ids: string[]) => void;
  sortMenuPos: { left: number; top: number } | null;
  onCloseSortMenu: () => void;
  ctxMenu: { x: number; y: number; profile: Profile } | null;
  onCloseCtxMenu: () => void;
  onConnect: (profile: Profile) => void;
  onConnectNewSession?: (profile: Profile) => void;
  onEditHost: (profile: Profile) => void;
  onTogglePin: (profile: Profile) => void;
  onDuplicateHost: (profile: Profile) => void;
  onStartBatchSelect: (profileId: string) => void;
  onDeleteHost: (profile: Profile) => void;
  onToast?: (msg: string) => void;
  confirmBatchDelete: boolean;
  chosenCount: number;
  deletingBatch: boolean;
  onCancelBatchDelete: () => void;
  onConfirmBatchDelete: () => void;
}

export const SidebarPopovers: React.FC<SidebarPopoversProps> = ({
  profiles,
  livePanes,
  existingGroups,
  sortMode,
  onChangeSortMode,
  groupMenuPos,
  onCloseGroupMenu,
  groupInputRef,
  newGroupName,
  onNewGroupNameChange,
  groupingBatch,
  onCommitBatchGroup,
  addMenuPos,
  onCloseAddMenu,
  onOpenImportSSH,
  onOpenExportHosts,
  sortMenuPos,
  onCloseSortMenu,
  ctxMenu,
  onCloseCtxMenu,
  onConnect,
  onConnectNewSession,
  onEditHost,
  onTogglePin,
  onDuplicateHost,
  onStartBatchSelect,
  onDeleteHost,
  onToast,
  confirmBatchDelete,
  chosenCount,
  deletingBatch,
  onCancelBatchDelete,
  onConfirmBatchDelete,
}) => {
  const hostCtxItems = useMemo<ContextMenuItem[]>(() => {
    if (!ctxMenu) return [];
    const p = ctxMenu.profile;
    const isLive = livePanes.has(p.id);
    const items: ContextMenuItem[] = [
      {
        kind: 'item',
        id: 'connect',
        label: isLive ? '切换到当前会话' : '立即连接',
        icon: <Terminal size={13} />,
        onSelect: () => onConnect(p),
      },
    ];
    if (isLive && onConnectNewSession) {
      items.push({
        kind: 'item',
        id: 'connect-new',
        label: '新建并行会话',
        icon: <CopyPlus size={13} />,
        onSelect: () => onConnectNewSession(p),
      });
    }
    items.push(
      {
        kind: 'item',
        id: 'edit',
        label: '编辑资料',
        icon: <Pencil size={13} />,
        onSelect: () => onEditHost(p),
      },
      {
        kind: 'item',
        id: 'pin',
        label: p.pinned ? '取消置顶' : '置顶主机',
        icon: <Pin size={13} />,
        onSelect: () => onTogglePin(p),
      },
      {
        kind: 'item',
        id: 'copy-host',
        label: '复制主机地址',
        icon: <Copy size={13} />,
        onSelect: () => {
          void copyToClipboard(p.host);
          onToast?.('已复制主机地址');
        },
      },
      {
        kind: 'item',
        id: 'copy-ssh-cmd',
        label: '复制 SSH 命令',
        icon: <Code2 size={13} />,
        onSelect: () => {
          const jumpProfile = p.jumpHostId ? profiles.find((item) => item.id === p.jumpHostId) : undefined;
          void copyToClipboard(formatSSHCommand(p, jumpProfile));
          onToast?.('已复制 SSH 命令');
        },
      },
      {
        kind: 'item',
        id: 'duplicate',
        label: '复制配置',
        icon: <CopyPlus size={13} />,
        onSelect: () => onDuplicateHost(p),
      },
      {
        kind: 'item',
        id: 'batch-select',
        label: '批量选择',
        icon: <CheckSquare size={13} />,
        onSelect: () => onStartBatchSelect(p.id),
      },
      { kind: 'sep', id: 'sep-delete' },
      {
        kind: 'item',
        id: 'delete',
        label: '删除主机',
        danger: true,
        icon: <Trash2 size={13} />,
        onSelect: () => onDeleteHost(p),
      },
    );
    return items;
  }, [
    ctxMenu,
    livePanes,
    onConnect,
    onConnectNewSession,
    onDeleteHost,
    onDuplicateHost,
    onEditHost,
    onStartBatchSelect,
    onToast,
    onTogglePin,
    profiles,
  ]);

  return (
    <>
      {groupMenuPos && (
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={onCloseGroupMenu}
            onContextMenu={(e) => {
              e.preventDefault();
              onCloseGroupMenu();
            }}
          />
          <div
            id="batchGroupPopover"
            className="context-menu batch-group-popover"
            style={{
              left: groupMenuPos.left,
              bottom: groupMenuPos.bottom,
              top: 'auto',
              width: 216,
            }}
          >
            <form
              className="batch-group-form"
              onSubmit={(e) => {
                e.preventDefault();
                const trimmed = newGroupName.trim();
                if (trimmed) void onCommitBatchGroup(trimmed);
              }}
            >
              <input
                ref={groupInputRef}
                id="batchGroupInput"
                className="input"
                placeholder="输入新分组名…"
                value={newGroupName}
                disabled={groupingBatch}
                onChange={(e) => onNewGroupNameChange(e.target.value)}
              />
              <button
                type="submit"
                className="btn btn-primary btn-sm"
                disabled={!newGroupName.trim() || groupingBatch}
              >
                确定
              </button>
            </form>
            {existingGroups.length > 0 && (
              <>
                <div className="context-menu-sep" />
                <div className="batch-group-list">
                  {existingGroups.map((g) => (
                    <button
                      key={g}
                      type="button"
                      className="context-menu-item"
                      disabled={groupingBatch}
                      onClick={() => void onCommitBatchGroup(g)}
                    >
                      <Folder size={13} />
                      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                        {g}
                      </span>
                    </button>
                  ))}
                </div>
              </>
            )}
            <div className="context-menu-sep" />
            <button
              type="button"
              className="context-menu-item"
              disabled={groupingBatch}
              onClick={() => void onCommitBatchGroup('')}
            >
              <FolderMinus size={13} />
              <span>移出分组（默认）</span>
            </button>
          </div>
        </>
      )}

      {addMenuPos && (
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={onCloseAddMenu}
            onContextMenu={(e) => {
              e.preventDefault();
              onCloseAddMenu();
            }}
          />
          <div
            id="addHostMenu"
            role="menu"
            className="context-menu add-host-popover"
            style={{ left: addMenuPos.left, top: addMenuPos.top, minWidth: addMenuPos.width }}
          >
            <button
              id="importSshBtn"
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onCloseAddMenu();
                onOpenImportSSH();
              }}
            >
              <Download size={13.5} strokeWidth={1.9} className="add-host-menu-icon is-import" />
              <span>导入主机</span>
            </button>
            <button
              id="exportHostsBtn"
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onCloseAddMenu();
                onOpenExportHosts([]);
              }}
            >
              <Upload size={13.5} strokeWidth={1.9} className="add-host-menu-icon is-export" />
              <span>导出主机</span>
            </button>
          </div>
        </>
      )}

      {sortMenuPos && (
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={onCloseSortMenu}
            onContextMenu={(e) => {
              e.preventDefault();
              onCloseSortMenu();
            }}
          />
          <div
            className="context-menu sort-popover"
            style={{ left: sortMenuPos.left, top: sortMenuPos.top, minWidth: 152 }}
          >
            {SIDEBAR_SORT_OPTIONS.map((opt) => (
              <button
                key={opt.id}
                type="button"
                className="context-menu-item"
                onClick={() => onChangeSortMode(opt.id)}
              >
                <span style={{ width: 14, display: 'inline-flex', justifyContent: 'center' }}>
                  {sortMode === opt.id && <Check size={13} />}
                </span>
                <span>{opt.label}</span>
              </button>
            ))}
          </div>
        </>
      )}

      <ContextMenu
        open={Boolean(ctxMenu)}
        x={ctxMenu?.x ?? 0}
        y={ctxMenu?.y ?? 0}
        items={hostCtxItems}
        onClose={onCloseCtxMenu}
      />

      {confirmBatchDelete &&
        chosenCount > 0 &&
        createPortal(
          <div id="confirmBatchDeleteDialog" style={{ display: 'contents' }}>
            <ConfirmDialog
              open
              title="批量删除主机"
              description={
                <p style={{ margin: 0 }}>
                  确定删除选中的 <b>{chosenCount}</b> 台主机及其保存的加密凭据？此操作无法撤销。
                </p>
              }
              confirmLabel={deletingBatch ? '删除中…' : `确认删除 (${chosenCount})`}
              cancelLabel="取消"
              danger
              busy={deletingBatch}
              closeAriaLabel="关闭"
              onConfirm={onConfirmBatchDelete}
              onCancel={onCancelBatchDelete}
            />
          </div>,
          document.body,
        )}
    </>
  );
};

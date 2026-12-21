import React, { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Columns2, Search, X } from 'lucide-react';
import type { Profile, SessionRecord, WorkspaceTab } from '../../types/shell';
import { formatHostDisplay } from '../../lib/utils';
import { useClampedMenuPos } from '../../lib/menuPosition';
import { useDismissibleLayer } from '../../hooks/useDismissibleLayer';
import { HostIcon } from '../HostIcon';

export interface TabSummary {
  leaves: { paneId: string; sessionId: string }[];
  activeLeaf: { paneId: string; sessionId: string } | undefined;
  activeSess: SessionRecord | undefined;
  prof: Profile | undefined;
  isLocal: boolean;
  isSplit: boolean;
  title: string;
  state: 'connected' | 'connecting' | 'closed';
}

interface AllTabsPopoverProps {
  anchor: { x: number; y: number } | null;
  tabs: WorkspaceTab[];
  activeTabId: string | null;
  tabSummaries: Map<string, TabSummary>;
  hideHostIp: boolean;
  onClose: () => void;
  onSelectTab: (tabId: string) => void;
  onCloseTab: (tabId: string) => void;
  onCloseOtherTabs: (tabId: string) => void;
  onCloseAllTabs: () => void;
}

export const AllTabsPopover: React.FC<AllTabsPopoverProps> = ({
  anchor,
  tabs,
  activeTabId,
  tabSummaries,
  hideHostIp,
  onClose,
  onSelectTab,
  onCloseTab,
  onCloseOtherTabs,
  onCloseAllTabs,
}) => {
  const menuRef = useRef<HTMLDivElement | null>(null);
  const filterRef = useRef<HTMLInputElement | null>(null);
  const pos = useClampedMenuPos(anchor, menuRef);
  const [tabFilter, setTabFilter] = useState('');

  useDismissibleLayer(Boolean(anchor), onClose, {
    closeOnOutsideClick: false,
    capture: false,
  });

  useEffect(() => {
    if (!anchor) {
      setTabFilter('');
      return;
    }
    const frame = requestAnimationFrame(() => filterRef.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, [anchor]);

  if (!anchor) return null;

  const q = tabFilter.trim().toLowerCase();
  const filteredTabs = tabs.filter((tab) => {
    if (!q) return true;
    const summary = tabSummaries.get(tab.id);
    if (!summary) return false;
    const hay = `${summary.title} ${summary.prof?.host ?? ''} ${summary.prof?.group ?? ''}`.toLowerCase();
    return hay.includes(q);
  });

  return createPortal(
    <>
      <div
        style={{ position: 'fixed', inset: 0, zIndex: 139 }}
        onClick={onClose}
        onContextMenu={(e) => {
          e.preventDefault();
          onClose();
        }}
      />
      <div
        ref={menuRef}
        className="context-menu tabs-switcher-popover"
        style={{
          left: pos?.left ?? anchor.x,
          top: pos?.top ?? anchor.y,
          width: 276,
          maxHeight: 'calc(100vh - 56px)',
          visibility: pos ? 'visible' : 'hidden',
        }}
      >
        <div className="tabs-switcher-header">
          <span className="tabs-switcher-title tabular">已打开会话 ({tabs.length})</span>
          {tabs.length > 1 && (
            <div style={{ display: 'flex', alignItems: 'center', gap: 2 }}>
              {activeTabId && (
                <button
                  type="button"
                  className="tabs-switcher-action"
                  onClick={() => {
                    onCloseOtherTabs(activeTabId);
                    onClose();
                  }}
                >
                  关闭其他
                </button>
              )}
              <button
                type="button"
                className="tabs-switcher-action danger"
                onClick={() => {
                  onCloseAllTabs();
                  onClose();
                }}
              >
                关闭全部
              </button>
            </div>
          )}
        </div>
        {tabs.length >= 4 && (
          <div className="tabs-switcher-search">
            <Search size={12.5} strokeWidth={1.8} />
            <input
              ref={filterRef}
              className="input"
              placeholder="筛选已打开会话…"
              value={tabFilter}
              onChange={(e) => setTabFilter(e.target.value)}
              onKeyDown={(e) => {
                if (!e.nativeEvent.isComposing && e.key === 'Enter' && filteredTabs.length > 0) {
                  e.preventDefault();
                  onSelectTab(filteredTabs[0].id);
                  onClose();
                }
              }}
            />
          </div>
        )}
        <div className="tabs-switcher-list">
          {filteredTabs.length === 0 ? (
            <div className="tabs-switcher-empty">未找到匹配会话</div>
          ) : (
            filteredTabs.map((tab) => {
              const summary = tabSummaries.get(tab.id)!;
              const { leaves, prof, isLocal, isSplit, title, state: st } = summary;
              const active = tab.id === activeTabId;
              return (
                <div
                  key={tab.id}
                  className={`tabs-switcher-row ${active ? 'active' : ''}`}
                  title={
                    isSplit
                      ? `${title} (${leaves.length} 个分屏)`
                      : isLocal
                        ? `${title} · 本地终端`
                        : prof && !hideHostIp
                          ? `${title} (${prof.user}@${formatHostDisplay(prof.host, prof.port)})`
                          : title
                  }
                  onClick={() => {
                    onSelectTab(tab.id);
                    onClose();
                  }}
                >
                  <div className="tabs-switcher-main" style={{ opacity: st === 'closed' ? 0.55 : 1 }}>
                    {isSplit ? (
                      <Columns2 size={13} strokeWidth={1.8} className="tab-split-icon" aria-hidden="true" />
                    ) : (
                      <HostIcon profile={prof} size="xs" />
                    )}
                    <span className="tabs-switcher-name">{title}</span>
                    {isSplit && <span className="tab-split-count tabular">{leaves.length}</span>}
                    {st === 'connecting' && <span className="tab-connecting-dot" aria-hidden="true" />}
                    {st === 'connected' && <span className="tabs-switcher-live-dot" aria-hidden="true" />}
                  </div>
                  <button
                    type="button"
                    className="tabs-switcher-close"
                    title={`关闭 ${title}`}
                    aria-label={`关闭 ${title}`}
                    onClick={(e) => {
                      e.stopPropagation();
                      onCloseTab(tab.id);
                    }}
                  >
                    <X size={14} strokeWidth={2} />
                  </button>
                </div>
              );
            })
          )}
        </div>
      </div>
    </>,
    document.body,
  );
};

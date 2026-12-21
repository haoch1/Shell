import React, { useCallback, useRef } from 'react';
import { Bookmark, BookmarkCheck, Folder, X } from 'lucide-react';
import { useDismissibleLayer } from '../../hooks/useDismissibleLayer';
import { DEFAULT_SFTP_BOOKMARKS } from '../../lib/sftpUtils';

interface SftpBookmarksPopoverProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  normalizedDir: string;
  isCurrentPinned: boolean;
  pinnedBookmarks: string[];
  onTogglePinCurrent: () => void;
  onRemoveBookmark: (path: string) => void;
  onNavigate: (path: string) => void;
}

export const SftpBookmarksPopover: React.FC<SftpBookmarksPopoverProps> = ({
  open,
  onOpenChange,
  normalizedDir,
  isCurrentPinned,
  pinnedBookmarks,
  onTogglePinCurrent,
  onRemoveBookmark,
  onNavigate,
}) => {
  const anchorRef = useRef<HTMLDivElement>(null);
  const close = useCallback(() => onOpenChange(false), [onOpenChange]);

  useDismissibleLayer(open, close, {
    containerRef: anchorRef,
    capture: true,
  });

  return (
    <div className="sftp-bookmark-anchor" ref={anchorRef}>
      <button
        type="button"
        className={`sftp-nav-btn ${open || isCurrentPinned ? 'active' : ''}`}
        title="目录书签"
        aria-label="目录书签"
        aria-expanded={open}
        onClick={() => onOpenChange(!open)}
      >
        {isCurrentPinned ? <BookmarkCheck size={13} /> : <Bookmark size={13} />}
      </button>
      {open && (
        <div className="sftp-bookmark-popover" role="menu" aria-label="快捷目录书签">
          <button
            type="button"
            className="sftp-bookmark-item pin-action"
            onClick={onTogglePinCurrent}
          >
            {isCurrentPinned ? <BookmarkCheck size={13} /> : <Bookmark size={13} />}
            <span className="sftp-bookmark-path">
              {isCurrentPinned ? '取消收藏当前目录' : '收藏当前目录'}
            </span>
          </button>

          {pinnedBookmarks.length > 0 && (
            <>
              <div className="context-menu-sep" />
              <div className="sftp-bookmark-section">已收藏</div>
              {pinnedBookmarks.map((bmPath) => (
                <div key={bmPath} className="sftp-bookmark-row">
                  <button
                    type="button"
                    className={`sftp-bookmark-item mono ${normalizedDir === bmPath ? 'active' : ''}`}
                    title={bmPath}
                    onClick={() => {
                      onOpenChange(false);
                      onNavigate(bmPath);
                    }}
                  >
                    <Folder size={12.5} />
                    <span className="sftp-bookmark-path">{bmPath}</span>
                  </button>
                  <button
                    type="button"
                    className="sftp-bookmark-remove"
                    title="移除书签"
                    aria-label={`移除书签 ${bmPath}`}
                    onClick={(e) => {
                      e.stopPropagation();
                      onRemoveBookmark(bmPath);
                    }}
                  >
                    <X size={11.5} />
                  </button>
                </div>
              ))}
            </>
          )}

          <div className="context-menu-sep" />
          <div className="sftp-bookmark-section">常用目录</div>
          {DEFAULT_SFTP_BOOKMARKS.map((item) => (
            <button
              key={item.path}
              type="button"
              className={`sftp-bookmark-item mono ${normalizedDir === item.path ? 'active' : ''}`}
              onClick={() => {
                onOpenChange(false);
                onNavigate(item.path);
              }}
            >
              <Folder size={12.5} />
              <span className="sftp-bookmark-path">{item.label}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
};

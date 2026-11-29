import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, ChevronUp, X } from 'lucide-react';
import { terminalBus } from '../lib/terminalBus';

interface TerminalSearchBarProps {
  sessionId: string;
  focusNonce?: number;
  onClose: () => void;
}

export const TerminalSearchBar: React.FC<TerminalSearchBarProps> = ({ sessionId, focusNonce = 0, onClose }) => {
  const [term, setTerm] = useState('');
  const [caseSensitive, setCaseSensitive] = useState(false);
  const [regex, setRegex] = useState(false);
  const inputRef = useRef<HTMLInputElement | null>(null);

  const regexInvalid = useMemo(() => {
    if (!regex || !term) return false;
    try {
      new RegExp(term);
      return false;
    } catch {
      return true;
    }
  }, [regex, term]);

  useEffect(() => {
    inputRef.current?.focus();
    inputRef.current?.select();
  }, [sessionId, focusNonce]);

  useEffect(() => {
    return () => {
      terminalBus.get(sessionId)?.search.clearDecorations();
    };
  }, [sessionId]);

  const handleClose = useCallback(() => {
    onClose();
    requestAnimationFrame(() => terminalBus.get(sessionId)?.focus());
  }, [onClose, sessionId]);

  const runSearch = (dir: 'next' | 'prev') => {
    const ctrl = terminalBus.get(sessionId);
    if (!ctrl || !term || regexInvalid) return;
    const opts = { caseSensitive, regex };
    try {
      if (dir === 'next') ctrl.search.findNext(term, opts);
      else ctrl.search.findPrevious(term, opts);
    } catch {
      // Ignore invalid regex errors
    }
  };

  useEffect(() => {
    const ctrl = terminalBus.get(sessionId);
    if (!ctrl) return;
    if (!term || regexInvalid) {
      ctrl.search.clearDecorations();
      return;
    }
    try {
      ctrl.search.findNext(term, { caseSensitive, regex, incremental: true });
    } catch {
      ctrl.search.clearDecorations();
    }
  }, [term, caseSensitive, regex, regexInvalid, sessionId]);

  return (
    <div
      className={`term-search-pill ${regexInvalid ? 'is-invalid' : ''}`.trim()}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          handleClose();
        }
      }}
    >
      <input
        ref={inputRef}
        aria-label="在终端中搜索"
        placeholder="在终端中搜索…"
        value={term}
        onChange={(e) => setTerm(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            runSearch(e.shiftKey ? 'prev' : 'next');
          }
        }}
      />
      <button
        type="button"
        className={`icon-btn ${caseSensitive ? 'active' : ''}`}
        style={{ height: 24, minWidth: 24, fontSize: 11 }}
        title="区分大小写"
        aria-label="区分大小写"
        aria-pressed={caseSensitive}
        onClick={() => setCaseSensitive((v) => !v)}
      >
        Aa
      </button>
      <button
        type="button"
        className={`icon-btn ${regex ? 'active' : ''}`}
        style={{ height: 24, minWidth: 24, fontSize: 11 }}
        title="正则表达式"
        aria-label="正则表达式"
        aria-pressed={regex}
        onClick={() => setRegex((v) => !v)}
      >
        .*
      </button>
      <button
        type="button"
        className="icon-btn"
        style={{ height: 24, minWidth: 24 }}
        title="上一个 (Shift+Enter)"
        aria-label="上一个匹配"
        disabled={!term || regexInvalid}
        onClick={() => runSearch('prev')}
      >
        <ChevronUp size={14} />
      </button>
      <button
        type="button"
        className="icon-btn"
        style={{ height: 24, minWidth: 24 }}
        title="下一个 (Enter)"
        aria-label="下一个匹配"
        disabled={!term || regexInvalid}
        onClick={() => runSearch('next')}
      >
        <ChevronDown size={14} />
      </button>
      <button
        type="button"
        className="icon-btn"
        style={{ height: 24, minWidth: 24 }}
        title="关闭 (Esc)"
        aria-label="关闭搜索"
        onClick={handleClose}
      >
        <X size={13} />
      </button>
    </div>
  );
};

import React from 'react';
import { Copy, Play } from 'lucide-react';
import { compiler, RuleType } from 'markdown-to-jsx/react';
import { copyToClipboard, openExternalURL } from '../lib/bridge';

interface AIReplyMarkdownProps {
  text: string;
  hasActiveSession: boolean;
  onInsertCommand: (command: string, execute: boolean) => void;
  onToast: (message: string) => void;
}

const shellLanguages = new Set(['sh', 'shell', 'bash', 'zsh', 'fish', 'ksh', 'powershell', 'pwsh', 'cmd', 'bat', 'batch']);

function ReplyLink({ href, children }: React.ComponentProps<'a'>) {
  let url: URL;
  try {
    url = new URL(href ?? '');
  } catch {
    return <>{children}</>;
  }
  if ((url.protocol !== 'https:' && url.protocol !== 'http:') || url.username || url.password) return <>{children}</>;
  return (
    <a href={url.href} title={url.href} target="_blank" rel="noopener noreferrer" onClick={(event) => {
      event.preventDefault();
      openExternalURL(url.href);
    }}>{children}</a>
  );
}

export const AIReplyMarkdown = React.memo(function AIReplyMarkdown({
  text, hasActiveSession, onInsertCommand, onToast,
}: AIReplyMarkdownProps) {
  return <div className="ai-md">{compiler(text, {
    forceBlock: true,
    wrapper: React.Fragment,
    disableParsingRawHTML: true,
    overrides: {
      a: ReplyLink,
      p: { props: { className: 'ai-md-p' } },
      code: { props: { className: 'ai-inline-code' } },
    },
    renderRule(next, node, _renderChildren, state) {
      if (node.type === RuleType.image) return node.alt || null;
      if (node.type !== RuleType.codeBlock) return next();
      const code = node.text;
      const language = node.lang || '';
      return (
        <div key={state.key} className="ai-code-block">
          <div className="ai-code-head">
            <span className="mono">{language || '代码'}</span>
            <div className="ai-code-actions">
              <button type="button" className="ai-code-btn" onClick={async () => {
                onToast(await copyToClipboard(code) ? '已复制代码' : '无法复制到剪贴板');
              }}>
                <Copy size={11} />复制
              </button>
              {hasActiveSession && shellLanguages.has(language.toLowerCase()) && code.trim() !== '' && (
                <button type="button" className="ai-code-btn is-run" onClick={() => onInsertCommand(code.trim(), true)}>
                  <Play size={10.5} />运行
                </button>
              )}
            </div>
          </div>
          <pre className="ai-code-pre"><code>{code}</code></pre>
        </div>
      );
    },
  })}</div>;
});

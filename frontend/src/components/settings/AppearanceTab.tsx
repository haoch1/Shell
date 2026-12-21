import React, { useMemo } from 'react';
import type { AppSettings, LocalShellProfile } from '../../types/shell';
import { resolveTerminalTheme, syncTerminalThemeForAppearance, TERMINAL_THEMES } from '../../lib/themes';
import { matchFontOptionValue, TERMINAL_FONT_OPTIONS } from '../../lib/terminalFont';
import { Select } from '../ui/Select';
import { PrefSwitchRow } from './PrefControls';

interface AppearanceTabProps {
  settings: AppSettings;
  localShells: LocalShellProfile[];
  autoStart: boolean;
  autoStartBusy: boolean;
  onToggleAutoStart: () => void;
  onPatch: (partial: Partial<AppSettings>) => void;
}

export const AppearanceTab: React.FC<AppearanceTabProps> = ({
  settings,
  localShells,
  autoStart,
  autoStartBusy,
  onToggleAutoStart,
  onPatch,
}) => {
  const matchedFont = matchFontOptionValue(settings.fontFamily);
  const fontSelectOptions = useMemo(
    () =>
      matchedFont === '__custom__'
        ? [...TERMINAL_FONT_OPTIONS, { label: '自定义字体', value: '__custom__' }]
        : TERMINAL_FONT_OPTIONS,
    [matchedFont],
  );
  const autoLocalShell = useMemo(
    () => localShells.find((s) => s.isDefault) ?? localShells[0],
    [localShells],
  );
  const localShellSelectOptions = useMemo(
    () => [
      {
        value: '__auto__',
        label: autoLocalShell ? `自动（${autoLocalShell.name}）` : '自动推荐',
      },
      ...localShells.map((s) => ({ value: s.id, label: s.name })),
    ],
    [autoLocalShell, localShells],
  );
  const selectedLocalShellValue =
    settings.defaultLocalShell && localShells.some((s) => s.id === settings.defaultLocalShell)
      ? settings.defaultLocalShell
      : '__auto__';

  const activePaletteId =
    !settings.terminalTheme || settings.terminalTheme === 'auto'
      ? 'auto'
      : resolveTerminalTheme(settings.terminalTheme, false).id;

  return (
    <>
      <div className="pref-section">
        <div className="pref-section-title">通用</div>
        <div className="pref-group">
          <div className="pref-row">
            <span className="pref-row-label">界面外观</span>
            <div className="segmented">
              {(['light', 'dark', 'system'] as const).map((t) => (
                <button
                  key={t}
                  type="button"
                  className={settings.theme === t ? 'active' : ''}
                  onClick={() => {
                    if (t === 'system') {
                      onPatch({ theme: 'system', terminalTheme: 'auto' });
                      return;
                    }
                    const nextIsDark = t === 'dark';
                    const syncedTerm = syncTerminalThemeForAppearance(settings.terminalTheme, nextIsDark);
                    onPatch({ theme: t, terminalTheme: syncedTerm });
                  }}
                >
                  {t === 'light' ? '浅色' : t === 'dark' ? '深色' : '自动'}
                </button>
              ))}
            </div>
          </div>
          <PrefSwitchRow
            label="开机自动启动"
            switchId="autoStartSwitch"
            checked={autoStart}
            disabled={autoStartBusy}
            onToggle={onToggleAutoStart}
          />
          <PrefSwitchRow
            label="关闭窗口时最小化到托盘"
            checked={settings.closeToTray}
            onToggle={() => onPatch({ closeToTray: !settings.closeToTray })}
          />
          <PrefSwitchRow
            label="隐藏主机 IP"
            checked={Boolean(settings.hideHostIp)}
            onToggle={() => onPatch({ hideHostIp: !settings.hideHostIp })}
          />
        </div>
      </div>

      <div className="pref-section">
        <div className="pref-section-title">全局配色</div>
        <div className="pref-group-pad">
          <div className="theme-grid">
            <button
              type="button"
              className={`theme-tile ${activePaletteId === 'auto' ? 'active' : ''}`}
              onClick={() => onPatch({ terminalTheme: 'auto' })}
            >
              <div className="theme-swatch-box theme-swatch-auto">
                <span className="theme-swatch-half light">
                  <span style={{ color: '#2B60B4' }}>&gt;_</span>
                  <span style={{ fontSize: 9, opacity: 0.72 }}>浅色</span>
                </span>
                <span className="theme-swatch-half dark">
                  <span style={{ color: '#56D364' }}>&gt;_</span>
                  <span style={{ fontSize: 9, opacity: 0.78 }}>深色</span>
                </span>
              </div>
              <span className="theme-tile-name">跟随界面外观</span>
            </button>
            {TERMINAL_THEMES.map((preset) => (
              <button
                key={preset.id}
                type="button"
                className={`theme-tile ${activePaletteId === preset.id ? 'active' : ''}`}
                onClick={() =>
                  onPatch({
                    terminalTheme: preset.id,
                    theme: preset.isDark ? 'dark' : 'light',
                  })
                }
              >
                <div
                  className="theme-swatch-box"
                  style={{ background: preset.preview[0], color: preset.preview[1] }}
                >
                  <span>
                    <b style={{ color: preset.preview[3] }}>user@host</b>:~$
                  </span>
                  <span style={{ color: preset.preview[2] }}>ls -la</span>
                </div>
                <span className="theme-tile-name">{preset.name}</span>
              </button>
            ))}
          </div>
        </div>
      </div>

      <div className="pref-section">
        <div className="pref-section-title">排版与光标</div>
        <div className="pref-group">
          <div className="pref-row">
            <span className="pref-row-label">默认本地终端</span>
            <Select
              id="defaultLocalShellSelect"
              ariaLabel="默认本地终端"
              size="sm"
              style={{ width: 220 }}
              value={selectedLocalShellValue}
              options={localShellSelectOptions}
              onValueChange={(val) => {
                onPatch({ defaultLocalShell: val === '__auto__' ? '' : val });
              }}
            />
          </div>
          <div className="pref-row">
            <span className="pref-row-label">终端字体</span>
            <Select
              id="terminalFontSelect"
              ariaLabel="终端字体"
              size="sm"
              style={{ width: 220 }}
              value={matchedFont}
              options={fontSelectOptions}
              onValueChange={(val) => {
                if (val !== '__custom__') onPatch({ fontFamily: val });
              }}
            />
          </div>
          <div className="pref-row">
            <span className="pref-row-label">字号</span>
            <div className="stepper">
              <button
                type="button"
                aria-label="减小字号"
                disabled={settings.fontSize <= 10}
                onClick={() => onPatch({ fontSize: Math.max(10, settings.fontSize - 1) })}
              >
                −
              </button>
              <span>{settings.fontSize} px</span>
              <button
                type="button"
                aria-label="增大字号"
                disabled={settings.fontSize >= 28}
                onClick={() => onPatch({ fontSize: Math.min(28, settings.fontSize + 1) })}
              >
                +
              </button>
            </div>
          </div>
          <div className="pref-row">
            <span className="pref-row-label">行高</span>
            <div className="stepper">
              <button
                type="button"
                aria-label="减小行高"
                disabled={settings.lineHeight <= 1.0}
                onClick={() =>
                  onPatch({ lineHeight: Math.max(1.0, Number((settings.lineHeight - 0.05).toFixed(2))) })
                }
              >
                −
              </button>
              <span>{settings.lineHeight.toFixed(2)}</span>
              <button
                type="button"
                aria-label="增大行高"
                disabled={settings.lineHeight >= 2.0}
                onClick={() =>
                  onPatch({ lineHeight: Math.min(2.0, Number((settings.lineHeight + 0.05).toFixed(2))) })
                }
              >
                +
              </button>
            </div>
          </div>
          <div className="pref-row">
            <span className="pref-row-label">光标样式</span>
            <div className="segmented">
              {(['bar', 'block', 'underline'] as const).map((cs) => (
                <button
                  key={cs}
                  type="button"
                  className={settings.cursorStyle === cs ? 'active' : ''}
                  onClick={() => onPatch({ cursorStyle: cs })}
                >
                  {cs === 'bar' ? '竖线' : cs === 'block' ? '方块' : '下划线'}
                </button>
              ))}
            </div>
          </div>
          <PrefSwitchRow
            label="光标闪烁"
            checked={settings.cursorBlink}
            onToggle={() => onPatch({ cursorBlink: !settings.cursorBlink })}
          />
        </div>
      </div>

      <div className="pref-section">
        <div className="pref-section-title">交互与渲染</div>
        <div className="pref-group">
          <PrefSwitchRow
            label="选中即复制"
            checked={settings.copyOnSelect}
            onToggle={() => onPatch({ copyOnSelect: !settings.copyOnSelect })}
          />
          <PrefSwitchRow
            label="有选区时 Ctrl+C 复制"
            checked={Boolean(settings.ctrlCCopyOnSelection)}
            onToggle={() => onPatch({ ctrlCCopyOnSelection: !settings.ctrlCCopyOnSelection })}
          />
          <PrefSwitchRow
            label="右键快捷复制 / 粘贴"
            checked={settings.rightClickPaste}
            onToggle={() => onPatch({ rightClickPaste: !settings.rightClickPaste })}
          />
          <PrefSwitchRow
            label="状态栏性能监控"
            checked={settings.showTelemetry}
            onToggle={() => onPatch({ showTelemetry: !settings.showTelemetry })}
          />
          <PrefSwitchRow
            label="终端语法高亮"
            checked={settings.syntaxHighlight !== false}
            onToggle={() => onPatch({ syntaxHighlight: settings.syntaxHighlight === false })}
          />
          <PrefSwitchRow
            label="WebGL 渲染（实验性）"
            checked={settings.webglEnabled}
            onToggle={() => onPatch({ webglEnabled: !settings.webglEnabled })}
          />
        </div>
      </div>
    </>
  );
};

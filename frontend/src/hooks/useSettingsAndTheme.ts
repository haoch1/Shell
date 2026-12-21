import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { AppSettings } from '../types/shell';
import { errorMessage, getApi, hasDesktopBridge } from '../lib/bridge';
import { resolveTerminalTheme, syncTerminalThemeForAppearance } from '../lib/themes';
import { DEFAULT_TERMINAL_FONT } from '../lib/terminalFont';
import { useLatestRef } from './useLatestRef';

const APPEARANCE_STORAGE_KEY = 'shell:appearance:v2';

export const DEFAULT_SETTINGS: AppSettings = {
  theme: 'light',
  terminalTheme: 'auto',
  fontFamily: DEFAULT_TERMINAL_FONT,
  fontSize: 13,
  lineHeight: 1.28,
  cursorStyle: 'bar',
  cursorBlink: true,
  scrollback: 10000,
  copyOnSelect: false,
  ctrlCCopyOnSelection: false,
  rightClickPaste: false,
  showTelemetry: true,
  hideHostIp: false,
  syntaxHighlight: true,
  autoReconnect: true,
  confirmMultilinePaste: true,
  defaultLocalShell: '',
  groupOrder: [],
  webglEnabled: false,
  defaultKeepAlive: 30,
  confirmOnClose: true,
  closeToTray: true,
  autoCheckUpdate: true,
};

function readCachedAppearance(): Pick<AppSettings, 'theme' | 'terminalTheme'> | null {
  try {
    const raw = window.localStorage?.getItem(APPEARANCE_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<Pick<AppSettings, 'theme' | 'terminalTheme'>> | null;
    if (!parsed || typeof parsed !== 'object') return null;
    const theme: AppSettings['theme'] =
      parsed.theme === 'dark' || parsed.theme === 'light' || parsed.theme === 'system'
        ? parsed.theme
        : DEFAULT_SETTINGS.theme;
    const terminalTheme =
      typeof parsed.terminalTheme === 'string' && parsed.terminalTheme.trim()
        ? parsed.terminalTheme.trim()
        : DEFAULT_SETTINGS.terminalTheme;
    return { theme, terminalTheme };
  } catch {
    return null;
  }
}

export function writeCachedAppearance(theme: AppSettings['theme'], terminalTheme: string): void {
  try {
    const sysDark = window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false;
    const baseDark = theme === 'dark' || (theme === 'system' && sysDark);
    const normalizedTerm =
      !terminalTheme || terminalTheme === 'auto'
        ? 'auto'
        : resolveTerminalTheme(terminalTheme, baseDark).id;
    window.localStorage?.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({ theme, terminalTheme: normalizedTerm }),
    );
  } catch {
    // ignore storage restrictions
  }
}

function getInitialSettings(): AppSettings {
  const cached = readCachedAppearance();
  return cached ? { ...DEFAULT_SETTINGS, ...cached } : DEFAULT_SETTINGS;
}

export function useSettingsAndTheme(toast: (text: string) => void) {
  const [settings, setSettings] = useState<AppSettings>(getInitialSettings);
  const [settingsLoaded, setSettingsLoaded] = useState(false);
  const settingsWrite = useRef(Promise.resolve());
  const settingsRevisionRef = useRef(0);
  const settingsRef = useLatestRef(settings);

  const [sysDark, setSysDark] = useState(
    () => window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false,
  );
  useEffect(() => {
    const mq = window.matchMedia?.('(prefers-color-scheme: dark)');
    if (!mq) return;
    const handler = (e: MediaQueryListEvent) => setSysDark(e.matches);
    mq.addEventListener('change', handler);
    return () => mq.removeEventListener('change', handler);
  }, []);

  const baseDark = settings.theme === 'dark' || (settings.theme === 'system' && sysDark);
  const activePalette = useMemo(
    () => resolveTerminalTheme(settings.terminalTheme, baseDark),
    [settings.terminalTheme, baseDark],
  );
  const effectiveDark = activePalette.isDark;
  const effectiveDarkRef = useLatestRef(effectiveDark);

  const workspaceSettings = useMemo(
    () => (settings.theme === 'system' ? { ...settings } : settings),
    [settings, effectiveDark],
  );

  // Atomic theme switch: suppress CSS transitions across a single forced reflow so light/dark swap never tears.
  useLayoutEffect(() => {
    const root = document.documentElement;
    const nextTheme = effectiveDark ? 'dark' : 'light';
    const changed = root.dataset.theme !== nextTheme || root.dataset.palette !== activePalette.id;
    if (changed) {
      root.classList.add('theme-switching');
    }
    root.dataset.theme = nextTheme;
    root.dataset.palette = activePalette.id;
    if (changed) {
      void root.offsetWidth;
      root.classList.remove('theme-switching');
    }
  }, [effectiveDark, activePalette.id]);

  const applyLoadedSettings = useCallback((cfg: AppSettings | null, revBefore: number) => {
    if (!cfg) return;
    if (settingsRevisionRef.current === revBefore) {
      const merged = { ...DEFAULT_SETTINGS, ...cfg };
      setSettings(merged);
      writeCachedAppearance(merged.theme, merged.terminalTheme);
    }
    setSettingsLoaded(true);
  }, []);

  const applyExternalSettings = useCallback((next: AppSettings | null | undefined) => {
    if (!next) return;
    const merged = { ...DEFAULT_SETTINGS, ...next };
    setSettings(merged);
    writeCachedAppearance(merged.theme, merged.terminalTheme);
  }, []);

  const updateSettings = useCallback(
    async (changes: Partial<AppSettings>) => {
      settingsRevisionRef.current += 1;
      const touchesAppearance = 'theme' in changes || 'terminalTheme' in changes;
      if (touchesAppearance) {
        const nextTheme = changes.theme ?? settingsRef.current.theme;
        const nextTerm = changes.terminalTheme ?? settingsRef.current.terminalTheme;
        writeCachedAppearance(nextTheme, nextTerm);
      }
      setSettings((current) => ({ ...current, ...changes }));
      if (!hasDesktopBridge()) return;
      settingsWrite.current = settingsWrite.current
        .then(async () => {
          const saved = await getApi().UpdatePreferences(changes);
          setSettings((current) => {
            const keys = Object.keys(changes) as (keyof AppSettings)[];
            const confirmed = keys.filter((key) => current[key] === changes[key]);
            const next = { ...current, ...Object.fromEntries(confirmed.map((key) => [key, saved[key]])) };
            if (touchesAppearance) {
              writeCachedAppearance(next.theme, next.terminalTheme);
            }
            return next;
          });
        })
        .catch((error) => toast(`保存设置失败：${errorMessage(error)}`));
      await settingsWrite.current;
    },
    [settingsRef, toast],
  );

  const handleReorderGroups = useCallback(
    (next: string[]) => {
      void updateSettings({ groupOrder: next });
    },
    [updateSettings],
  );

  const handleToggleHideIp = useCallback(() => {
    void updateSettings({ hideHostIp: !settingsRef.current.hideHostIp });
  }, [settingsRef, updateSettings]);

  const handleToggleTheme = useCallback(() => {
    const nextDark = !effectiveDarkRef.current;
    void updateSettings({
      theme: nextDark ? 'dark' : 'light',
      terminalTheme: syncTerminalThemeForAppearance(settingsRef.current.terminalTheme, nextDark),
    });
  }, [effectiveDarkRef, settingsRef, updateSettings]);

  const handleFontZoom = useCallback(
    (delta: number) => {
      const nextSize =
        delta === 0
          ? DEFAULT_SETTINGS.fontSize
          : Math.max(10, Math.min(28, settingsRef.current.fontSize + delta));
      void updateSettings({ fontSize: nextSize });
      toast(`终端字号 ${nextSize}px`);
    },
    [settingsRef, toast, updateSettings],
  );

  return {
    settings,
    settingsRef,
    settingsLoaded,
    settingsRevisionRef,
    effectiveDark,
    workspaceSettings,
    applyLoadedSettings,
    applyExternalSettings,
    updateSettings,
    handleReorderGroups,
    handleToggleHideIp,
    handleToggleTheme,
    handleFontZoom,
  };
}

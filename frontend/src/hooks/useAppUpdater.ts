import { useCallback, useEffect, useRef, useState } from 'react';
import type { UpdateInfo, UpdateProgress } from '../types/shell';
import { errorMessage, getApi, hasDesktopBridge, onDesktopEvent } from '../lib/bridge';

interface UseAppUpdaterOptions {
  settingsLoaded: boolean;
  autoCheckUpdate?: boolean;
  toast: (text: string) => void;
}

export function useAppUpdater({ settingsLoaded, autoCheckUpdate, toast }: UseAppUpdaterOptions) {
  const [updateInfo, setUpdateInfo] = useState<UpdateInfo | null>(null);
  const [updateProgress, setUpdateProgress] = useState<UpdateProgress | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [updatingApp, setUpdatingApp] = useState(false);
  const [updateError, setUpdateError] = useState('');

  const autoCheckedRef = useRef(false);
  const checkingUpdateRef = useRef(false);

  const handleCheckUpdate = useCallback(
    async (silent = false) => {
      if (!hasDesktopBridge()) return;
      const api = getApi();
      if (typeof api.CheckForUpdate !== 'function') return;

      if (checkingUpdateRef.current) return;
      checkingUpdateRef.current = true;

      if (silent) {
        try {
          const info = await api.CheckForUpdate();
          setUpdateInfo(info);
          if (info.hasUpdate) {
            toast(`发现新版本 v${info.latestVersion}，可在「关于 Shell」中一键更新`);
          }
        } catch {
          // Silent background check failures should not surface errors or flash UI.
        } finally {
          checkingUpdateRef.current = false;
        }
        return;
      }

      setCheckingUpdate(true);
      setUpdateError('');
      const startedAt = Date.now();
      let failed = false;
      let nextInfo: UpdateInfo | null = null;
      let nextError = '';

      try {
        try {
          nextInfo = await api.CheckForUpdate();
        } catch (ex) {
          failed = true;
          nextError = errorMessage(ex);
        }

        const minMs = failed ? 480 : 720;
        const waitMs = Math.max(0, minMs - (Date.now() - startedAt));
        if (waitMs > 0) {
          await new Promise<void>((resolve) => window.setTimeout(resolve, waitMs));
        }

        if (failed) {
          setUpdateError(nextError);
        } else if (nextInfo) {
          setUpdateInfo(nextInfo);
          toast(
            nextInfo.hasUpdate
              ? `发现新版本 v${nextInfo.latestVersion}`
              : `已是最新版本 v${nextInfo.currentVersion}`,
          );
        }
      } finally {
        checkingUpdateRef.current = false;
        setCheckingUpdate(false);
      }
    },
    [toast],
  );

  const handleApplyUpdate = useCallback(async () => {
    if (!hasDesktopBridge()) return;
    const api = getApi();
    if (typeof api.DownloadAndApplyUpdate !== 'function') return;
    setUpdatingApp(true);
    setUpdateError('');
    setUpdateProgress({ phase: 'checking', downloaded: 0, total: 0, percent: 0, message: '准备下载更新…' });
    try {
      await api.DownloadAndApplyUpdate();
    } catch (ex) {
      const msg = errorMessage(ex);
      setUpdateError(msg);
      setUpdateProgress(null);
      setUpdatingApp(false);
      toast(msg);
    }
  }, [toast]);

  // Automatic background update check once after startup when enabled.
  useEffect(() => {
    if (!settingsLoaded || autoCheckedRef.current || autoCheckUpdate === false || !hasDesktopBridge()) return;
    const timer = window.setTimeout(() => {
      autoCheckedRef.current = true;
      void handleCheckUpdate(true);
    }, 3200);
    return () => window.clearTimeout(timer);
  }, [settingsLoaded, autoCheckUpdate, handleCheckUpdate]);

  // Subscribe to in-app update download/verify progress.
  useEffect(() => {
    if (!hasDesktopBridge()) return;
    return onDesktopEvent<[UpdateProgress]>('update:progress', (prog) => {
      if (!prog) return;
      setUpdateProgress(prog);
      if (prog.phase === 'error') {
        setUpdateError(prog.message || '更新失败');
        setUpdatingApp(false);
      }
    });
  }, []);

  return {
    updateInfo,
    updateProgress,
    checkingUpdate,
    updatingApp,
    updateError,
    handleCheckUpdate,
    handleApplyUpdate,
  };
}

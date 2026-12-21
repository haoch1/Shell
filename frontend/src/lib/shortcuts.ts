const DIGIT_CODE_RE = /^Digit([1-9])$/;
const DIGIT_KEY_RE = /^([1-9])$/;

export function getShortcutDigit(e: KeyboardEvent): number | null {
  const match = DIGIT_CODE_RE.exec(e.code) ?? DIGIT_KEY_RE.exec(e.key);
  return match ? Number(match[1]) : null;
}

export function isAppShortcutEvent(e: KeyboardEvent): boolean {
  const mod = e.ctrlKey || e.metaKey;
  const key = e.key.toLowerCase();

  // Ctrl+Tab / Ctrl+Shift+Tab (and Cmd+Tab where delivered)
  if (mod && !e.altKey && e.key === 'Tab') {
    return true;
  }

  // Alt+1..9 or Alt+Arrow directional focus
  if (e.altKey && !mod && !e.shiftKey) {
    if (getShortcutDigit(e) !== null) return true;
    if (
      e.key === 'ArrowLeft' ||
      e.key === 'ArrowRight' ||
      e.key === 'ArrowUp' ||
      e.key === 'ArrowDown'
    ) {
      return true;
    }
    return false;
  }

  if (!mod || e.altKey) return false;

  if (!e.shiftKey) {
    if (getShortcutDigit(e) !== null) return true;
    return (
      e.key === ',' ||
      e.code === 'Comma' ||
      key === 'k' ||
      e.code === 'KeyK' ||
      key === 'b' ||
      e.code === 'KeyB' ||
      key === 'n' ||
      e.code === 'KeyN'
    );
  }

  return (
    key === 't' ||
    e.code === 'KeyT' ||
    key === 'f' ||
    e.code === 'KeyF' ||
    key === 'd' ||
    e.code === 'KeyD' ||
    key === 'e' ||
    e.code === 'KeyE' ||
    key === 'w' ||
    e.code === 'KeyW' ||
    e.key === 'Enter' ||
    e.code === 'Enter'
  );
}

import assert from 'node:assert/strict';
import test from 'node:test';

import { clampMenuPosition } from '../src/lib/menuPosition.ts';
import { terminalBus } from '../src/lib/terminalBus.ts';

function createStubController() {
  const calls = [];
  return {
    calls,
    ctrl: {
      term: {},
      search: {},
      fit: (options) => calls.push(options ?? {}),
      focus: () => {},
      writeData: () => {},
      writeln: () => {},
      getSelection: () => '',
      getTranscript: () => '',
      clear: () => {},
    },
  };
}

test('terminalBus tracks reference-counted layout transitions and settles once at zero', () => {
  const s1 = createStubController();
  const s2 = createStubController();
  terminalBus.register('session-1', s1.ctrl);
  terminalBus.register('session-2', s2.ctrl);

  try {
    assert.equal(terminalBus.isLayoutTransitioning(), false);

    terminalBus.beginLayoutTransition('drawer');
    assert.equal(terminalBus.isLayoutTransitioning(), true);

    terminalBus.beginLayoutTransition('sidebar');
    assert.equal(terminalBus.isLayoutTransitioning(), true);

    // Ending one key while another transition remains active must NOT settle early.
    terminalBus.endLayoutTransition('drawer', { animateSettle: true });
    assert.equal(terminalBus.isLayoutTransitioning(), true);
    assert.equal(s1.calls.length, 0);
    assert.equal(s2.calls.length, 0);

    // Repeating an already-ended key is an idempotent no-op.
    terminalBus.endLayoutTransition('drawer', { animateSettle: true });
    assert.equal(terminalBus.isLayoutTransitioning(), true);
    assert.equal(s1.calls.length, 0);

    // Ending the final active key settles all sessions once with animateSettle forwarded.
    terminalBus.endLayoutTransition('sidebar', { animateSettle: true });
    assert.equal(terminalBus.isLayoutTransitioning(), false);
    assert.deepEqual(s1.calls, [{ animateSettle: true }]);
    assert.deepEqual(s2.calls, [{ animateSettle: true }]);

    // Ending an unknown/already-settled key does not trigger spurious refits.
    terminalBus.endLayoutTransition('sidebar', { animateSettle: true });
    assert.equal(s1.calls.length, 1);

    // fitSession targets only the named session.
    terminalBus.fitSession('session-1', { animateSettle: false });
    assert.equal(s1.calls.length, 2);
    assert.deepEqual(s1.calls[1], { animateSettle: false });
    assert.equal(s2.calls.length, 1);
  } finally {
    terminalBus.endLayoutTransition('drawer');
    terminalBus.endLayoutTransition('sidebar');
    terminalBus.unregister('session-1');
    terminalBus.unregister('session-2');
  }
});

test('clampMenuPosition keeps context menus inside normal, narrow, and oversized viewports', () => {
  assert.deepEqual(
    clampMenuPosition({ x: 100, y: 120 }, { width: 190, height: 260 }, { width: 1280, height: 820 }),
    { left: 100, top: 120 },
  );

  // Near bottom-right corner
  assert.deepEqual(
    clampMenuPosition({ x: 1250, y: 780 }, { width: 200, height: 310 }, { width: 1280, height: 820 }),
    { left: 1072, top: 502 },
  );

  // Narrow / short viewport or negative coordinates never clamp past top/left padding
  assert.deepEqual(
    clampMenuPosition({ x: -10, y: 400 }, { width: 220, height: 340 }, { width: 320, height: 280 }),
    { left: 8, top: 8 },
  );

  // Custom padding
  assert.deepEqual(
    clampMenuPosition({ x: 2, y: 3 }, { width: 100, height: 100 }, { width: 500, height: 500 }, 12),
    { left: 12, top: 12 },
  );
});

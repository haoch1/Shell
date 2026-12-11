import assert from 'node:assert/strict';
import test from 'node:test';

import { clampMenuPosition } from '../src/lib/menuPosition.ts';
import { decodeBase64, encodeBase64, terminalBus, UTF8_DECODER, UTF8_ENCODER } from '../src/lib/terminalBus.ts';

function createStubController(selection = '') {
  const calls = [];
  const written = [];
  return {
    calls,
    written,
    ctrl: {
      term: {},
      search: {},
      fit: (options) => calls.push(options ?? {}),
      focus: () => {},
      writeData: (bytes) => written.push(bytes),
      writeln: () => {},
      getSelection: () => selection,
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

test('terminalBus.rebind migrates controller, flushes queued output, and preserves active layout transitions', () => {
  const stub = createStubController('selected error line');
  const earlyChunk = new Uint8Array([104, 105]);
  const liveChunk = new Uint8Array([33]);

  terminalBus.register('old-session', stub.ctrl);

  try {
    // Queue output arriving for the new session before rebind runs
    terminalBus.writeBytes('new-session', earlyChunk);
    assert.equal(stub.written.length, 0);

    // Start a layout transition prior to rebinding
    terminalBus.beginLayoutTransition('split-drag');
    assert.equal(terminalBus.isLayoutTransitioning(), true);

    assert.equal(terminalBus.rebind('old-session', 'new-session'), true);
    assert.equal(terminalBus.get('old-session'), undefined);
    assert.equal(terminalBus.get('new-session'), stub.ctrl);
    assert.equal(terminalBus.get('new-session')?.getSelection(), 'selected error line');

    // Queued output for new-session was replayed immediately upon rebind
    assert.deepEqual(stub.written, [earlyChunk]);

    // Subsequent writes route to the rebound controller
    terminalBus.writeBytes('new-session', liveChunk);
    assert.deepEqual(stub.written, [earlyChunk, liveChunk]);

    // Active layout transition remained intact and did not settle prematurely
    assert.equal(terminalBus.isLayoutTransitioning(), true);
    assert.equal(stub.calls.length, 0);

    // Unregistering the old session id after rebind must not remove the rebound controller
    terminalBus.unregister('old-session');
    assert.equal(terminalBus.get('new-session'), stub.ctrl);

    // Ending the layout transition settles the rebound controller
    terminalBus.endLayoutTransition('split-drag', { animateSettle: true });
    assert.equal(terminalBus.isLayoutTransitioning(), false);
    assert.deepEqual(stub.calls, [{ animateSettle: true }]);
  } finally {
    terminalBus.endLayoutTransition('split-drag');
    terminalBus.unregister('old-session');
    terminalBus.unregister('new-session');
  }
});

test('terminalBus.rebind returns false for missing or empty ids and handles idempotent same-id rebind', () => {
  const stub = createStubController();
  terminalBus.register('same-session', stub.ctrl);
  try {
    assert.equal(terminalBus.rebind('', 'new-id'), false);
    assert.equal(terminalBus.rebind('same-session', ''), false);
    assert.equal(terminalBus.rebind('missing-session', 'new-id'), false);
    assert.equal(terminalBus.rebind('same-session', 'same-session'), true);
    assert.equal(terminalBus.get('same-session'), stub.ctrl);
  } finally {
    terminalBus.unregister('same-session');
  }
});

test('terminalBus.endLayoutTransition supports skipFit and shared UTF-8/base64 codecs round-trip', () => {
  const stub = createStubController();
  terminalBus.register('skip-fit-session', stub.ctrl);
  try {
    terminalBus.beginLayoutTransition('drawer');
    assert.equal(terminalBus.isLayoutTransitioning(), true);
    terminalBus.endLayoutTransition('drawer', { skipFit: true });
    assert.equal(terminalBus.isLayoutTransitioning(), false);
    assert.equal(stub.calls.length, 0);
  } finally {
    terminalBus.endLayoutTransition('drawer');
    terminalBus.unregister('skip-fit-session');
  }

  const text = 'Shell SSH 终端 ✓ 10.0.0.1';
  const encoded = encodeBase64(text);
  const decoded = UTF8_DECODER.decode(decodeBase64(encoded));
  assert.equal(decoded, text);
  assert.deepEqual(decodeBase64(encodeBase64(UTF8_ENCODER.encode(text))), UTF8_ENCODER.encode(text));
});

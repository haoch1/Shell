import assert from 'node:assert/strict';
import test from 'node:test';
import { telemetryStore, toastStore, transferStore } from '../src/lib/runtimeStores.ts';

function makeTransfer(id, sessionId, status = 'running', done = 50) {
  return {
    transferId: id,
    sessionId,
    direction: 'upload',
    name: `${id}.bin`,
    remotePath: `/tmp/${id}.bin`,
    done,
    total: 100,
    status,
  };
}

test('transferStore upserts, caps at 16, clears finished/session items, and keeps snapshot stable on no-op', () => {
  let notifications = 0;
  const off = transferStore.subscribe(() => {
    notifications++;
  });

  try {
    for (let i = 1; i <= 18; i++) {
      transferStore.upsert(makeTransfer(`t-${i}`, i % 2 === 0 ? 's2' : 's1', i <= 16 ? 'done' : 'running'));
    }
    const snap1 = transferStore.getSnapshot();
    assert.equal(snap1.length, 16);
    assert.equal(snap1[0].transferId, 't-3');
    assert.equal(snap1[15].transferId, 't-18');

    // In-place update preserves position
    transferStore.upsert(makeTransfer('t-18', 's2', 'running', 90));
    const snap2 = transferStore.getSnapshot();
    assert.equal(snap2.length, 16);
    assert.equal(snap2[15].done, 90);

    // No-op remove does not notify or allocate a new snapshot
    const countBefore = notifications;
    transferStore.remove('does-not-exist');
    assert.equal(notifications, countBefore);
    assert.equal(transferStore.getSnapshot(), snap2);

    // clearFinished leaves only running transfers
    transferStore.clearFinished();
    const runningSnap = transferStore.getSnapshot();
    assert.deepEqual(
      runningSnap.map((t) => t.transferId),
      ['t-17', 't-18'],
    );

    // clearForSession removes only matching session's items
    transferStore.clearForSession('s1');
    assert.deepEqual(
      transferStore.getSnapshot().map((t) => t.transferId),
      ['t-18'],
    );

    transferStore.clearForSession('s2');
    assert.equal(transferStore.getSnapshot().length, 0);
  } finally {
    off();
  }
});

test('telemetryStore isolates per-session listeners, preserves EMPTY_TELEMETRY, and skips no-op latency writes', () => {
  const emptyA = telemetryStore.getSession('nonexistent');
  const emptyB = telemetryStore.getSession('');
  assert.equal(emptyA, emptyB);

  let s1Hits = 0;
  let s2Hits = 0;
  const off1 = telemetryStore.subscribe('s1', () => {
    s1Hits++;
  });
  const off2 = telemetryStore.subscribe('s2', () => {
    s2Hits++;
  });

  try {
    telemetryStore.setLatency('s1', 24);
    assert.equal(s1Hits, 1);
    assert.equal(s2Hits, 0);
    const snap1 = telemetryStore.getSession('s1');
    assert.equal(snap1.latencyMs, 24);

    // Identical latency update is a no-op with identical snapshot reference
    telemetryStore.setLatency('s1', 24);
    assert.equal(s1Hits, 1);
    assert.equal(telemetryStore.getSession('s1'), snap1);

    const stats = {
      cpuPercent: 12.5,
      memUsedMB: 1024,
      memTotalMB: 4096,
      diskUsedGB: 10,
      diskTotalGB: 40,
      load1: '0.10',
      load5: '0.12',
      load15: '0.15',
      uptimeSec: 3600,
      netRxBytes: 1000,
      netTxBytes: 2000,
      hostname: 'node-1',
      os: 'Ubuntu 24.04',
    };
    telemetryStore.setStats('s1', stats, { rxPerSec: 120, txPerSec: 80 });
    assert.equal(s1Hits, 2);
    assert.equal(s2Hits, 0);
    assert.deepEqual(telemetryStore.getSession('s1'), {
      stats,
      netRate: { rxPerSec: 120, txPerSec: 80 },
      latencyMs: 24,
    });

    telemetryStore.clearSession('s1');
    assert.equal(s1Hits, 3);
    assert.equal(telemetryStore.getSession('s1'), emptyA);

    // Repeating clearSession is a no-op
    telemetryStore.clearSession('s1');
    assert.equal(s1Hits, 3);
  } finally {
    off1();
    off2();
    telemetryStore.clearSession('s1');
    telemetryStore.clearSession('s2');
  }
});

test('toastStore caps at 3 items, supports manual dismiss, and ignores empty messages', () => {
  let hits = 0;
  const off = toastStore.subscribe(() => {
    hits++;
  });
  try {
    toastStore.push('', 'info', 0);
    assert.equal(hits, 0);

    toastStore.push('one', 'info', 0);
    toastStore.push('two', 'ok', 0);
    toastStore.push('three', 'err', 0);
    toastStore.push('four', 'info', 0);

    const snap = toastStore.getSnapshot();
    assert.deepEqual(
      snap.map((t) => t.text),
      ['two', 'three', 'four'],
    );
    assert.equal(snap[0].kind, 'ok');
    assert.equal(snap[1].kind, 'err');

    for (const item of [...snap]) {
      toastStore.dismiss(item.id);
    }
    assert.equal(toastStore.getSnapshot().length, 0);
  } finally {
    off();
  }
});

import assert from 'node:assert/strict';
import test from 'node:test';
import {
  connectedProfilePanes,
  detachPaneToTab,
  equalizeSplitAt,
  findAdjacentPane,
  movePane,
  nearestEdge,
  paneGeometry,
} from '../src/lib/paneLayout.ts';

const leaf = paneId => ({type: 'leaf', paneId, sessionId: 'session-' + paneId});
const branch = (first, second) => ({type: 'split', id: 'divider-' + first.paneId, direction: 'horizontal', ratio: 0.5, first, second});
const tab = (id, root, activePaneId) => ({id, root, title: id, activePaneId, broadcast: false});
const a = {tabId: 'A', paneId: 'a'};
const b = {tabId: 'B', paneId: 'b'};

test('sidebar picks a connected pane for exactly the saved target and prioritizes a second open instance', () => {
  const profile = {id: 'saved', host: 'server.example', user: 'admin', port: 22, auth: 'key'};
  const tabs = [tab('A', leaf('a'), 'a'), tab('B', branch(leaf('b'), leaf('c')), 'b'), tab('C', leaf('d'), 'd')];
  const sessions = Object.fromEntries(['a', 'b', 'c', 'd'].map((p, i) => ['session-' + p, {
    state: 'connected', startedAt: i + 1, profile,
  }]));
  const choose = () => connectedProfilePanes([profile], tabs, sessions, 'A').get(profile.id)?.source;
  assert.deepEqual(choose(), {tabId: 'C', paneId: 'd'});
  sessions['session-d'].profile = {...profile, user: 'other'};
  assert.deepEqual(choose(), b);
  sessions['session-b'].profile = {...profile, id: 'other-record'};
  assert.deepEqual(choose(), {tabId: 'B', paneId: 'c'});
  sessions['session-c'].state = 'connecting';
  assert.deepEqual(choose(), a);
  sessions['session-a'].state = 'closed';
  assert.equal(choose(), undefined);
});

test('four edges place the original session on the chosen side and keep tab order', () => {
  const tabs = [tab('A', leaf('a'), 'a'), tab('B', leaf('b'), 'b'), tab('C', leaf('c'), 'c')];
  for (const [edge, x, y, direction, first] of [
    ['left', 0.05, 0.5, 'horizontal', 'a'], ['right', 0.95, 0.5, 'horizontal', 'b'],
    ['top', 0.5, 0.05, 'vertical', 'a'], ['bottom', 0.5, 0.95, 'vertical', 'b'],
  ]) {
    assert.equal(nearestEdge(x, y), edge);
    const moved = movePane(tabs, a, b, edge, 'new');
    assert.deepEqual(moved.map(t => t.id), ['B', 'C']);
    assert.equal(moved[1], tabs[2]);
    assert.equal(moved[0].root.direction, direction);
    assert.equal(moved[0].root.first.paneId, first);
    assert.equal(moved[0].activePaneId, 'a');
    assert.deepEqual(paneGeometry(moved[0].root).panes.map(p => p.leaf.sessionId).sort(), ['session-a', 'session-b']);
  }
});

test('moving one pane collapses the source tree and repairs focus and broadcast', () => {
  const source = {...tab('A', branch(leaf('a'), leaf('c')), 'a'), broadcast: true};
  const [left, right] = movePane([source, tab('B', leaf('b'), 'b')], a, b, 'bottom', 'new');
  assert.deepEqual(left, {...source, root: leaf('c'), activePaneId: 'c', broadcast: false});
  assert.deepEqual(right.root.second, leaf('a'));
});

test('full targets reject new panes but allow rearranging an existing one', () => {
  const six = ['b', 'c', 'd', 'e', 'f', 'g'].map(leaf).reduceRight((r, l) => branch(l, r));
  const tabs = [tab('A', leaf('a'), 'a'), tab('B', six, 'b')];
  assert.equal(movePane(tabs, a, b, 'right', 'new'), tabs);
  assert.equal(movePane(tabs, a, a, 'right', 'new'), tabs);
  assert.equal(movePane(tabs, {...a, paneId: 'closed'}, b, 'right', 'new'), tabs);
  assert.equal(movePane(tabs, b, {tabId: 'A', paneId: 'closed'}, 'right', 'new'), tabs);
  const moved = movePane(tabs, {tabId: 'B', paneId: 'g'}, b, 'top', 'new');
  const panes = paneGeometry(moved[1].root).panes;
  assert.equal(moved[1].activePaneId, 'g');
  assert.deepEqual(panes.map(p => p.leaf.paneId).sort(), ['b', 'c', 'd', 'e', 'f', 'g']);
  assert.equal(panes.reduce((area, p) => area + p.bounds.width * p.bounds.height, 0), 1);
});

test('detachPaneToTab pops a split leaf into an adjacent standalone tab while preserving sessionId', () => {
  const source = {...tab('A', branch(leaf('a'), leaf('b')), 'a'), broadcast: true};
  const tail = tab('C', leaf('c'), 'c');
  const next = detachPaneToTab([source, tail], 'A', 'a', 'D', 'Detached A', 'blue');
  assert.deepEqual(next.map(t => t.id), ['A', 'D', 'C']);
  assert.deepEqual(next[0], {...source, root: leaf('b'), activePaneId: 'b', broadcast: false});
  assert.deepEqual(next[1], {
    id: 'D',
    title: 'Detached A',
    color: 'blue',
    root: leaf('a'),
    activePaneId: 'a',
    broadcast: false,
  });
  assert.equal(next[2], tail);
});

test('detachPaneToTab preserves remaining split broadcast/focus and ignores invalid or single-pane targets', () => {
  const three = {...tab('A', branch(leaf('a'), branch(leaf('b'), leaf('c'))), 'a'), broadcast: true};
  const next = detachPaneToTab([three], 'A', 'c', 'D', 'Detached C');
  assert.deepEqual(next.map(t => t.id), ['A', 'D']);
  assert.equal(next[0].activePaneId, 'a');
  assert.equal(next[0].broadcast, true);
  assert.deepEqual(paneGeometry(next[0].root).panes.map(p => p.leaf.sessionId), ['session-a', 'session-b']);
  assert.deepEqual(next[1].root, leaf('c'));

  const single = [tab('S', leaf('s'), 's')];
  assert.equal(detachPaneToTab(single, 'S', 's', 'D', 'Nope'), single);
  assert.equal(detachPaneToTab([three], 'missing', 'a', 'D', 'Nope')[0], three);
  assert.equal(detachPaneToTab([three], 'A', 'missing', 'D', 'Nope')[0], three);
});

const split = (id, direction, ratio, first, second) => ({type: 'split', id, direction, ratio, first, second});

test('findAdjacentPane navigates all four directions across 2x2 grids, 3-column splits, and edges', () => {
  assert.equal(findAdjacentPane(leaf('only'), 'only', 'right'), null);
  assert.equal(findAdjacentPane(leaf('only'), 'missing', 'left'), null);

  // 2x2 grid:
  //   a | b
  //   --+--
  //   c | d
  const grid = split(
    'root-v',
    'vertical',
    0.5,
    split('top-h', 'horizontal', 0.5, leaf('a'), leaf('b')),
    split('bot-h', 'horizontal', 0.5, leaf('c'), leaf('d')),
  );

  assert.equal(findAdjacentPane(grid, 'a', 'right'), 'b');
  assert.equal(findAdjacentPane(grid, 'a', 'down'), 'c');
  assert.equal(findAdjacentPane(grid, 'a', 'left'), null);
  assert.equal(findAdjacentPane(grid, 'a', 'up'), null);

  assert.equal(findAdjacentPane(grid, 'b', 'left'), 'a');
  assert.equal(findAdjacentPane(grid, 'b', 'down'), 'd');
  assert.equal(findAdjacentPane(grid, 'b', 'right'), null);
  assert.equal(findAdjacentPane(grid, 'b', 'up'), null);

  assert.equal(findAdjacentPane(grid, 'c', 'up'), 'a');
  assert.equal(findAdjacentPane(grid, 'c', 'right'), 'd');
  assert.equal(findAdjacentPane(grid, 'c', 'left'), null);
  assert.equal(findAdjacentPane(grid, 'c', 'down'), null);

  assert.equal(findAdjacentPane(grid, 'd', 'up'), 'b');
  assert.equal(findAdjacentPane(grid, 'd', 'left'), 'c');
  assert.equal(findAdjacentPane(grid, 'd', 'right'), null);
  assert.equal(findAdjacentPane(grid, 'd', 'down'), null);

  // 3-column layout: a | b | c (never skips over immediate neighbor b)
  const threeCols = split('c1', 'horizontal', 0.33, leaf('a'), split('c2', 'horizontal', 0.5, leaf('b'), leaf('c')));
  assert.equal(findAdjacentPane(threeCols, 'a', 'right'), 'b');
  assert.equal(findAdjacentPane(threeCols, 'b', 'right'), 'c');
  assert.equal(findAdjacentPane(threeCols, 'c', 'left'), 'b');
  assert.equal(findAdjacentPane(threeCols, 'b', 'left'), 'a');
});

test('findAdjacentPane resolves T-junction and asymmetric nested splits intuitively', () => {
  // Tall left pane 'a', right column split unevenly into 'b' (top 30%) and 'c' (bottom 70%)
  const asymT = split(
    'root-h',
    'horizontal',
    0.5,
    leaf('a'),
    split('right-v', 'vertical', 0.3, leaf('b'), leaf('c')),
  );
  // a's vertical center (0.5) falls inside c [0.3, 1.0]
  assert.equal(findAdjacentPane(asymT, 'a', 'right'), 'c');
  assert.equal(findAdjacentPane(asymT, 'b', 'left'), 'a');
  assert.equal(findAdjacentPane(asymT, 'c', 'left'), 'a');
  assert.equal(findAdjacentPane(asymT, 'b', 'down'), 'c');
  assert.equal(findAdjacentPane(asymT, 'c', 'up'), 'b');

  // Symmetric T-junction breaks exact tie deterministically toward top-most pane 'b'
  const symT = split(
    'root-h',
    'horizontal',
    0.5,
    leaf('a'),
    split('right-v', 'vertical', 0.5, leaf('b'), leaf('c')),
  );
  assert.equal(findAdjacentPane(symT, 'a', 'right'), 'b');

  // Nested 3-row right column: a's center (0.5) hits middle pane 'm'
  const threeRowsRight = split(
    'root-h',
    'horizontal',
    0.5,
    leaf('a'),
    split('r1', 'vertical', 0.33, leaf('top'), split('r2', 'vertical', 0.5, leaf('mid'), leaf('bot'))),
  );
  assert.equal(findAdjacentPane(threeRowsRight, 'a', 'right'), 'mid');
});

test('equalizeSplitAt resets only the targeted split ratio to 0.5', () => {
  const tree = split(
    'outer',
    'horizontal',
    0.72,
    leaf('a'),
    split('inner', 'vertical', 0.28, leaf('b'), leaf('c')),
  );

  const eqInner = equalizeSplitAt(tree, 'inner');
  assert.equal(eqInner.ratio, 0.72);
  assert.equal(eqInner.second.ratio, 0.5);
  // Original tree is not mutated
  assert.equal(tree.second.ratio, 0.28);

  const eqOuter = equalizeSplitAt(tree, 'outer');
  assert.equal(eqOuter.ratio, 0.5);
  assert.equal(eqOuter.second.ratio, 0.28);

  const eqLeaf = equalizeSplitAt(leaf('solo'), 'outer');
  assert.deepEqual(eqLeaf, leaf('solo'));
});

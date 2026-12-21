import test from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import esbuild from 'esbuild';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const tooltipPath = path.resolve(__dirname, '../src/components/ui/Tooltip.tsx');

async function loadTooltipModule() {
  const reactUrl = import.meta.resolve('react');
  const reactDomUrl = import.meta.resolve('react-dom');
  const jsxRuntimeUrl = import.meta.resolve('react/jsx-runtime');

  const built = await esbuild.build({
    entryPoints: [tooltipPath],
    bundle: true,
    write: false,
    format: 'esm',
    platform: 'neutral',
    jsx: 'automatic',
    plugins: [
      {
        name: 'resolve-node-react',
        setup(build) {
          build.onResolve({ filter: /^react$/ }, () => ({ path: reactUrl, external: true }));
          build.onResolve({ filter: /^react-dom$/ }, () => ({ path: reactDomUrl, external: true }));
          build.onResolve({ filter: /^react\/jsx-runtime$/ }, () => ({ path: jsxRuntimeUrl, external: true }));
        },
      },
    ],
  });

  const code = built.outputFiles[0].text;
  const dataUrl = `data:text/javascript;base64,${Buffer.from(code, 'utf8').toString('base64')}`;
  return import(dataUrl);
}

const tooltipMod = await loadTooltipModule();
const {
  computeTooltipPosition,
  createTooltipDelayController,
  TOOLTIP_COLLISION_PADDING,
  TOOLTIP_OPEN_DELAY_MS,
  TOOLTIP_SKIP_DELAY_MS,
} = tooltipMod;

test('computeTooltipPosition centers tooltip on requested side with sideOffset when space allows', () => {
  const viewport = { width: 1200, height: 800 };
  const trigger = { left: 500, top: 400, width: 40, height: 28 };
  const tip = { width: 100, height: 26 };

  assert.deepEqual(computeTooltipPosition(trigger, tip, viewport, { side: 'top', align: 'center', sideOffset: 6 }), {
    left: 470,
    top: 368,
    side: 'top',
  });

  assert.deepEqual(computeTooltipPosition(trigger, tip, viewport, { side: 'bottom', align: 'start', sideOffset: 6 }), {
    left: 500,
    top: 434,
    side: 'bottom',
  });

  assert.deepEqual(computeTooltipPosition(trigger, tip, viewport, { side: 'right', align: 'center', sideOffset: 6 }), {
    left: 546,
    top: 401,
    side: 'right',
  });

  assert.deepEqual(computeTooltipPosition(trigger, tip, viewport, { side: 'left', align: 'end', sideOffset: 6 }), {
    left: 394,
    top: 402,
    side: 'left',
  });
});

test('computeTooltipPosition auto-flips on all four viewport edges when requested side overflows', () => {
  const viewport = { width: 800, height: 600 };
  const tip = { width: 120, height: 28 };

  // Top edge -> flips to bottom
  const topFlip = computeTooltipPosition({ left: 300, top: 10, width: 32, height: 28 }, tip, viewport, {
    side: 'top',
  });
  assert.equal(topFlip.side, 'bottom');
  assert.equal(topFlip.top, 44);

  // Bottom edge -> flips to top
  const bottomFlip = computeTooltipPosition({ left: 300, top: 565, width: 32, height: 28 }, tip, viewport, {
    side: 'bottom',
  });
  assert.equal(bottomFlip.side, 'top');
  assert.equal(bottomFlip.top, 531);

  // Left edge -> flips to right
  const leftFlip = computeTooltipPosition({ left: 10, top: 260, width: 32, height: 28 }, tip, viewport, {
    side: 'left',
  });
  assert.equal(leftFlip.side, 'right');
  assert.equal(leftFlip.left, 48);

  // Right edge -> flips to left
  const rightFlip = computeTooltipPosition({ left: 760, top: 260, width: 32, height: 28 }, tip, viewport, {
    side: 'right',
  });
  assert.equal(rightFlip.side, 'left');
  assert.equal(rightFlip.left, 634);
});

test('computeTooltipPosition clamps cross-axis coordinates within 8px viewport collision padding', () => {
  const viewport = { width: 400, height: 300 };
  const tip = { width: 180, height: 30 };

  // Trigger near left edge: left clamps to 8px
  const nearLeft = computeTooltipPosition({ left: 4, top: 150, width: 24, height: 24 }, tip, viewport, {
    side: 'top',
    align: 'center',
  });
  assert.equal(nearLeft.left, TOOLTIP_COLLISION_PADDING);

  // Trigger near right edge: right clamps to viewport.width - tip.width - 8
  const nearRight = computeTooltipPosition({ left: 372, top: 150, width: 24, height: 24 }, tip, viewport, {
    side: 'top',
    align: 'center',
  });
  assert.equal(nearRight.left, viewport.width - tip.width - TOOLTIP_COLLISION_PADDING);

  // Trigger near bottom edge with side="right": top clamps to viewport.height - tip.height - 8
  const nearBottom = computeTooltipPosition({ left: 100, top: 280, width: 24, height: 24 }, tip, viewport, {
    side: 'right',
    align: 'center',
  });
  assert.equal(nearBottom.top, viewport.height - tip.height - TOOLTIP_COLLISION_PADDING);
});

test('createTooltipDelayController enforces 300ms open delay and 120ms skip-delay across sibling triggers', () => {
  assert.equal(TOOLTIP_OPEN_DELAY_MS, 300);
  assert.equal(TOOLTIP_SKIP_DELAY_MS, 120);

  let clock = 1000;
  const ctrl = createTooltipDelayController(TOOLTIP_SKIP_DELAY_MS, () => clock);

  // Initially cold: should wait full delay
  assert.equal(ctrl.shouldSkipDelay(), false);

  // While a tooltip is open, sibling skips delay
  ctrl.noteOpen();
  assert.equal(ctrl.shouldSkipDelay(), true);

  // After closing, within 120ms skip-delay window, sibling still opens immediately
  ctrl.noteClose();
  clock += 80;
  assert.equal(ctrl.shouldSkipDelay(), true);
  clock += 40; // exactly 120ms
  assert.equal(ctrl.shouldSkipDelay(), true);

  // Past 120ms, back to normal 300ms delay
  clock += 1;
  assert.equal(ctrl.shouldSkipDelay(), false);

  // Reset clears skip window
  ctrl.noteOpen();
  ctrl.noteClose();
  assert.equal(ctrl.shouldSkipDelay(), true);
  ctrl.reset();
  assert.equal(ctrl.shouldSkipDelay(), false);
});

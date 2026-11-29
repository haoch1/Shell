import assert from 'node:assert/strict';

export async function verifyAIState({ call, evaluate, until, click, shot }) {
  const page = (fn, ...args) => evaluate('(' + fn.toString() + ')(...' + JSON.stringify(args) + ')');
  const wait = (label, fn, ...args) => until(() => page(fn, ...args), label);
  const fill = (selector, value) => page((selector, value) => {
    const el = document.querySelector(selector);
    const prototype = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(prototype, 'value').set.call(el, value);
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }, selector, value);
  const key = async (name, keyCode) => {
    const params = { key: name, code: name, windowsVirtualKeyCode: keyCode };
    await call('Input.dispatchKeyEvent', { ...params, type: 'keyDown' });
    await call('Input.dispatchKeyEvent', { ...params, type: 'keyUp' });
  };
  const optionSelector = (label) => page(label => {
    const viewport = document.querySelector('[data-radix-select-viewport]');
    const index = Array.from(viewport?.children || []).findIndex(el =>
      el.getAttribute('role') === 'option' && el.textContent.includes(label));
    return index < 0 ? '' : '[data-radix-select-viewport] > :nth-child(' + (index + 1) + ')';
  }, label);

  await page(() => { window.__beforeAIStateReload = true; });
  await call('Page.reload');
  await wait('fresh AI fixture workspace', () => !window.__beforeAIStateReload &&
    !document.querySelector('[role=tab]') && document.querySelectorAll('.host-row').length === 3);
  await page(async () => {
    const api = window.go.main.App;
    const fixture = window.aiStateFixture = {
      config: { ...(await api.AIConfig()), hasKey: true }, status: await api.GetAgentStatus(),
      modelRequests: [], modelWrites: [], policyWrites: [], inlineReads: [], turns: [], detections: 0, configReads: 0,
    };
    api.AIConfig = async () => { fixture.configReads++; return { ...fixture.config }; };
    api.GetAgentStatus = async () => fixture.status;
    api.SetAIModel = async (mode, target, model) => {
      fixture.modelWrites.push([mode, target, model]);
      fixture.config = { ...fixture.config, [mode === 'cli' ? 'cliModel' : 'model']: model };
      return { ...fixture.config };
    };
    api.SetAgentPermissionMode = async mode => {
      fixture.policyWrites.push(mode);
      fixture.status = { ...fixture.status, policy: { ...fixture.status.policy, mode } };
      return fixture.status;
    };
    api.DetectAICLIs = async () => { fixture.detections++; return []; };
    api.FetchAIModels = config => {
      if (fixture.inline) {
        fixture.inlineReads.push([config.mode, config.mode === 'cli' ? config.cliCommand : config.endpoint]);
        return Promise.resolve(config.mode === 'cli' ? ['fixture-cli-model'] : ['gpt-4.1-mini', 'gpt-4.1', 'gpt-4o-mini']);
      }
      return new Promise(resolve => {
        fixture.modelRequests.push({ blank: config.apiKey === '', keep: config.keepKey, resolve });
      });
    };
    api.RunAIAgent = async (id, goal, history) => {
      fixture.turns.push({ id, goal, history });
      if (fixture.turns.length === 1) {
        return new Promise((_resolve, reject) => { fixture.finishFirst = () => reject(new Error('first fixture failed')); });
      }
      return 'fixture reply';
    };
  });

  await click('#settingsBtn');
  await wait('settings without AI discovery', () => !!document.querySelector('#settingsDialog'));
  assert.deepEqual(await page(() => [window.aiStateFixture.configReads, window.aiStateFixture.detections]), [0, 0]);
  await click('.settings-nav-btn:nth-child(4)');
  await wait('fixture AI settings', () => !!document.querySelector('#endpoint'));
  assert.equal(await page(() => window.aiStateFixture.detections), 0);
  await fill('#apiKey', 'fixture-key');
  await fill('#endpoint', 'https://first.example.invalid/v1');
  await wait('clear the previous provider key', () => document.querySelector('#apiKey').value === '');
  await click('#fetchModelsBtn');
  await wait('first model refresh', () => window.aiStateFixture.modelRequests.length === 1);
  await fill('#endpoint', 'https://second.example.invalid/v1');
  await wait('new provider can start its own refresh', () => !document.querySelector('#fetchModelsBtn').disabled);
  await click('#fetchModelsBtn');
  await wait('second model refresh', () => window.aiStateFixture.modelRequests.length === 2);
  assert.deepEqual(await page(() => window.aiStateFixture.modelRequests.map(r => [r.blank, r.keep])),
    [[true, false], [true, false]], 'a different provider must receive neither the typed key nor the saved key');
  await page(() => window.aiStateFixture.modelRequests[0].resolve(['stale-model']));
  assert.deepEqual(await page(() => [document.querySelector('#fetchModelsBtn').disabled,
    document.querySelector('#model').value, !!document.querySelector('#aiModelMenu')]), [true, '', false]);
  await fill('#model', 'typed-while-loading');
  await page(() => window.aiStateFixture.modelRequests[1].resolve(['fresh-model']));
  await wait('second model refresh completed', () => !document.querySelector('#fetchModelsBtn').disabled);
  assert.equal(await page(() => document.querySelector('#model').value), 'typed-while-loading');
  const cached = await page(() => JSON.parse(localStorage.getItem('shell:ai-models-cache:v1')).api);
  assert.equal(cached['https://first.example.invalid/v1'], undefined);
  assert.deepEqual(cached['https://second.example.invalid/v1'], ['fresh-model']);
  await click('#settingsDialog button[aria-label="关闭设置"]');
  await page(() => {
    const fixture = window.aiStateFixture;
    fixture.inline = true;
    fixture.config = { ...fixture.config, endpoint: 'https://second.example.invalid/v1', model: 'gpt-4.1-mini' };
  });

  await click('.host-row[data-profile-id="p1"]');
  await wait('first fixture session', () => document.querySelector('.xterm-screen') && !document.querySelector('#sftpBtn').disabled);
  await click('#aiOpen');
  await wait('AI on first session', () => document.querySelector('#aiDrawer')?.getAttribute('data-session-name')?.includes('Tokyo Production') &&
    !document.querySelector('.ai-target-bar') &&
    !!document.querySelector('#aiPromptInput'));
  await wait('inline model and permission selectors', () =>
    document.querySelector('#aiModelSelect')?.textContent.includes('gpt-4.1-mini') &&
    document.querySelector('#aiPermissionSelect')?.getAttribute('role') === 'combobox');
  const initialHeight = await page(() => document.querySelector('#aiPromptInput').getBoundingClientRect().height);
  assert.ok(initialHeight >= 56 && initialHeight <= 80, 'Unexpected empty AI input height: ' + initialHeight);
  assert.equal(await page(() => document.querySelector('#aiDrawer .ai-thread').textContent.trim()), '');
  const draft = [
    '请帮我从现有记录中整理本次更新。',
    '',
    '我想先了解这三件事：',
    '1. 这次更新会怎样影响日常使用？',
    '2. 哪些变化需要提前告知同事？',
    '3. 哪些细节仍需确认？',
    '',
    '请把每项写成一句话。',
  ].join('\n');
  await fill('#aiPromptInput', draft);
  await wait('multiline AI input grows', () => document.querySelector('#aiPromptInput').getBoundingClientRect().height >= 110);

  await page(() => document.querySelector('#aiModelSelect').focus());
  await key('Enter', 13);
  await until(() => optionSelector('gpt-4o-mini'), 'live API model in the inline dropdown');
  const available = await page(() => Array.from(document.querySelectorAll('[data-radix-select-viewport] [role="option"]:not([data-disabled])'), el => el.textContent.trim()));
  assert.equal(await page(() => !!document.querySelector('#settingsDialog')), false);
  await shot('54-AI-Composer-Picker');
  await key('Home', 36);
  const targetIndex = available.findIndex(label => label.includes('gpt-4o-mini'));
  assert.ok(targetIndex >= 0);
  for (let i = 0; i <= targetIndex; i++) {
    if (i > 0) await key('ArrowDown', 40);
    await wait('keyboard focus in API model list', label =>
      document.activeElement?.getAttribute('role') === 'option' && document.activeElement.textContent.trim() === label, available[i]);
  }
  await key('Enter', 13);
  await wait('selected API model on the drawer', () => !document.querySelector('[data-radix-select-viewport]') &&
    document.querySelector('#aiModelSelect')?.textContent.includes('gpt-4o-mini'));
  assert.deepEqual(await page(() => window.aiStateFixture.modelWrites), [['api', 'https://second.example.invalid/v1', 'gpt-4o-mini']]);
  assert.equal(await page(() => !!document.querySelector('#settingsDialog')), false);
  assert.equal(await page(() => document.querySelector('#aiPromptInput').value), draft);
  await fill('#aiPromptInput', '');
  await wait('cleared AI input restores its original height', height =>
    Math.abs(document.querySelector('#aiPromptInput').getBoundingClientRect().height - height) <= 1, initialHeight);

  await click('#aiPermissionSelect');
  const readonlyOption = await until(() => optionSelector('只读'), 'read-only inline permission option');
  const policy = await page(() => {
    const options = Array.from(document.querySelectorAll('[data-radix-select-viewport] [role="option"]'));
    const fullAuto = options.find(el => el.textContent.includes('完全托管'));
    return {
      selected: options.find(el => el.getAttribute('data-state') === 'checked')?.textContent.trim(),
      fullAutoEnabled: !!fullAuto && !fullAuto.hasAttribute('data-disabled') && fullAuto.getAttribute('aria-disabled') !== 'true',
      writes: window.aiStateFixture.policyWrites.length,
      settings: !!document.querySelector('#settingsDialog'),
    };
  });
  assert.ok(policy.selected?.includes('自动放行'), 'Menu should show the saved trusted policy: ' + JSON.stringify(policy));
  assert.equal(policy.fullAutoEnabled, true);
  assert.equal(policy.writes, 0);
  assert.equal(policy.settings, false);
  await click(readonlyOption);
  await wait('read-only policy shown on the drawer', () => document.querySelector('#aiPermissionSelect')?.textContent.includes('只读') &&
    !document.querySelector('[data-radix-select-viewport]'));
  assert.deepEqual(await page(() => window.aiStateFixture.policyWrites), ['readonly']);
  assert.equal(await page(() => !!document.querySelector('#settingsDialog')), false);

  await fill('#aiPromptInput', 'first private fixture question');
  await wait('first fixture question enabled', () => document.querySelector('#aiSubmitBtn')?.disabled === false);
  await click('#aiSubmitBtn');
  await wait('pending first fixture question', () => !!window.aiStateFixture.finishFirst);
  await fill('#aiPromptInput', 'unsent first draft');
  await click('.host-row[data-profile-id="p2"]');
  await wait('AI follows second fixture session', () => document.querySelector('#aiDrawer')?.getAttribute('data-session-name')?.includes('SG - AWS'));
  assert.deepEqual(await page(() => [document.querySelector('#aiPromptInput').value,
    document.querySelectorAll('.ai-msg-user,.ai-msg-assistant').length,
    document.querySelector('#aiSubmitBtn').disabled,
    document.querySelector('#aiSubmitBtn').getAttribute('aria-label')]), ['', 0, true, '发送并执行']);
  await page(() => window.aiStateFixture.finishFirst());
  await fill('#aiPromptInput', 'second independent fixture question');
  await wait('second fixture question enabled', () => !document.querySelector('#aiSubmitBtn').disabled);
  await click('#aiSubmitBtn');
  await wait('reply to second fixture question', () => document.querySelector('.ai-md')?.textContent === 'fixture reply');
  const turns = await page(() => window.aiStateFixture.turns);
  assert.equal(turns.length, 2);
  assert.notEqual(turns[0].id, turns[1].id);
  assert.ok(turns.every(turn => turn.id && turn.history.length === 0));
  assert.equal(await page(() => !!document.querySelector('.ai-error-row')), false);
  await click('.host-row[data-profile-id="p1"]');
  await wait('first session restores draft, error and retry', () => document.querySelector('#aiPromptInput')?.value === 'unsent first draft' &&
    document.querySelector('.ai-error-row')?.textContent.includes('first fixture failed') &&
    document.querySelector('.ai-msg-user-bubble')?.textContent === 'first private fixture question');

  await click('#aiOpen');
  await page(() => {
    const f = window.aiStateFixture;
    f.config = { ...f.config, mode: 'cli', cliCommand: 'fixture-cli', cliModel: 'fixture-cli-initial' };
  });
  await click('#aiOpen');
  await wait('active CLI model and saved permission', () => document.querySelector('#aiModelSelect')?.textContent.includes('fixture-cli-initial') &&
    document.querySelector('#aiPermissionSelect')?.textContent.includes('只读'));
  await click('#aiModelSelect');
  await click(await until(() => optionSelector('fixture-cli-model'), 'live model for the active CLI'));
  await wait('selected CLI model on the drawer', () => !document.querySelector('[data-radix-select-viewport]') &&
    document.querySelector('#aiModelSelect')?.textContent.includes('fixture-cli-model'));
  const saved = await page(() => ({
    writes: window.aiStateFixture.modelWrites,
    reads: window.aiStateFixture.inlineReads,
    settings: !!document.querySelector('#settingsDialog'),
  }));
  assert.deepEqual(saved.writes, [
    ['api', 'https://second.example.invalid/v1', 'gpt-4o-mini'],
    ['cli', 'fixture-cli', 'fixture-cli-model'],
  ]);
  assert.ok(saved.reads.some(([mode, target]) => mode === 'api' && target === 'https://second.example.invalid/v1'));
  assert.ok(saved.reads.some(([mode, target]) => mode === 'cli' && target === 'fixture-cli'));
  assert.equal(saved.settings, false);
}

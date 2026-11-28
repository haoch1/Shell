import assert from 'node:assert/strict';

export async function verifyAIMarkdown({ call, evaluate, until, click }) {
  const page = (fn, ...args) => evaluate('(' + fn.toString() + ')(...' + JSON.stringify(args) + ')');
  const wait = (label, fn) => until(() => page(fn), label);
  await call('Page.navigate', { url: await page(() => location.origin + '/?ai-markdown') });
  await wait('fresh Markdown fixture', () => location.search === '?ai-markdown' && document.querySelectorAll('.host-row').length === 3);
  await page(() => {
    const fixture = window.aiMarkdownFixture = {
      opened: [], clipboard: [], terminalInput: [], imageURL: 'http://localhost:' + location.port + '/ai-fixture-image.png',
    };
    const api = window.go.main.App;
    window.runtime.BrowserOpenURL = url => { fixture.opened.push(url); };
    window.runtime.ClipboardSetText = async text => { fixture.clipboard.push(text); return true; };
    api.Input = async (id, data) => { fixture.terminalInput.push([id, atob(data)]); };
    api.RunAIAgent = async () => {
      return [
        '## Fixture reply', '',
        '- first item', '- second item', '',
        '1. first step', '2. second step', '',
        '| Item | State |', '| --- | --- |', '| inline `sample` | ready |', '',
        '[Fixture guide](https://docs.example.invalid/guide) and [local label](file:///fixture.txt)', '',
        '![diagram caption](' + fixture.imageURL + ')', '',
        '<em data-fixture-raw="yes">raw text</em>', '',
        '```sh', 'printf fixture', '```', '',
        '```json', '{"state":"ready"}', '```',
      ].join('\n');
    };
  });
  await click('.host-row[data-profile-id="p1"]');
  await wait('connected Markdown fixture', () => document.querySelector('.xterm-screen') && !document.querySelector('#sftpBtn').disabled);
  await click('#aiOpen');
  await wait('Markdown fixture prompt', () => !!document.querySelector('#aiPromptInput'));
  await page(() => {
    const field = document.querySelector('#aiPromptInput');
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, 'Show formatting sample');
    field.dispatchEvent(new Event('input', { bubbles: true }));
  });
  await wait('ready Markdown fixture', () => document.querySelector('#aiSubmitBtn')?.disabled === false);
  await click('#aiSubmitBtn');
  await wait('formatted Markdown reply', () => document.querySelector('.ai-md h2')?.textContent === 'Fixture reply');
  const markdown = await page(() => {
    const reply = document.querySelector('.ai-md');
    const f = window.aiMarkdownFixture;
    const blocks = [...reply.querySelectorAll('.ai-code-block')];
    return {
      bullets: [...reply.querySelectorAll('ul > li')].map(item => item.textContent.trim()),
      steps: [...reply.querySelectorAll('ol > li')].map(item => item.textContent.trim()),
      cells: [...reply.querySelectorAll('tbody td')].map(cell => cell.textContent.trim()),
      inline: reply.querySelector('td code')?.textContent,
      links: [...reply.querySelectorAll('a')].map(link => link.href),
      images: reply.querySelectorAll('img').length, hasCaption: reply.textContent.includes('diagram caption'),
      imageRequests: performance.getEntriesByName(f.imageURL).length,
      raw: !!reply.querySelector('[data-fixture-raw]'),
      code: blocks.map(block => [block.querySelector('pre code')?.textContent, !!block.querySelector('.is-run')]),
      triggered: f.opened.length + f.clipboard.length + f.terminalInput.filter(([, text]) => text.includes('printf fixture')).length,
    };
  });
  assert.deepEqual(markdown, {
    bullets: ['first item', 'second item'], steps: ['first step', 'second step'], cells: ['inline sample', 'ready'],
    inline: 'sample', links: ['https://docs.example.invalid/guide'], images: 0, hasCaption: true, imageRequests: 0, raw: false,
    code: [['printf fixture', true], ['{"state":"ready"}', false]], triggered: 0,
  });
  await click('.ai-md a');
  await click('.ai-md .ai-code-block .ai-code-btn:not(.is-run)');
  assert.deepEqual(await page(() => [window.aiMarkdownFixture.opened, window.aiMarkdownFixture.clipboard]),
    [['https://docs.example.invalid/guide'], ['printf fixture']]);
}

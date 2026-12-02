import assert from 'node:assert/strict';
import test from 'node:test';

import {
  DeleteProxySecret,
  LoadProxySecret,
  SaveProxySecret,
  TestConnection,
} from '../src/lib/bridge.ts';
import {
  applySnippetVars,
  extractSnippetVars,
  extractSnippetVarSpecs,
  formatSSHCommand,
  shellQuoteArg,
} from '../src/lib/utils.ts';

test('extractSnippetVarSpecs and extractSnippetVars handle plain and default placeholders while ignoring Go templates', () => {
  const cmd =
    'tail -n {{lines:100}} {{file:/var/log/syslog}} && curl http://{{addr:127.0.0.1:8080}}/health && docker ps --format "{{.Names}} {{.Status}}" && echo {{note}} {{lines}} {{empty:}}';

  assert.deepEqual(extractSnippetVars(cmd), ['lines', 'file', 'addr', 'note', 'empty']);
  assert.deepEqual(extractSnippetVarSpecs(cmd), [
    { name: 'lines', defaultValue: '100' },
    { name: 'file', defaultValue: '/var/log/syslog' },
    { name: 'addr', defaultValue: '127.0.0.1:8080' },
    { name: 'note', defaultValue: '' },
    { name: 'empty', defaultValue: '' },
  ]);

  // Later occurrence fills in default if first occurrence had none
  assert.deepEqual(extractSnippetVarSpecs('echo {{env}} && deploy {{env:staging}}'), [
    { name: 'env', defaultValue: 'staging' },
  ]);
});

test('applySnippetVars prefers non-empty values, falls back to defaults, and preserves Go templates', () => {
  const cmd =
    'tail -n {{lines:50}} {{file:/var/log/app.log}} && echo {{tag}} && docker ps --format "{{.Names}}"';

  assert.equal(
    applySnippetVars(cmd, { lines: '200', file: '/tmp/a.log', tag: 'v2' }),
    'tail -n 200 /tmp/a.log && echo v2 && docker ps --format "{{.Names}}"',
  );

  // Missing or empty string values fall back to defaultValue (or '' when no default)
  assert.equal(
    applySnippetVars(cmd, { lines: '', tag: '' }),
    'tail -n 50 /var/log/app.log && echo  && docker ps --format "{{.Names}}"',
  );

  // Repeated var shares default when second occurrence omits :default
  assert.equal(
    applySnippetVars('echo {{host:prod-01}} && ping -c 1 {{host}}', {}),
    'echo prod-01 && ping -c 1 prod-01',
  );

  // Defaults containing spaces and colons
  assert.equal(
    applySnippetVars('echo "{{msg:hello world}}" && nc {{target:10.0.0.1:443}}', {}),
    'echo "hello world" && nc 10.0.0.1:443',
  );
});

test('shellQuoteArg safely escapes POSIX shell arguments and keeps simple paths clean', () => {
  assert.equal(shellQuoteArg(''), "''");
  assert.equal(shellQuoteArg('/var/log/nginx/access.log'), '/var/log/nginx/access.log');
  assert.equal(shellQuoteArg('backup-2026_01.tar.gz'), 'backup-2026_01.tar.gz');
  assert.equal(shellQuoteArg('/var/log/my app.log'), "'/var/log/my app.log'");
  assert.equal(shellQuoteArg("/tmp/it's here.txt"), "'/tmp/it'\\''s here.txt'");
  assert.equal(shellQuoteArg('/tmp/$(whoami);rm -rf /'), "'/tmp/$(whoami);rm -rf /'");
  assert.equal(shellQuoteArg('/tmp/`id`|cat'), "'/tmp/`id`|cat'");
  assert.equal(shellQuoteArg('~/literal-tilde'), "'~/literal-tilde'");
  assert.equal(shellQuoteArg('/data/日志 文件.txt'), "'/data/日志 文件.txt'");
});

test('formatSSHCommand builds clean OpenSSH CLI commands with ports, keys, agent forwarding, and jump hosts', () => {
  const baseProfile = {
    id: 'p1',
    name: 'Prod',
    host: '10.0.1.8',
    port: 22,
    user: 'deploy',
    auth: 'password',
    keyPath: '~/.ssh/stale_key',
  };
  assert.equal(formatSSHCommand(baseProfile), 'ssh deploy@10.0.1.8');

  const keyJumpProfile = {
    id: 'p2',
    name: 'App',
    host: 'app.internal',
    port: 2222,
    user: 'ubuntu',
    auth: 'key',
    keyPath: '~/.ssh/id_ed25519',
    forwardAgent: true,
  };
  const jumpDefault = {
    id: 'j1',
    name: 'Bastion',
    host: 'bastion.example.com',
    port: 22,
    user: 'ops',
    auth: 'key',
  };
  assert.equal(
    formatSSHCommand(keyJumpProfile, jumpDefault),
    'ssh -p 2222 -i ~/.ssh/id_ed25519 -A -J ops@bastion.example.com ubuntu@app.internal',
  );

  const jumpCustomPort = {
    ...jumpDefault,
    port: 2200,
  };
  assert.equal(
    formatSSHCommand(keyJumpProfile, jumpCustomPort),
    'ssh -p 2222 -i ~/.ssh/id_ed25519 -A -J ops@bastion.example.com:2200 ubuntu@app.internal',
  );

  // Key path with spaces and single quote is safely quoted
  const spacedKeyProfile = {
    ...keyJumpProfile,
    forwardAgent: false,
    keyPath: "/home/my user/ops's key/id_ed25519",
  };
  assert.equal(
    formatSSHCommand(spacedKeyProfile),
    "ssh -p 2222 -i '/home/my user/ops'\\''s key/id_ed25519' ubuntu@app.internal",
  );

  // IPv6 host and jump host with custom port
  const ipv6Profile = {
    id: 'p3',
    name: 'IPv6',
    host: '[2001:db8::10]',
    port: 22,
    user: 'root',
    auth: 'agent',
  };
  const ipv6Jump = {
    id: 'j2',
    name: 'IPv6 Jump',
    host: '2001:db8::1',
    port: 2222,
    user: 'jump',
    auth: 'agent',
  };
  assert.equal(
    formatSSHCommand(ipv6Profile, ipv6Jump),
    "ssh -J 'jump@[2001:db8::1]:2222' root@2001:db8::10",
  );
});

test('bridge TestConnection and proxy secret wrappers handle missing and mocked Wails bindings gracefully', async () => {
  const prevWindow = globalThis.window;
  const profile = { id: 'p1', name: 'Test', host: '127.0.0.1', port: 22, user: 'root', auth: 'password' };

  try {
    // Non-Wails / missing window fallback
    delete globalThis.window;
    await assert.rejects(() => TestConnection(profile, 'pw'), /测试连接/);
    assert.equal(await LoadProxySecret('p1'), '');
    await assert.doesNotReject(() => SaveProxySecret('p1', 'proxy-pw'));
    await assert.doesNotReject(() => DeleteProxySecret('p1'));

    // Mocked Wails bindings
    const calls = [];
    globalThis.window = {
      go: {
        main: {
          App: {
            TestConnection: async (p, secret) => {
              calls.push(['TestConnection', p.id, secret]);
              return 42;
            },
            SaveProxySecret: async (id, secret) => {
              calls.push(['SaveProxySecret', id, secret]);
            },
            LoadProxySecret: async (id) => {
              calls.push(['LoadProxySecret', id]);
              return 'saved-proxy-secret';
            },
            DeleteProxySecret: async (id) => {
              calls.push(['DeleteProxySecret', id]);
            },
          },
        },
      },
    };

    assert.equal(await TestConnection(profile, 'secret-1'), 42);
    await SaveProxySecret('p1', 'proxy-pass');
    assert.equal(await LoadProxySecret('p1'), 'saved-proxy-secret');
    await DeleteProxySecret('p1');

    assert.deepEqual(calls, [
      ['TestConnection', 'p1', 'secret-1'],
      ['SaveProxySecret', 'p1', 'proxy-pass'],
      ['LoadProxySecret', 'p1'],
      ['DeleteProxySecret', 'p1'],
    ]);
  } finally {
    if (prevWindow === undefined) {
      delete globalThis.window;
    } else {
      globalThis.window = prevWindow;
    }
  }
});

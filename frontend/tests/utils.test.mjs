import assert from 'node:assert/strict';
import test from 'node:test';

import {
  DeleteProxySecret,
  LoadProxySecret,
  SaveProxySecret,
  TestConnection,
} from '../src/lib/bridge.ts';
import {
  formatSSHCommand,
  shellQuoteArg,
} from '../src/lib/utils.ts';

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

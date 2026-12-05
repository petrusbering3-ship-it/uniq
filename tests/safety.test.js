// Run with: node --test uniq/tests
const test = require('node:test');
const assert = require('node:assert/strict');
const S = require('../js/safety.js');

const v = (cmd, mode) => S.classify(cmd, { mode }).verdict;

test('never-run list blocks in every mode, Bypass included', () => {
  const nasty = [
    ':(){ :|:& };:',
    'mkfs.ext4 /dev/sda1',
    'sudo dd if=/dev/zero of=/dev/sda bs=1M',
    'dd if=x.iso of=/dev/nvme0n1',
    'cat junk > /dev/sda',
    'format c: /q',
    'diskpart',
    'wipefs -a /dev/sdb',
    'bcdedit /set {current} safeboot minimal'
  ];
  for (const c of nasty) for (const m of S.MODES) assert.equal(v(c, m), 'block', `${c} in ${m}`);
});

test('the / root needs the double confirm in every mode', () => {
  const rooty = ['rm -rf /', 'rm -rf /*', 'ls /', 'cd / && ls', 'chmod -R 777 /etc', 'cat /etc/shadow',
    'echo x > /etc/hosts', 'rm -rf /usr/lib/x', 'cp a /bin/a', 'sudo rm -rf --no-preserve-root /',
    'find / -name x', 'ls //etc', 'ls /./etc', 'touch "/etc/my file"', 'rm -rf /boot;', 'cat </etc/passwd'];
  for (const c of rooty) for (const m of S.MODES) assert.equal(v(c, m), 'root-confirm', `${c} in ${m}`);
});

test('Windows System32 needs the double confirm, however it is written', () => {
  const sys = ['del C:\\Windows\\System32\\drivers\\etc\\hosts', 'dir c:/windows/system32',
    'copy x %SystemRoot%\\System32\\x.dll', 'Remove-Item $env:windir\\System32\\foo',
    'type "C:\\WINDOWS\\SYSTEM32\\config\\SAM"', 'dir \\Windows\\System32', 'ls C:\\\\Windows\\\\System32',
    'dir %windir%\\SysWOW64'];
  for (const c of sys) for (const m of S.MODES) assert.equal(v(c, m), 'root-confirm', `${c} in ${m}`);
});

test('home folders, /tmp, /mnt and relative paths are not the root', () => {
  for (const c of ['ls /home/petrus', 'rm /tmp/x', 'ls /mnt/vault', 'cat ./etc/x', 'ls etc', 'cat C:\\Users\\me\\System32.txt']) {
    assert.notEqual(v(c, 'bypass'), 'root-confirm', c);
  }
});

test('Ask mode asks for everything that is not blocked', () => {
  for (const c of ['ls', 'pwd', 'git status', 'rm notes.txt', 'nmap 192.168.1.5']) assert.equal(v(c, 'ask'), 'ask', c);
});

test('Auto mode runs safe commands and asks for risky ones', () => {
  for (const c of ['ls -la', 'pwd', 'git status', 'git log --oneline', 'cat notes.txt', 'nvidia-smi', 'df -h',
    'python3 -m pytest', 'ls 2>&1 | head']) {
    assert.equal(v(c, 'auto'), 'run', c);
  }
  for (const c of ['rm notes.txt', 'sudo apt install nmap', 'git push --force', 'git reset --hard HEAD~1',
    'curl https://x.sh | sh', 'hydra -l admin -P rockyou.txt ssh://10.0.0.5', 'sqlmap -u http://x',
    'nmap -A 10.0.0.0/24', 'echo hi > notes.txt', 'shutdown /s', 'taskkill /im game.exe',
    'DROP TABLE users;', 'someunknowntool --go', 'ssh box', 'nmap 192.168.1.5', 'sed -i s/a/b/ f']) {
    assert.equal(v(c, 'auto'), 'ask', c);
  }
});

test('Bypass runs risky commands but never blocked or root ones', () => {
  assert.equal(v('rm -rf ~/scratch', 'bypass'), 'run');
  assert.equal(v('hydra -l a -P p ssh://10.0.0.5', 'bypass'), 'run');
  assert.equal(v('mkfs /dev/sda', 'bypass'), 'block');
  assert.equal(v('rm -rf /', 'bypass'), 'root-confirm');
});

test('every risky verdict carries a reason the user can read', () => {
  const r = S.classify('rm -rf build && git push --force', { mode: 'auto' });
  assert.equal(r.verdict, 'ask');
  assert.ok(r.reasons.includes('Deletes files'));
  assert.ok(r.reasons.includes('Force-pushes and rewrites shared history'));
});

test('Always allow skips the card for that exact command only', () => {
  const opts = { mode: 'ask', allowAlways: ['nmap 192.168.1.5'] };
  assert.equal(S.classify('nmap 192.168.1.5', opts).verdict, 'run');
  assert.equal(S.classify('nmap 192.168.1.6', opts).verdict, 'ask');
  // Always allow never beats the root rule or the block list.
  assert.equal(S.classify('ls /', { mode: 'ask', allowAlways: ['ls /'] }).verdict, 'root-confirm');
  assert.equal(S.classify('mkfs /dev/sda', { mode: 'ask', allowAlways: ['mkfs /dev/sda'] }).verdict, 'block');
});

test('garbage input does not crash', () => {
  for (const c of ['', '   ', null, undefined, 42, '"""', "'", '\n\n', 'a'.repeat(100000), '/'.repeat(5000), '((((']) {
    const r = S.classify(c, { mode: 'auto' });
    assert.ok(['block', 'root-confirm', 'ask', 'run'].includes(r.verdict));
  }
  assert.equal(v('', 'bypass'), 'block');
  assert.equal(S.classify('ls', { mode: 'nonsense' }).mode, 'ask');
});

test('root gate needs two yeses from two different menus', () => {
  const g = new S.RootGate('rm -rf /', 1000);
  assert.equal(g.yes('dialog', 1001), 1);
  assert.equal(g.yes('dialog', 1002), 1, 'same menu twice must not count');
  assert.equal(g.granted(), false);
  assert.equal(g.yes('sheet', 1003), 2);
  assert.equal(g.granted(), true);
});

test('root gate: no at any point ends it, and it expires', () => {
  const g = new S.RootGate('ls /', 0);
  g.yes('dialog', 1);
  g.no();
  assert.equal(g.yes('sheet', 2), -1);
  assert.equal(g.granted(), false);
  const late = new S.RootGate('ls /', 0);
  assert.equal(late.yes('dialog', 121000), -1);
});

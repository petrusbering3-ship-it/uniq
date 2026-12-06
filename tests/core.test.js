// Run with: node --test tests/*.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const C = require('../js/core.js');

test('parseRunBlocks finds the command, the machine, and strips the block', () => {
  const r = C.parseRunBlocks('I will look first.\n\n```run box\ndf -h\n```\n\nThen report.');
  assert.equal(r.blocks.length, 1);
  assert.deepEqual([r.blocks[0].machine, r.blocks[0].command], ['box', 'df -h']);
  assert.equal(r.text, 'I will look first.\n\nThen report.');
});

test('a run block without a machine runs locally; other fences are left alone', () => {
  const r = C.parseRunBlocks('```bash\nrm -rf /\n```\n```run\nls\n```');
  assert.equal(r.blocks.length, 1);
  assert.equal(r.blocks[0].machine, 'local');
  assert.ok(r.text.includes('```bash'));
});

test('multi-line commands stay intact', () => {
  const r = C.parseRunBlocks('```run PC\nfor f in *; do\n  echo $f\ndone\n```');
  assert.equal(r.blocks[0].machine, 'pc');
  assert.equal(r.blocks[0].command, 'for f in *; do\n  echo $f\ndone');
});

test('configure normalises the address', () => {
  C.configure('192.168.1.20:7777/', 'tok');
  assert.equal(C.url, 'http://192.168.1.20:7777');
  assert.equal(C.headers(true).Authorization, 'Bearer tok');
  C.configure('', '');
  assert.equal(C.url, 'http://127.0.0.1:7777');
});

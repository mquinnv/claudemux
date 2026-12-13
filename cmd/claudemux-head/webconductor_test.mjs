import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);

test('exports a create function', () => {
  assert.equal(typeof require('./webconductor.js').create, 'function');
});

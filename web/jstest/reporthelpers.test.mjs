import test from 'node:test';
import assert from 'node:assert/strict';
import { fmtCompact } from '../static/js/ui.js';
import { tokenSplit, segmentWidths } from '../static/js/reporthelpers.js';

test('fmtCompact formats k, M, B, and T suffixes', () => {
  assert.equal(fmtCompact(999), '999');
  assert.equal(fmtCompact(1500), '1.5k');
  assert.equal(fmtCompact(999999), '1000k');
  assert.equal(fmtCompact(1_500_000), '1.5M');
  assert.equal(fmtCompact(8_246_100_000), '8.2B');
  assert.equal(fmtCompact(1_000_000_000), '1B');
  assert.equal(fmtCompact(1_234_000_000_000), '1.2T');
});

test('tokenSplit computes fresh, cache, and out with comp_tokens fallback', () => {
  const split = tokenSplit({
    prompt_tokens: 8624.5e6,
    cache_read_tokens: 8246.1e6,
    cache_write_tokens: 0,
    completion_tokens: 50.6e6,
  });
  assert.equal(split.fresh, 378.4e6);
  assert.equal(split.cache, 8246.1e6);
  assert.equal(split.cacheRead, 8246.1e6);
  assert.equal(split.cacheWrite, 0);
  assert.equal(split.out, 50.6e6);
  assert.equal(split.total, 0);

  const subRow = tokenSplit({
    prompt_tokens: 100,
    cache_read_tokens: 20,
    cache_write_tokens: 10,
    comp_tokens: 30,
    total_tokens: 130,
  });
  assert.equal(subRow.fresh, 70);
  assert.equal(subRow.cache, 30);
  assert.equal(subRow.out, 30);
  assert.equal(subRow.total, 130);
});

test('tokenSplit clamps fresh to 0 when prompt_tokens < cache', () => {
  const split = tokenSplit({
    prompt_tokens: 100,
    cache_read_tokens: 150,
    completion_tokens: 10,
  });
  assert.equal(split.fresh, 0);
  assert.equal(split.cache, 150);
  assert.equal(split.out, 10);
});

test('tokenSplit handles empty object and segmentWidths returns null for zero sum', () => {
  const empty = tokenSplit({});
  assert.deepEqual(empty, {
    fresh: 0,
    cache: 0,
    cacheRead: 0,
    cacheWrite: 0,
    out: 0,
    total: 0,
  });
  assert.equal(segmentWidths(empty), null);
});

test('segmentWidths computes percentages summing to 100', () => {
  assert.deepEqual(segmentWidths({ fresh: 1, cache: 2, out: 1 }), {
    fresh: 25,
    cache: 50,
    out: 25,
  });
});

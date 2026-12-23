import test from 'node:test';
import assert from 'node:assert/strict';

import {
  resetLabel, exhaustedItems, capAttentionItems,
  pendingRequestIndex, requestForRow, requestsForKey,
  resetSource, recentSelfResets,
} from '../static/js/quotareset.js';

test('resetLabel formats reset_count for current window', () => {
  assert.equal(resetLabel(null), '');
  assert.equal(resetLabel({}), '');
  assert.equal(resetLabel({ reset_count: 0, reset_total: 3 }), '');
  assert.equal(resetLabel({ reset_count: 1, reset_total: 1 }), 'Reset 1\u00d7 this window');
  assert.equal(resetLabel({ reset_count: 2, reset_total: 5 }), 'Reset 2\u00d7 this window');
});

test('exhaustedItems orders pending requests (oldest first), then exhausted, then near, and deduplicates', () => {
  const overview = {
    warn_percent: 80,
    keys: [
      {
        id: 'k1',
        name: 'alpha-key',
        quota_mode: 'model',
        model_quotas: [
          { model_id: 'anthropic/Claude-Opus-5-5', usage: 1000, quota_limit: 1000, percent: 100, status: 'exhausted', reset_at: '2026-12-07T00:00:00Z' },
          { model_id: 'anthropic/claude-sonnet-5-5', usage: 1000, quota_limit: 1000, percent: 100, status: 'exhausted', reset_at: '2026-12-07T00:00:00Z' },
          { model_id: 'anthropic/claude-haiku-5-5', usage: 850, quota_limit: 1000, percent: 85, status: 'near', reset_at: '2026-12-07T00:00:00Z' },
          { model_id: 'anthropic/inactive-model', usage: 1000, quota_limit: 1000, percent: 100, status: 'exhausted', inactive: true },
        ],
      },
      {
        id: 'k2',
        name: 'beta-key',
        quota_mode: 'key',
        key_quota: { usage: 500, quota_limit: 500, percent: 100, status: 'exhausted', reset_at: '2026-12-07T00:00:00Z' },
      },
      {
        id: 'k3',
        name: 'gamma-key',
        quota_mode: 'key',
        key_quota: { usage: 450, quota_limit: 500, percent: 90, status: 'near', reset_at: '2026-12-07T00:00:00Z' },
      },
    ],
  };

  const requests = [
    {
      id: 12,
      key_id: 'k2',
      key_name: 'beta-key',
      scope: 'key',
      model_id: '',
      usage_at: 500,
      quota_limit: 500,
      note: 'newer request',
      status: 'pending',
      expired: false,
      created_at: '2026-12-02T11:00:00Z',
    },
    {
      id: 10,
      key_id: 'k1',
      key_name: 'alpha-key',
      scope: 'model',
      model_id: 'anthropic/claude-opus-5-5',
      usage_at: 1000,
      quota_limit: 1000,
      note: 'older request',
      status: 'pending',
      expired: false,
      created_at: '2026-12-02T09:00:00Z',
    },
    {
      id: 9,
      key_id: 'k1',
      key_name: 'alpha-key',
      scope: 'model',
      model_id: 'anthropic/claude-sonnet-5-5',
      usage_at: 1000,
      quota_limit: 1000,
      status: 'pending',
      expired: true,
      created_at: '2026-12-01T08:00:00Z',
    },
    {
      id: 8,
      key_id: 'k3',
      key_name: 'gamma-key',
      scope: 'key',
      model_id: '',
      usage_at: 500,
      quota_limit: 500,
      status: 'rejected',
      expired: false,
      created_at: '2026-12-01T07:00:00Z',
    },
  ];

  const items = exhaustedItems(overview, requests);
  assert.deepEqual(
    items.map((it) => ({ kind: it.kind, keyId: it.keyId, modelId: it.modelId.toLowerCase(), status: it.status || it.request?.status })),
    [
      { kind: 'request', keyId: 'k1', modelId: 'anthropic/claude-opus-5-5', status: 'pending' },
      { kind: 'request', keyId: 'k2', modelId: '', status: 'pending' },
      { kind: 'row', keyId: 'k1', modelId: 'anthropic/claude-sonnet-5-5', status: 'exhausted' },
      { kind: 'row', keyId: 'k3', modelId: '', status: 'near' },
      { kind: 'row', keyId: 'k1', modelId: 'anthropic/claude-haiku-5-5', status: 'near' },
    ],
  );
});

test('capAttentionItems keeps all pending requests and caps non-request rows at 5', () => {
  const items = [
    { kind: 'request', id: 1 },
    { kind: 'request', id: 2 },
    { kind: 'row', status: 'exhausted', id: 'r1' },
    { kind: 'row', status: 'exhausted', id: 'r2' },
    { kind: 'row', status: 'exhausted', id: 'r3' },
    { kind: 'row', status: 'near', id: 'r4' },
    { kind: 'row', status: 'near', id: 'r5' },
    { kind: 'row', status: 'near', id: 'r6' },
    { kind: 'row', status: 'near', id: 'r7' },
    { kind: 'row', status: 'near', id: 'r8' },
  ];

  const capped = capAttentionItems(items);
  assert.deepEqual(
    capped.map((it) => it.id),
    [1, 2, 'r1', 'r2', 'r3', 'r4', 'r5'],
  );
  assert.equal(capped.filter((it) => it.kind === 'request').length, 2);
  assert.equal(capped.filter((it) => it.kind === 'row').length, 5);
});

test('pendingRequestIndex and requestForRow match case-insensitively, ignore expired/non-pending, and pick oldest', () => {
  const requests = [
    { id: 2, key_id: 'k1', scope: 'model', model_id: 'anthropic/claude-opus-5-5', status: 'pending', expired: false, created_at: '2026-12-02T10:00:00Z' },
    { id: 1, key_id: 'k1', scope: 'model', model_id: 'anthropic/CLAUDE-OPUS-5-5', status: 'pending', expired: false, created_at: '2026-12-02T08:00:00Z' },
    { id: 3, key_id: 'k1', scope: 'model', model_id: 'anthropic/claude-sonnet-5-5', status: 'pending', expired: true, created_at: '2026-12-01T08:00:00Z' },
    { id: 4, key_id: 'k1', scope: 'model', model_id: 'anthropic/claude-haiku-5-5', status: 'approved', expired: false, created_at: '2026-12-01T08:00:00Z' },
    { id: 5, key_id: 'k2', scope: 'key', model_id: '', status: 'pending', expired: false, created_at: '2026-12-02T09:00:00Z' },
  ];

  const idx = pendingRequestIndex({ requests });

  // Case-insensitive match and oldest created_at wins
  const opusReq = requestForRow(idx, 'k1', 'model', 'anthropic/Claude-Opus-5-5');
  assert.equal(opusReq?.id, 1);

  // Expired and non-pending are ignored
  assert.equal(requestForRow(idx, 'k1', 'model', 'anthropic/claude-sonnet-5-5'), null);
  assert.equal(requestForRow(idx, 'k1', 'model', 'anthropic/claude-haiku-5-5'), null);

  // Key-scope request matches 'key' with '', not 'model'
  assert.equal(requestForRow(idx, 'k2', 'key', '')?.id, 5);
  assert.equal(requestForRow(idx, 'k2', 'model', 'x'), null);

  // requestsForKey counts all pending non-expired requests regardless of whether model row still exists
  assert.equal(requestsForKey(requests, 'k1'), 2);
  assert.equal(requestsForKey(requests, 'k2'), 1);
  assert.equal(requestsForKey([{ id: 9, key_id: 'k3', scope: 'model', model_id: 'removed/model', status: 'pending', expired: false }], 'k3'), 1);
});

test('resetLabel counts self-service resets', () => {
  assert.equal(resetLabel({ reset_count: 2, self_reset_count: 1 }), 'Reset 2\u00d7 this window (1 self-service)');
  assert.equal(resetLabel({ reset_count: 2, self_reset_count: 0 }), 'Reset 2\u00d7 this window');
});

test('resetSource names where a reset came from', () => {
  assert.equal(resetSource({ self_service: true, request_id: 4 }), 'Self-service');
  assert.equal(resetSource({ self_service: false, request_id: 4 }), 'Request');
  assert.equal(resetSource({}), 'Admin');
});

test('recentSelfResets counts self-service decisions of the last 24 hours', () => {
  const now = Date.parse('2026-12-03T12:00:00Z');
  const requests = [
    { self_service: true, decided_at: '2026-12-03T11:00:00Z' },
    { self_service: true, decided_at: '2026-12-02T12:00:00Z' },
    { self_service: true, decided_at: '2026-12-02T11:59:00Z' },
    { self_service: false, decided_at: '2026-12-03T11:00:00Z' },
    { self_service: true, decided_at: 'soon' },
    { self_service: true },
    null,
  ];
  assert.equal(recentSelfResets(requests, now), 2);
  assert.equal(recentSelfResets(undefined, now), 0);
});

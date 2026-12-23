// Manual quota reset dialogs, history, and dashboard attention helpers (ADR 0017).
import { api } from './api.js';
import { h, emptyState, fmtNum, fmtDateTime, formDialog, skeletonRows, toast } from './ui.js';
import { emit, store } from './state.js';
import { shortModel } from './modelquotas.js';
import { formatTokensCompact } from './quotahelpers.js';
import { nextResetText } from './resetschedule.js';

const PERIOD_PHRASE = { daily: 'today', weekly: 'this week', monthly: 'this month', total: 'lifetime' };

export function isAdminUser() {
  return !store.authEnabled || store.role === 'admin';
}

export function resetLabel(row) {
  const n = row?.reset_count || 0;
  if (n <= 0) return '';
  const own = row?.self_reset_count || 0;
  return `Reset ${n}\u00d7 this window${own > 0 ? ` (${own} self-service)` : ''}`;
}

export function resetSource(r) {
  if (r?.self_service) return 'Self-service';
  return r?.request_id ? 'Request' : 'Admin';
}

export function recentSelfResets(requests, now = Date.now()) {
  // An unparsable or missing decided_at gives NaN, which fails the comparison.
  return (requests || []).filter((r) => r?.self_service && now - Date.parse(r.decided_at) <= 86400000).length;
}

export function resetTotalTooltip(row) {
  const t = row?.reset_total || 0;
  return t > 0 ? `${t} total` : '';
}

function activePendingRequests(requests) {
  const reqList = Array.isArray(requests) ? requests : (requests?.requests || []);
  return reqList
    .filter((r) => r && r.status === 'pending' && !r.expired)
    .sort((a, b) => {
      const ta = Date.parse(a.created_at || '') || 0;
      const tb = Date.parse(b.created_at || '') || 0;
      return ta !== tb ? ta - tb : (a.id || 0) - (b.id || 0);
    });
}

function requestRowKey(keyId, scope, modelId) {
  return `${keyId}\0${scope}\0${String(modelId || '').toLowerCase()}`;
}

export function pendingRequestIndex(requests) {
  const map = new Map();
  for (const r of activePendingRequests(requests)) {
    const k = requestRowKey(r.key_id, r.scope, r.model_id);
    if (!map.has(k)) map.set(k, r);
  }
  return map;
}

export function requestForRow(index, keyId, scope, modelId) {
  if (!index) return null;
  return index.get(requestRowKey(keyId, scope, modelId)) || null;
}

export function requestsForKey(requests, keyId) {
  return activePendingRequests(requests).filter((r) => r.key_id === keyId).length;
}

// Orders pending requests first (oldest first), then exhausted rows without a pending
// request, then near rows. A row with a pending request appears once, as the request.
export function exhaustedItems(overview, requests) {
  const pendingReqs = activePendingRequests(requests);

  const pendingKeys = new Set(
    pendingReqs.map((r) => requestRowKey(r.key_id, r.scope, r.model_id)),
  );
  const keyMap = new Map((overview?.keys || []).map((k) => [k.id, k]));

  const pendingItems = pendingReqs.map((req) => {
    const key = keyMap.get(req.key_id) || null;
    const modelId = req.model_id || '';
    const percent = req.quota_limit > 0 ? Math.min(100, Math.round(((req.usage_at || 0) / req.quota_limit) * 100)) : 100;
    return {
      kind: 'request',
      id: req.id,
      keyId: req.key_id,
      keyName: req.key_name || key?.name || req.key_id,
      scope: req.scope,
      modelId,
      label: req.scope === 'key' ? 'all models' : shortModel(modelId),
      usage: req.usage_at || 0,
      limit: req.quota_limit || 0,
      percent,
      note: req.note || '',
      createdAt: req.created_at,
      windowEnd: req.window_end,
      request: req,
      key,
    };
  });

  const exhaustedRows = [];
  const nearRows = [];

  for (const k of overview?.keys || []) {
    if (k.key_quota && (k.key_quota.status === 'exhausted' || k.key_quota.status === 'near')) {
      const dedupeKey = `${k.id}\0key\0`;
      if (!pendingKeys.has(dedupeKey)) {
        const item = {
          kind: 'row',
          status: k.key_quota.status,
          keyId: k.id,
          keyName: k.name,
          scope: 'key',
          modelId: '',
          label: 'all models',
          usage: k.key_quota.usage || 0,
          limit: k.key_quota.quota_limit || 0,
          percent: k.key_quota.percent || 0,
          resetAt: k.key_quota.reset_at,
          key: k,
          row: k.key_quota,
        };
        if (k.key_quota.status === 'exhausted') exhaustedRows.push(item);
        else nearRows.push(item);
      }
    }
    for (const r of k.model_quotas || []) {
      if (r.inactive || (r.status !== 'exhausted' && r.status !== 'near')) continue;
      const modelId = r.model_id || '';
      const dedupeKey = `${k.id}\0model\0${modelId.toLowerCase()}`;
      if (pendingKeys.has(dedupeKey)) continue;
      const item = {
        kind: 'row',
        status: r.status,
        keyId: k.id,
        keyName: k.name,
        scope: 'model',
        modelId,
        label: shortModel(modelId),
        usage: r.usage || 0,
        limit: r.quota_limit || 0,
        percent: r.percent || 0,
        resetAt: r.reset_at,
        key: k,
        row: r,
      };
      if (r.status === 'exhausted') exhaustedRows.push(item);
      else nearRows.push(item);
    }
  }

  exhaustedRows.sort((a, b) => b.percent - a.percent);
  nearRows.sort((a, b) => b.percent - a.percent);
  return [...pendingItems, ...exhaustedRows, ...nearRows];
}

// Keeps every pending request item and caps non-request rows (already ordered exhausted then near).
export function capAttentionItems(items, maxRows = 5) {
  const out = [];
  let rows = 0;
  for (const item of items || []) {
    if (item?.kind === 'request') {
      out.push(item);
      continue;
    }
    if (rows < maxRows) {
      out.push(item);
      rows++;
    }
  }
  return out;
}

export async function openResetDialog(key, row, onDone) {
  const isAll = !row;
  const scope = isAll ? 'all' : (row.model_id ? 'model' : 'key');
  const modelId = row?.model_id || '';
  const tz = key.effective_quota_reset_schedule?.timezone || 'UTC';

  let body;
  if (isAll) {
    body = `Reset all active quotas for ${key.name}? Counting restarts now; the next reset dates stay unchanged.`;
  } else {
    const rowLabel = row.model_id ? shortModel(row.model_id) : 'key quota';
    const periodText = PERIOD_PHRASE[row.quota_period] || row.quota_period || '';
    const nextText = row.reset_at
      ? `the next reset stays ${nextResetText(row.reset_at, tz)}.`
      : 'there is no scheduled reset.';
    body = `Reset ${rowLabel} for ${key.name}? Usage ${fmtNum(row.usage)} / ${fmtNum(row.quota_limit)}${periodText ? ' ' + periodText : ''}. Counting restarts now; ${nextText}`;
  }

  return formDialog({
    title: isAll ? 'Reset all quotas' : 'Reset quota',
    body,
    fields: [
      {
        name: 'note',
        label: 'Note (optional)',
        type: 'text',
        required: false,
        placeholder: 'Reason for reset (max 500 chars)',
      },
    ],
    submitText: isAll ? 'Reset all quotas' : 'Reset quota',
    onSubmit: async (vals) => {
      const note = String(vals.note || '').trim();
      if ([...note].length > 500) {
        throw new Error('Note must be 500 characters or fewer');
      }
      await api.post(`/keys/${encodeURIComponent(key.id)}/quota-resets`, {
        scope,
        model_id: modelId,
        note,
      });
      toast(isAll ? 'All active quotas reset' : 'Quota reset');
      emit('refresh-pending-resets');
      if (onDone) await onDone();
      return true;
    },
  });
}

export function openHistoryDialog(key) {
  const container = h('div', { class: 'qr-history-body' }, ...skeletonRows(4));
  const dlg = formDialog({
    title: `Quota reset history \u00b7 ${key.name}`,
    fields: [{ node: container }],
    submitText: 'Close',
    cancel: false,
    wide: true,
    onSubmit: async () => true,
  });

  api.get(`/keys/${encodeURIComponent(key.id)}/quota-resets`)
    .then((res) => {
      const resets = res?.resets || [];
      if (!resets.length) {
        container.replaceChildren(emptyState('clock', 'No quota resets yet', 'Resets for this key will appear here.'));
        return;
      }
      container.replaceChildren(
        h('div', { class: 'table-wrap' },
          h('table', { class: 'table qr-history-table' },
            h('thead', null, h('tr', null,
              ['Time', 'Row', 'Usage before', 'Limit', 'By', 'Source', 'Note'].map((t) => h('th', null, t)),
            )),
            h('tbody', null, resets.map((r) => {
              const ms = Date.parse(r.reset_at);
              const timeText = Number.isFinite(ms) ? fmtDateTime(ms) : r.reset_at;
              const rowText = r.scope === 'key' ? 'Key quota' : shortModel(r.model_id);
              const sourceText = resetSource(r);
              return h('tr', null,
                h('td', { title: r.reset_at, style: { whiteSpace: 'nowrap' } }, timeText),
                h('td', { title: r.model_id || 'key' }, r.scope === 'key' ? 'Key quota' : h('code', { style: { fontSize: '12px' } }, rowText)),
                h('td', { title: fmtNum(r.usage_before) }, formatTokensCompact(r.usage_before)),
                h('td', { title: fmtNum(r.quota_limit) }, formatTokensCompact(r.quota_limit)),
                h('td', null, r.reset_by || ''),
                h('td', null, h('span', { class: `badge${r.request_id ? ' ok' : ''}` }, sourceText)),
                h('td', { class: 'qr-history-note' }, r.note || h('span', { class: 'muted' }, '\u2014')),
              );
            })),
          ),
        ),
      );
    })
    .catch((err) => {
      container.replaceChildren(emptyState('alert', 'Could not load history', err.message));
    });

  return dlg;
}

export async function approveResetRequest(req, onDone) {
  try {
    await api.post(`/quota-reset-requests/${req.id}/approve`);
    toast('Quota reset request approved');
  } catch (err) {
    toast(err.message, 'error');
  }
  emit('refresh-pending-resets');
  if (onDone) await onDone();
}

export function openRejectDialog(req, onDone) {
  return formDialog({
    title: 'Reject quota reset request',
    body: `Decline ${req.label} reset request for ${req.keyName}?`,
    fields: [
      {
        name: 'reason',
        label: 'Reason (optional)',
        type: 'text',
        required: false,
        placeholder: 'Reason shown to key holder (max 500 chars)',
      },
    ],
    submitText: 'Reject request',
    danger: true,
    onSubmit: async (vals) => {
      const reason = String(vals.reason || '').trim();
      if ([...reason].length > 500) {
        throw new Error('Reason must be 500 characters or fewer');
      }
      await api.post(`/quota-reset-requests/${req.id}/reject`, { reason });
      toast('Quota reset request rejected');
      emit('refresh-pending-resets');
      if (onDone) await onDone();
      return true;
    },
  });
}

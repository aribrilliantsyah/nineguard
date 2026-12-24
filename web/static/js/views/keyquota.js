// Quota section of the API key modal: Key Quota (total) or Model Quotas (per Model), ADR 0007.
// endpoints.js passes in its existing Key Quota inputs as keyQuotaNode and reads the result
// through payload() / problem(). Rows are kept in memory and rendered from there.
import { api } from '../api.js';
import { h, icon, timeZone } from '../ui.js';
import { formatTokensCompact } from '../quotahelpers.js';
import {
  usedPeriods, neededFields, scheduleChoice, buildSchedulePayload, describeSchedule, scheduleSourceLabel, defaultSchedule, nextResetText,
} from '../resetschedule.js';
import { scheduleFields } from './schedulefields.js';
import {
  MODEL_QUOTA_PERIODS, barTone, shortModel, isModelAllowed, pickableModels, pickerSections, validateModelQuotaRows, velocityPresets,
} from '../modelquotas.js';

// Preset buttons for a limit input. They follow the selected reset period (labels and numbers),
// never change it, and disappear for Lifetime or when there is no history. Returns a span.
export function presetButtons(avgPerDay, limitInput, periodSelect, small = false) {
  const box = h('span', { style: { display: 'inline-flex', gap: '6px', flexWrap: 'wrap' } });
  function draw() {
    box.replaceChildren(...velocityPresets(avgPerDay, periodSelect.value).map((p) => h('button', {
      class: 'btn btn-sm', type: 'button',
      style: small ? { fontSize: '10.5px', padding: '1px 6px', height: '22px' } : null,
      title: `Set limit to ${p.factor}x the typical ${periodSelect.value} usage (${p.limit.toLocaleString('en-US')} tokens)`,
      onclick: () => { limitInput.value = String(p.limit); limitInput.dispatchEvent(new Event('input', { bubbles: true })); },
    }, `Set ${p.label}`)));
  }
  periodSelect.addEventListener('change', draw);
  draw();
  return box;
}

const REASON_LABEL = { removed: 'removed', disabled: 'disabled', no_access: 'no access' };

// ctx: { existingKey, isEdit, keyQuotaNode, keyPeriodSelect, getAccess(), groups, models, providers, globalSchedule }
// keyPeriodSelect is the Key Quota period <select>; the schedule block follows it and the rows.
// globalSchedule is the Global Reset Schedule object or null (ADR 0010).
export function quotaSection(ctx) {
  const { existingKey, isEdit, keyQuotaNode, keyPeriodSelect, getAccess, groups = [], models = [], providers = [], globalSchedule = null } = ctx;
  let mode = existingKey && existingKey.quota_mode === 'model' ? 'model' : 'key';
  let loaded = !isEdit; // until the stored rows arrive, payload() omits model_quotas (= leave unchanged)
  const rows = [];

  const lc = (s) => String(s).toLowerCase();
  const allowedNow = (id) => isModelAllowed(getAccess(), groups, id);

  function makeRow(src, stored) {
    const limit = h('input', { class: 'input', type: 'number', min: '1', step: '1', placeholder: 'tokens', style: { width: '130px' } });
    limit.value = src.quota_limit ? String(src.quota_limit) : '';
    const period = h('select', { class: 'select qk-period', 'aria-label': `Reset period for ${src.model_id}`, style: { width: '170px' } },
      MODEL_QUOTA_PERIODS.map(([v, l]) => h('option', { value: v, selected: v === (src.quota_period || 'daily') }, l)));
    const row = {
      modelId: src.model_id, stored, limit, period,
      usage: src.usage || 0, percent: src.percent || 0, status: src.status || 'ok', resetAt: src.reset_at || null,
      inactive: Boolean(src.inactive), reason: src.inactive_reason || '',
      notAllowed: false, velocity: h('div', { class: 'qrow-sub' }),
    };
    // History loads as soon as the row exists (one small request per row), so it is visible
    // without clicking. Inactive rows are not enforced, so they get none.
    if (isEdit && !row.inactive) {
      row.velocity.textContent = 'Loading usage history...';
      api.get(`/keys/${existingKey.id}/model-velocity`, { model: row.modelId }).then((v) => {
        const avg = v.tokens_7d_avg || 0;
        row.velocity.replaceChildren(
          h('span', { class: 'muted' }, 'History (approx.): '),
          h('span', { class: 'badge' }, `24h: ${formatTokensCompact(v.tokens_24h || 0)}`), ' ',
          h('span', { class: 'badge' }, `7d avg: ${formatTokensCompact(avg)}/day`), ' ',
          h('span', { class: 'badge' }, `30d: ${formatTokensCompact(v.tokens_30d || 0)}`), ' ',
          presetButtons(avg, limit, period));
      }).catch(() => { row.velocity.textContent = ''; });
    }
    return row;
  }

  function addRow(src, stored) {
    if (rows.some((r) => lc(r.modelId) === lc(src.model_id))) return;
    rows.push(makeRow(src, stored));
  }

  (existingKey && existingKey.model_quotas || []).forEach((q) => addRow(q, true));

  // The list response has no rows, so edit mode loads the full key once.
  if (isEdit) {
    api.get(`/keys/${existingKey.id}`).then((k) => {
      (k.model_quotas || []).forEach((q) => addRow(q, true));
      loadResets(k.quota_self_resets);
      loaded = true;
      render();
    }).catch(() => { loaded = false; render(); });
  }

  // ── Mode switch ──
  const btnKey = h('button', { type: 'button', class: 'seg-btn', 'aria-pressed': 'false', onclick: () => setMode('key') }, h('span', { class: 'seg-title' }, 'Key quota'), h('span', { class: 'seg-sub' }, 'one limit, all models'));
  const btnModel = h('button', { type: 'button', class: 'seg-btn', 'aria-pressed': 'false', onclick: () => setMode('model') }, h('span', { class: 'seg-title' }, 'Per model'), h('span', { class: 'seg-sub' }, 'a limit for each model'));
  const modeBar = h('div', { class: 'seg-wrap' },
    h('div', { class: 'seg-label' }, 'Quota mode ', h('span', { class: 'muted' }, '(only one is enforced)')),
    h('div', { class: 'seg', role: 'group', 'aria-label': 'Quota mode' }, btnKey, btnModel));
  const savedHint = h('div', { class: 'muted', style: { fontSize: '11.5px' } });
  const keyBox = h('div', null, keyQuotaNode, savedHint);

  // ── Model rows ──
  const tbody = h('tbody');
  const table = h('table', { class: 'table qk-table' },
    h('thead', null, h('tr', null, h('th', null, 'Model'), h('th', null, 'Token limit'), h('th', null, 'Reset period'), h('th', null, 'Used (current window)'), h('th', { class: 'num' }))),
    tbody);
  const empty = h('p', { class: 'muted', style: { fontSize: '12px', margin: '6px 0' } }, 'No Model Quotas. All models are unlimited for this key.');
  const loadErr = h('p', { class: 'muted', style: { fontSize: '12px', margin: '6px 0' } }, 'Could not load the saved Model Quotas. Saving will leave them unchanged.');
  const addBtn = h('button', { class: 'btn btn-sm', type: 'button', onclick: () => togglePicker() }, icon('plus'), 'Add model');
  const picker = h('div', { class: 'card', style: { display: 'none', padding: '10px', marginTop: '8px' } });
  const modelBox = h('div', null, h('div', { class: 'table-wrap' }, table), empty, loadErr,
    h('div', { style: { display: 'flex', alignItems: 'center', gap: '10px', marginTop: '8px' } }, addBtn,
      h('span', { class: 'muted', style: { fontSize: '11.5px' } }, 'Models without a row are unlimited for this key.')),
    picker);

  function bar(r) {
    const pct = Math.min(100, r.percent);
    return h('span', null,
      h('span', { class: `qbar ${barTone(r.status)}` }, h('i', { style: { width: `${pct}%` } })),
      h('span', { class: `qpct ${barTone(r.status)}` }, `${r.percent}%`),
      h('span', { class: 'muted', style: { marginLeft: '6px', fontSize: '11px' } }, formatTokensCompact(r.usage)));
  }

  function badge(r) {
    if (r.inactive) return h('span', { class: 'badge removed', title: 'Kept, but not enforced' }, REASON_LABEL[r.reason] || 'inactive');
    if (r.notAllowed) return h('span', { class: 'badge err' }, 'not allowed');
    if (r.stored && !allowedNow(r.modelId)) return h('span', { class: 'badge removed' }, 'no access');
    return null;
  }

  function renderRows() {
    tbody.replaceChildren(...rows.flatMap((r) => [h('tr', { class: r.inactive ? 'qrow-inactive' : '' },
      h('td', null, h('code', { style: { fontSize: '12px' } }, r.modelId), ' ', badge(r)),
      h('td', null, r.limit),
      h('td', null, r.period),
      h('td', null, r.inactive ? h('span', { class: 'muted' }, 'not enforced') : (r.stored ? bar(r) : h('span', { class: 'muted' }, 'new'))),
      h('td', { class: 'num' },
        h('button', { class: 'btn btn-sm', type: 'button', title: 'Remove', onclick: () => { rows.splice(rows.indexOf(r), 1); render(); } }, icon('x')))),
      // Usage history sits on its own full-width line so it never squeezes the model column.
      h('tr', { class: 'qrow-velocity' }, h('td', { colspan: '5' }, r.velocity))]));
    table.style.display = rows.length ? '' : 'none';
    empty.style.display = rows.length || !loaded ? 'none' : '';
    loadErr.style.display = !loaded && isEdit && !rows.length ? '' : 'none';
  }

  // ── Picker (inline panel) ──
  let pickerOpen = false;
  function togglePicker() {
    pickerOpen = !pickerOpen;
    picker.style.display = pickerOpen ? '' : 'none';
    if (pickerOpen) renderPicker('');
  }

  function renderPicker(query) {
    const taken = new Set(rows.map((r) => lc(r.modelId)));
    const q = lc(query).trim();
    const pickable = pickableModels(models, providers, getAccess(), groups, taken).filter((id) => !q || lc(id).includes(q));
    const checks = new Map();
    const search = h('input', { class: 'input', type: 'text', placeholder: 'Search models...', value: query, style: { width: '100%' } });
    search.addEventListener('input', () => renderPicker(search.value));
    const count = h('span', { class: 'muted', style: { fontSize: '11.5px' } }, '0 selected');
    const update = () => { count.textContent = `${[...checks.values()].filter((c) => c.checked).length} selected`; };

    const sections = pickerSections(pickable, groups).map((s) => h('div', null,
      h('div', { class: 'muted', style: { fontSize: '10.5px', fontWeight: '700', textTransform: 'uppercase', margin: '8px 4px 2px' } }, s.title),
      s.models.map((id) => {
        const cb = h('input', { type: 'checkbox' });
        cb.addEventListener('change', update);
        checks.set(id, cb);
        return h('label', { style: { display: 'flex', gap: '6px', alignItems: 'center', padding: '3px 4px', cursor: 'pointer', fontFamily: 'monospace', fontSize: '12px' } }, cb, id);
      })));

    picker.replaceChildren(search,
      h('div', { style: { maxHeight: '190px', overflowY: 'auto' } },
        sections.length ? sections : h('p', { class: 'muted', style: { fontSize: '12px', padding: '8px' } }, 'No more models to add. Only enabled models this key can use are listed.')),
      h('div', { style: { display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginTop: '8px' } }, count,
        h('button', { class: 'btn btn-sm btn-primary', type: 'button', onclick: () => {
          [...checks.entries()].filter(([, c]) => c.checked).forEach(([id]) => addRow({ model_id: id, quota_period: 'daily' }, false));
          pickerOpen = false;
          picker.style.display = 'none';
          render();
        } }, 'Add selected')));
    if (query) search.focus();
  }

  // ── Reset schedule (ADR 0010): applies to the Key Quota and every Model Quota of this key ──
  let choice = scheduleChoice(existingKey && existingKey.quota_reset_schedule);
  const ownSchedule = existingKey && existingKey.quota_reset_schedule;
  const fields = scheduleFields({ initial: ownSchedule || defaultSchedule(globalSchedule, timeZone()), onChange: () => onScheduleEdited() });
  const btnFollow = h('button', { type: 'button', class: 'seg-btn', 'aria-pressed': 'false', onclick: () => setChoice('follow') },
    h('span', { class: 'seg-title' }, 'Follow global'), h('span', { class: 'seg-sub' }, 'no schedule of its own'));
  const btnCustom = h('button', { type: 'button', class: 'seg-btn', 'aria-pressed': 'false', onclick: () => setChoice('custom') },
    h('span', { class: 'seg-title' }, 'Custom'), h('span', { class: 'seg-sub' }, 'this key only'));
  const followLine = h('div', { class: 'muted', style: { fontSize: '12px' } });
  const nextLine = h('div', { style: { fontSize: '12px' } });
  const schedProblem = h('div', { class: 'form-error', style: { margin: 0 } });
  const schedBox = h('div', { style: { display: 'flex', flexDirection: 'column', gap: '8px', paddingTop: '8px', borderTop: '1px solid var(--border)' } },
    h('div', { class: 'seg-wrap' },
      h('div', { class: 'seg-label' }, 'Reset schedule ', h('span', { class: 'muted' }, '(when quotas reset, applies to every quota of this key)')),
      h('div', { class: 'seg', role: 'group', 'aria-label': 'Reset schedule' }, btnFollow, btnCustom)),
    followLine, fields.node, schedProblem, nextLine);

  const periodsNow = () => usedPeriods({
    mode,
    keyPeriod: keyPeriodSelect ? keyPeriodSelect.value : 'none',
    rows: rows.map((r) => ({ period: r.period.value })),
  });

  let previewSeq = 0;
  let previewTimer = null;
  function onScheduleEdited() {
    schedProblem.textContent = choice === 'custom' ? fields.problem() : '';
    clearTimeout(previewTimer);
    previewTimer = setTimeout(refreshPreview, 250);
  }

  // "Next reset" comes from the server, so it is exactly what saving would produce, including
  // a Transitional Window (usage is kept, the current window ends at this reset).
  async function refreshPreview() {
    const periods = periodsNow();
    const need = neededFields(periods);
    if (!need.show) { nextLine.textContent = ''; return; }
    const seq = ++previewSeq;
    const own = choice === 'custom' ? buildSchedulePayload('custom', fields.value()) : null;
    if (choice === 'custom' && fields.problem()) { nextLine.textContent = ''; return; }
    let p;
    try {
      p = await api.post('/quotas/reset-preview', { key_id: isEdit ? existingKey.id : undefined, quota_reset_schedule: own });
    } catch { if (seq === previewSeq) nextLine.textContent = ''; return; }
    if (seq !== previewSeq) return; // a newer edit superseded this answer
    const eff = own || globalSchedule;
    const tz = eff ? eff.timezone : 'UTC';
    const first = periods.find((x) => x !== 'total');
    const iso = { daily: p.daily, weekly: p.weekly, monthly: p.monthly }[first];
    const transitional = (p.transitional || []).filter((x) => periods.includes(x)).length > 0;
    nextLine.replaceChildren(
      ...[
        h('span', { class: 'muted' }, `Next ${first} reset: `), h('b', null, nextResetText(iso, tz)),
        transitional ? h('div', { class: 'muted', style: { fontSize: '11.5px' } }, 'Usage is kept; the current window ends at this reset.') : null,
      ].filter(Boolean)); // replaceChildren(null) would render the text "null"
  }

  function setChoice(next) {
    choice = next;
    renderSchedule();
  }

  function renderSchedule() {
    const periods = periodsNow();
    const need = neededFields(periods);
    schedBox.style.display = need.show ? '' : 'none';
    btnFollow.classList.toggle('on', choice === 'follow'); btnFollow.setAttribute('aria-pressed', String(choice === 'follow'));
    btnCustom.classList.toggle('on', choice === 'custom'); btnCustom.setAttribute('aria-pressed', String(choice === 'custom'));
    fields.node.style.display = choice === 'custom' ? '' : 'none';
    fields.setNeeded(need);
    followLine.style.display = choice === 'follow' ? '' : 'none';
    followLine.textContent = `${scheduleSourceLabel(globalSchedule ? 'global' : 'default', globalSchedule)}${globalSchedule ? ` (${describeSchedule(globalSchedule, periods)})` : ''}`;
    onScheduleEdited();
  }

  // ── Self-service resets (ADR 0018): the key's own allowance, or the global one ──
  let ownResets = false;
  let resetsTouched = false;
  const resetsInput = h('input', { class: 'input', type: 'number', min: '0', max: '100', step: '1', 'aria-label': 'Self-service resets per window', style: { width: '130px' } });
  const followTitle = h('span', { class: 'seg-title' }, 'Use global');
  const btnGlobalResets = h('button', { type: 'button', class: 'seg-btn', 'aria-pressed': 'false', onclick: () => setOwnResets(false) },
    followTitle, h('span', { class: 'seg-sub' }, 'no value of its own'));
  const btnOwnResets = h('button', { type: 'button', class: 'seg-btn', 'aria-pressed': 'false', onclick: () => setOwnResets(true) },
    h('span', { class: 'seg-title' }, 'Custom'), h('span', { class: 'seg-sub' }, 'this key only'));
  const resetsProblem = h('div', { class: 'form-error', style: { margin: 0 } });
  const resetsBox = h('div', { style: { display: 'flex', flexDirection: 'column', gap: '8px', paddingTop: '8px', borderTop: '1px solid var(--border)' } },
    h('div', { class: 'seg-wrap' },
      h('div', { class: 'seg-label' }, 'Self-service resets ', h('span', { class: 'muted' }, '(per window, without admin approval; 0 turns it off)')),
      h('div', { class: 'seg', role: 'group', 'aria-label': 'Self-service resets' }, btnGlobalResets, btnOwnResets)),
    resetsInput, resetsProblem);
  resetsInput.addEventListener('input', () => { resetsTouched = true; renderResets(); });
  api.get('/settings/quota-self-resets')
    .then((s) => { followTitle.textContent = `Use global (${s.quota_self_resets})`; })
    .catch(() => {});

  const resetsBad = () => {
    const n = Number(resetsInput.value);
    return ownResets && (resetsInput.value === '' || !Number.isInteger(n) || n < 0 || n > 100)
      ? 'Self-service resets must be a whole number from 0 to 100.' : '';
  };

  // Called with the stored value once the full key has loaded; an edit made meanwhile wins.
  function loadResets(stored) {
    if (resetsTouched || stored == null) return;
    ownResets = true;
    resetsInput.value = String(stored);
  }

  function setOwnResets(next) {
    ownResets = next;
    resetsTouched = true;
    renderResets();
  }

  // Shown whenever the key has any quota, lifetime ones included.
  function renderResets() {
    const show = periodsNow().length > 0;
    resetsBox.style.display = show ? '' : 'none';
    btnGlobalResets.classList.toggle('on', !ownResets); btnGlobalResets.setAttribute('aria-pressed', String(!ownResets));
    btnOwnResets.classList.toggle('on', ownResets); btnOwnResets.setAttribute('aria-pressed', String(ownResets));
    resetsInput.style.display = ownResets ? '' : 'none';
    resetsInput.disabled = !ownResets || !show; // a hidden field must not fail the form's own validation
    resetsProblem.textContent = resetsBad();
  }

  // ── Mode + render ──
  function setMode(next) {
    mode = next;
    render();
  }

  function render() {
    btnKey.classList.toggle('on', mode === 'key'); btnKey.setAttribute('aria-pressed', String(mode === 'key'));
    btnModel.classList.toggle('on', mode === 'model'); btnModel.setAttribute('aria-pressed', String(mode === 'model'));
    keyBox.style.display = mode === 'key' ? '' : 'none';
    modelBox.style.display = mode === 'model' ? '' : 'none';
    savedHint.textContent = mode === 'key' && rows.length
      ? `${rows.length} model quota${rows.length === 1 ? '' : 's'} saved (inactive while in Key quota mode)` : '';
    refreshAccess();
    renderRows();
    renderSchedule();
    renderResets();
  }

  // The schedule and the self-service block both follow the periods in use.
  const refreshPeriodBlocks = () => { renderSchedule(); renderResets(); };

  // Re-check unsaved rows whenever the access settings change.
  function refreshAccess() {
    rows.forEach((r) => { r.notAllowed = !r.stored && !allowedNow(r.modelId); });
    if (modelBox.isConnected) renderRows();
    if (pickerOpen) renderPicker('');
  }

  const node = h('div', { class: 'key-panel' },
    modeBar, keyBox, modelBox, schedBox, resetsBox,
    h('p', { class: 'muted key-panel-note' }, icon('shield'),
      h('span', null, 'Soft post-facto gating: requests are blocked with HTTP 429 once consumed tokens reach the quota. Only one mode is enforced; the other mode\'s settings are kept.')));

  render();

  const rowData = () => rows.map((r) => ({ model_id: r.modelId, quota_limit: r.limit.value === '' ? 0 : Number(r.limit.value) }));

  return {
    node,
    refreshAccess,
    // The Key Quota period <select> changed: the blocks below follow the periods in use.
    refreshSchedule: refreshPeriodBlocks,
    // First problem blocking Save, or '' when fine.
    problem() {
      const bad = validateModelQuotaRows(rowData());
      if (bad) return bad;
      // A hidden schedule block (nothing resets) is not sent, so it cannot block Save either.
      if (choice === 'custom' && neededFields(periodsNow()).show) {
        const sp = fields.problem();
        if (sp) return sp;
      }
      // Like the schedule, a hidden block cannot block Save.
      if (periodsNow().length && resetsBad()) return resetsBad();
      const na = rows.find((r) => r.notAllowed);
      return na ? `${na.modelId} is not allowed by this key's access settings. Remove it or change the access.` : '';
    },
    // Fields merged into the save payload. model_quotas is left out until the stored rows
    // have loaded, so a fast save can never wipe them.
    payload() {
      const out = { quota_mode: mode };
      // follow -> null (clears an old custom schedule); custom -> the full object. Sent on every
      // save: the server keeps unused fields and only writes pins when the effective schedule changes.
      out.quota_reset_schedule = buildSchedulePayload(choice, fields.value());
      if (loaded) out.model_quotas = rows.map((r) => ({ model_id: r.modelId, quota_limit: Number(r.limit.value) || 0, quota_period: r.period.value }));
      // Left out until the stored value has loaded, like model_quotas.
      if (loaded && !resetsBad()) out.quota_self_resets = ownResets ? Number(resetsInput.value) : null;
      return out;
    },
    shortModel,
  };
}

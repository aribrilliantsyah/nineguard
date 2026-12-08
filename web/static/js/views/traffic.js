// Traffic Explorer: Kibana/Discover-style HTTP request, latency and token telemetry.
import { api } from '../api.js';
import { h, icon, fmtTime, fmtNum, fmtCompact, localDate, tzLabel, msOf, podColor, copy, toast, menu, emptyState, skeletonRows, debounce, searchableSelect, formDialog } from '../ui.js';
import { patchRoute } from '../state.js';
import { queryParams, rangeControls, searchTerms, highlight, toLocalInput, iso } from '../filters.js';
import { volumeChart } from '../chart.js';
import { formatCacheHitRate, thinkingBadge, fallbackBadge, protocolBadge, endpointPathForFormat } from '../diagnosticshelpers.js';
import { formatCost, costTooltip } from '../costhelpers.js';

const PAGE = 500;
const MAX_ROWS = 5000;

const TRAFFIC_STATUSES = [
  { id: '2xx', label: '2xx OK', cls: 'status-chip-2xx' },
  { id: '403', label: '403 Blocked', cls: 'status-chip-403' },
  { id: '4xx', label: '4xx Error', cls: 'status-chip-4xx' },
  { id: '5xx', label: '5xx Error', cls: 'status-chip-5xx' },
];

const TRAFFIC_SERIES = [
  { label: '5xx', levels: ['5xx'], color: 'var(--danger)' },
  { label: '4xx', levels: ['4xx'], color: 'var(--lv-warn)' },
  { label: '403', levels: ['403'], color: '#c42b1c' },
  { label: '2xx', levels: ['2xx'], color: 'var(--ok)' },
];

const keyOf = (x) => JSON.stringify([x.key, x.model, x.provider, x.ip, x.status, x.q, x.range, x.date, x.from, x.to, x.has_images, x.thinking, x.fallback, x.api_format, x.estimated]);

export function mount(root) {
  let p = {};
  let entries = [];
  let cursor = '';
  let result = null;
  let reqId = 0;
  let loadingMore = false;
  let liveTimer = null;
  let liveState = '';
  let chart = null;
  let terms = [];

  let heavyThreshold = 8000;
  let recordPayloads = 'disabled';
  let quotaWarnPercent = 80;
  let payloadRetentionHours = 24;
  let costSettings = { display_currency: 'USD', effective_rate: 1.0, effective_currency: 'USD', fx_rate_manual: '', cost_visible_to_keys: true };

  api.get('/settings/traffic').then(s => {
    if (s && s.heavy_token_threshold > 0) heavyThreshold = s.heavy_token_threshold;
    if (s && s.record_payloads) recordPayloads = s.record_payloads;
    if (s && s.quota_warn_percent > 0) quotaWarnPercent = s.quota_warn_percent;
    if (s && s.payload_retention_hours > 0) payloadRetentionHours = s.payload_retention_hours;
  }).catch(() => {});

  function reloadCostSettings() {
    api.get('/settings/cost').then(s => { if (s) costSettings = s; }).catch(() => {});
  }
  reloadCostSettings();

  function openRepriceModal() {
    const fromInput = h('input', { class: 'input', type: 'datetime-local' });
    const toInput = h('input', { class: 'input', type: 'datetime-local' });
    const modelInput = h('input', { class: 'input', type: 'text', placeholder: 'Optional (e.g. claude-3-5-sonnet)' });

    formDialog({
      title: 'Re-price Historical Requests',
      submitText: 'Run Re-price',
      danger: true,
      fields: [
        {
          label: 'Notice',
          node: h('p', { class: 'muted', style: { fontSize: '11.5px', margin: '0' } },
            'Recomputes cost_usd from stored token columns with current prices. Rows recorded before Usage Diagnostics have no prompt cache split and will be priced as 100% uncached input tokens.'
          )
        },
        { label: 'From Date/Time (optional)', node: fromInput },
        { label: 'To Date/Time (optional)', node: toInput },
        { label: 'Model ID (optional)', node: modelInput }
      ],
      onSubmit: async () => {
        const payload = {};
        if (fromInput.value) payload.from = new Date(fromInput.value).toISOString();
        if (toInput.value) payload.to = new Date(toInput.value).toISOString();
        if (modelInput.value.trim()) payload.model_id = modelInput.value.trim();

        const res = await api.post('/costs/reprice', payload);
        toast(`Successfully re-priced ${res.updated || 0} traffic requests`, 'ok');
        reload();
      }
    });
  }

  function openTrafficSettingsModal() {
    const input = h('input', {
      class: 'input',
      type: 'number',
      min: '1000',
      step: '1000',
      value: String(heavyThreshold)
    });
    const warnInput = h('input', { class: 'input', type: 'number', min: '1', max: '100', step: '1', value: String(quotaWarnPercent) });
    const payloadSel = h('select', { class: 'input' },
      h('option', { value: 'disabled', selected: recordPayloads === 'disabled' }, 'Disabled (Do not record)'),
      h('option', { value: 'errors_only', selected: recordPayloads === 'errors_only' }, 'Errors Only (4xx, 5xx)'),
      h('option', { value: 'all', selected: recordPayloads === 'all' }, 'All Requests')
    );
    const keepInput = h('input', { class: 'input', type: 'number', min: '1', max: '168', step: '1', value: String(payloadRetentionHours) });

    formDialog({
      title: 'Traffic & Alert Thresholds',
      submitText: 'Save Settings',
      fields: [
        {
          label: 'Heavy Request Threshold (Tokens)',
          node: h('div', null,
            input,
            h('p', { class: 'muted', style: { fontSize: '11.5px', margin: '4px 0 0' } },
              'Requests consuming at or above this token count are flagged with a Heavy badge in Traffic Explorer and trigger WARN logs.'
            )
          )
        },
        {
          label: 'Quota warning (%)',
          node: h('div', null,
            warnInput,
            h('p', { class: 'muted', style: { fontSize: '11.5px', margin: '4px 0 0' } },
              'Key Quotas and Model Quotas at or above this percentage are listed as near limit on the Dashboard and the Quotas page.'
            )
          )
        },
        {
          label: 'Payload Recording (Inspector & Replay)',
          node: h('div', null,
            payloadSel,
            h('p', { class: 'muted', style: { fontSize: '11.5px', margin: '4px 0 0' } },
              'Stores request and response bodies for debugging. Capped at 512KB per body. "All Requests" can grow to many GB; prefer Errors Only.'
            )
          )
        },
        {
          label: 'Keep payloads (hours)',
          node: h('div', null,
            keepInput,
            h('p', { class: 'muted', style: { fontSize: '11.5px', margin: '4px 0 0' } },
              'Recorded bodies older than this are deleted every hour. 1 to 168 hours (7 days).'
            )
          )
        }
      ],
      onSubmit: async () => {
        const val = parseInt(input.value, 10);
        if (isNaN(val) || val <= 0) throw new Error('Threshold must be a positive number');
        const pMode = payloadSel.value;
        const warn = parseInt(warnInput.value, 10);
        if (isNaN(warn) || warn < 1 || warn > 100) throw new Error('Quota warning must be between 1 and 100');
        const keep = parseInt(keepInput.value, 10);
        if (isNaN(keep) || keep < 1 || keep > 168) throw new Error('Keep payloads must be between 1 and 168 hours');
        await api.post('/settings/traffic', { heavy_token_threshold: val, record_payloads: pMode, quota_warn_percent: warn, payload_retention_hours: keep });
        quotaWarnPercent = warn;
        heavyThreshold = val;
        recordPayloads = pMode;
        payloadRetentionHours = keep;
        toast('Traffic settings updated', 'ok');
        renderRows();
      }
    });
  }

  const alertBtn = h('button', {
    class: 'btn btn-sm', type: 'button',
    title: 'Configure Traffic Spike Alert Threshold',
    onclick: openTrafficSettingsModal,
  }, icon('bell'), 'Alerts');

  let availableKeys = [];
  let availableModels = [];
  let availableProviders = [];

  const patch = (c) => patchRoute(c);

  // Range controls with stepper and custom time inputs
  const range = rangeControls((c) => patch(c.range === 'custom' || c.from || c.date ? { ...c, live: '' } : c));

  const select = (label, key, clears, searchPlaceholder) => searchableSelect({
    placeholder: label,
    searchPlaceholder,
    ariaLabel: label,
    clearable: true,
    compact: true,
    onChange: (val) => patch({ [key]: val, ...Object.fromEntries(clears.map((k) => [k, ''])) }),
  });

  const keySel = select('All client keys', 'key', [], 'Search client keys...');
  const modelSel = select('All models', 'model', [], 'Search models...');
  const providerSel = select('All providers', 'provider', [], 'Search providers...');

  const clearBtn = h('button', {
    class: 'btn btn-sm', type: 'button',
    onclick: () => patch({ key: '', key_id: '', model: '', provider: '', ip: '', status: '', q: '', has_images: '', fallback: '', thinking: '', api_format: '', estimated: '' }),
  }, icon('x'), 'Clear');

  const searchIn = h('input', {
    type: 'search', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Search traffic logs', 'data-log-search': '',
    placeholder: 'Search traffic logs  (press /)',
    title: 'Words are ANDed. "exact phrase", -exclude, or field filters key: model: provider: ip: status:',
  });

  const pushQuery = debounce(() => patch({ q: searchIn.value.trim() }), 400);
  searchIn.addEventListener('input', pushQuery);
  searchIn.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') patch({ q: searchIn.value.trim() });
    else if (e.key === 'Escape') searchIn.blur();
  });

  const searchBox = h('label', { class: 'tool-search' }, icon('search'), searchIn);

  // Status Filter Chips (2xx, 403, 4xx, 5xx)
  const chips = TRAFFIC_STATUSES.map((s) => h('button', {
    class: `chip ${s.cls}`, type: 'button', title: `Filter ${s.label}`,
    onclick: () => toggleStatus(s.id)
  }, h('i', { class: 'dot' }), s.label));

  const protoMessagesChip = h('button', {
    class: `chip tf-chip-messages ${p.api_format === 'messages' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests using Anthropic Messages API (/v1/messages)',
    onclick: () => patch({ api_format: p.api_format === 'messages' ? '' : 'messages' }),
  }, '/v1/messages');

  const protoChatChip = h('button', {
    class: `chip tf-chip-chat ${p.api_format === 'chat' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests using OpenAI Chat Completions API (/v1/chat/completions)',
    onclick: () => patch({ api_format: p.api_format === 'chat' ? '' : 'chat' }),
  }, '/v1/chat');

  const protoResponsesChip = h('button', {
    class: `chip tf-chip-responses ${p.api_format === 'responses' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests using OpenAI Responses API (/v1/responses)',
    onclick: () => patch({ api_format: p.api_format === 'responses' ? '' : 'responses' }),
  }, '/v1/responses');

  const imgChip = h('button', {
    class: `chip tf-chip-images ${p.has_images ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests containing attached images',
    onclick: () => patch({ has_images: p.has_images ? '' : '1' }),
  }, icon('image'), 'Images');

  const fallbackChip = h('button', {
    class: `chip tf-chip-fallback ${p.fallback === '1' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests where model fallback occurred',
    onclick: () => patch({ fallback: p.fallback === '1' ? '' : '1' }),
  }, icon('alert'), 'Fallback');

  const thinkingLostChip = h('button', {
    class: `chip tf-chip-lost ${p.thinking === 'lost' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests where thinking was requested but lost upstream',
    onclick: () => patch({ thinking: p.thinking === 'lost' ? '' : 'lost' }),
  }, icon('brain'), 'Lost thinking');

  const thinkingUnverifiedChip = h('button', {
    class: `chip tf-chip-unverified ${p.thinking === 'unverified' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests where thinking was requested but unverified upstream',
    onclick: () => patch({ thinking: p.thinking === 'unverified' ? '' : 'unverified' }),
  }, icon('brain'), 'Unverified thinking');

  const thinkingDeliveredChip = h('button', {
    class: `chip tf-chip-thinking ${p.thinking === 'delivered' ? 'active' : ''}`,
    type: 'button',
    title: 'Filter requests where thinking was delivered',
    onclick: () => patch({ thinking: p.thinking === 'delivered' ? '' : 'delivered' }),
  }, icon('brain'), 'Thinking');

  const liveBtn = h('button', { class: 'chip live', type: 'button', onclick: toggleLive });

  const exportBtn = h('button', {
    class: 'btn btn-sm', type: 'button',
    onclick: () => menu(exportBtn, [
      { label: 'Export matching traffic logs' },
      { icon: 'download', text: 'CSV', onClick: () => doExport('csv') },
      { icon: 'download', text: 'JSON', onClick: () => doExport('json') },
    ]),
  }, icon('download'), 'Export');

  const chartBox = h('div', { class: 'histogram' });
  const body = h('div', { class: 'log-body' });
  const status = h('div', { class: 'statusbar' });

  root.append(h('div', { class: 'page-fill' },
    h('div', { class: 'toolbar' },
      searchBox, range.el, h('span', { class: 'sep' }), keySel, modelSel, providerSel, clearBtn,
      h('span', { class: 'spacer' }), h('span', { class: 'chips' }, ...chips, protoMessagesChip, protoChatChip, protoResponsesChip, imgChip, fallbackChip, thinkingLostChip, thinkingUnverifiedChip, thinkingDeliveredChip),
      h('div', { class: 'tf-actions' }, liveBtn, alertBtn, exportBtn)),
    chartBox,
    h('div', { class: 'log-table traffic-table' },
      h('div', { class: 'log-head' },
        h('span', { title: `Local time zone (${tzLabel()})` }, 'Time'),
        h('span', null, 'Guard Status'),
        h('span', null, 'Client Key'),
        h('span', null, 'Target Model'),
        h('span', { class: 'num' }, 'Tokens'),
        h('span', { class: 'num' }, 'Est. Cost'),
        h('span', { class: 'num' }, 'Latency'),
        h('span', null, 'Client IP')),
      body),
    status));

  body.addEventListener('scroll', () => {
    if (cursor && !p.live && body.scrollTop + body.clientHeight > body.scrollHeight - 300) loadMore();
  }, { passive: true });

  // ── Status Filters ──
  const statusSet = () => new Set(p.status ? p.status.split(',') : TRAFFIC_STATUSES.map((s) => s.id));
  function toggleStatus(id) {
    const set = statusSet();
    if (set.has(id)) set.delete(id);
    else set.add(id);
    if (!set.size) return;
    patch({ status: set.size === TRAFFIC_STATUSES.length ? '' : TRAFFIC_STATUSES.map((s) => s.id).filter((x) => set.has(x)).join(',') });
  }

  function toggleLive() {
    if (p.live) return patch({ live: '' });
    const pastDay = (!p.range || p.range === 'day') && p.date && p.date !== localDate();
    patch({ live: '1', ...(pastDay || p.range === 'custom' ? { range: '15m', date: '', from: '', to: '' } : {}) });
  }

  function fill(sel, all, options, value) {
    if (sel.setOptions) {
      sel.setOptions(options, value, all);
      return;
    }
    const opts = value && !options.includes(value) ? [value, ...options] : options;
    sel.replaceChildren(h('option', { value: '' }, all), ...opts.map((o) => h('option', { value: o }, o)));
    sel.value = value || '';
    sel.classList.toggle('has-value', !!value);
  }

  function getModelOptions() {
    const map = new Map();
    availableModels.forEach((m) => {
      const id = typeof m === 'string' ? m : (m.id || m.name);
      if (id) {
        let badge = (typeof m === 'object' && m.provider_id) ? m.provider_id : '';
        if (!badge && id.includes('/')) badge = id.split('/')[0];
        map.set(id, { value: id, label: id, badge });
      }
    });
    entries.forEach((e) => {
      if (e.model && !map.has(e.model)) {
        const badge = e.provider_id || (e.model.includes('/') ? e.model.split('/')[0] : '');
        map.set(e.model, { value: e.model, label: e.model, badge });
      }
    });
    return Array.from(map.values()).sort((a, b) => a.label.localeCompare(b.label));
  }

  function getKeyOptions() {
    const map = new Map();
    availableKeys.forEach((k) => {
      const name = typeof k === 'string' ? k : (k.name || k.key);
      const val = typeof k === 'string' ? k : (k.name || k.key);
      if (name) {
        const label = (typeof k === 'object' && k.name && k.key) ? `${k.name} (${k.key})` : name;
        map.set(val, { value: val, label, badge: (typeof k === 'object' && k.role) ? k.role : 'key' });
      }
    });
    entries.forEach((e) => {
      const id = e.api_key_name || e.api_key;
      if (id && !map.has(id)) {
        const label = (e.api_key_name && e.api_key) ? `${e.api_key_name} (${e.api_key})` : id;
        map.set(id, { value: id, label, badge: 'traffic' });
      }
    });
    return Array.from(map.values()).sort((a, b) => a.label.localeCompare(b.label));
  }

  function getProviderOptions() {
    const map = new Map();
    availableProviders.forEach((pr) => {
      const id = typeof pr === 'string' ? pr : (pr.id || pr.prefix || pr.name);
      if (id) {
        const label = (typeof pr === 'object' && pr.name) ? `${pr.name} (${pr.prefix || id})` : id;
        const badge = (typeof pr === 'object' && pr.prefix) ? pr.prefix : 'provider';
        map.set(id, { value: id, label, badge });
      }
    });
    entries.forEach((e) => {
      if (e.provider_id && !map.has(e.provider_id)) {
        map.set(e.provider_id, { value: e.provider_id, label: e.provider_id, badge: 'traffic' });
      }
    });
    return Array.from(map.values()).sort((a, b) => a.label.localeCompare(b.label));
  }

  function syncControls() {
    range.sync(p);
    if (document.activeElement !== searchIn) searchIn.value = p.q || '';

    fill(keySel, 'All client keys', getKeyOptions(), p.key);
    fill(modelSel, 'All models', getModelOptions(), p.model);
    fill(providerSel, 'All providers', getProviderOptions(), p.provider);

    const set = statusSet();
    chips.forEach((c, i) => c.classList.toggle('active', set.has(TRAFFIC_STATUSES[i].id)));

    protoMessagesChip.classList.toggle('active', p.api_format === 'messages');
    protoChatChip.classList.toggle('active', p.api_format === 'chat');
    protoResponsesChip.classList.toggle('active', p.api_format === 'responses');
    thinkingLostChip.classList.toggle('active', p.thinking === 'lost');
    thinkingDeliveredChip.classList.toggle('active', p.thinking === 'delivered');
    fallbackChip.classList.toggle('active', p.fallback === '1');
    imgChip.classList.toggle('active', !!p.has_images);

    clearBtn.hidden = !(p.key || p.key_id || p.model || p.provider || p.ip || p.status || p.q || p.has_images || p.fallback || p.thinking || p.api_format || p.estimated);

    liveBtn.classList.toggle('active', !!p.live);
    liveBtn.title = p.live ? 'Stop following new requests' : 'Follow new requests in real time';
    liveBtn.replaceChildren(icon(p.live ? 'pause' : 'play'), 'Live',
      ...(p.live ? [h('i', { class: `live-dot${liveState === 'open' ? '' : ' wait'}`, title: liveState === 'open' ? 'Live active' : 'Connecting' })] : []));
  }

  async function loadCatalogs() {
    try {
      const [keysRes, modelsRes, providersRes] = await Promise.allSettled([
        api.get('/keys'),
        api.get('/models'),
        api.get('/providers'),
      ]);
      if (keysRes.status === 'fulfilled') {
        availableKeys = Array.isArray(keysRes.value) ? keysRes.value : (keysRes.value?.keys || []);
      }
      if (modelsRes.status === 'fulfilled') {
        availableModels = Array.isArray(modelsRes.value) ? modelsRes.value : (modelsRes.value?.models || []);
      }
      if (providersRes.status === 'fulfilled') {
        availableProviders = Array.isArray(providersRes.value) ? providersRes.value : (providersRes.value?.providers || []);
      }
      syncControls();
    } catch { /* ignore */ }
  }

  // ── Loading ──
  async function reload() {
    const id = ++reqId;
    entries = [];
    cursor = '';
    result = null;
    terms = searchTerms(p.q);
    body.replaceChildren(...skeletonRows(14));
    chart?.destroy();
    chart = null;
    chartBox.replaceChildren(h('div', { class: 'skel', style: { height: '94px' } }));
    renderStatus(true);

    const q = queryParams(p);
    const [logs, vol] = await Promise.allSettled([
      api.get('/traffic', { ...q, limit: PAGE }),
      api.get('/traffic/volume', { ...q, to: q.to || iso(Date.now()), buckets: 60 }),
    ]);

    if (id !== reqId) return;

    if (logs.status === 'fulfilled') {
      result = logs.value;
      entries = result.entries || result.logs || [];
      cursor = result.next_cursor || '';
      renderRows();
    } else {
      body.replaceChildren(emptyState('alert', 'Could not load traffic logs', logs.reason.message));
    }
    renderChart(vol);
    renderStatus();
  }

  async function loadMore() {
    if (!cursor || loadingMore) return;
    loadingMore = true;
    renderStatus();
    const id = reqId;
    try {
      const res = await api.get('/traffic', { ...queryParams(p), limit: PAGE, cursor });
      if (id !== reqId) return;
      const fresh = res.entries || res.logs || [];
      cursor = res.next_cursor || '';
      result = res;
      if (!entries.length) body.replaceChildren();
      entries = entries.concat(fresh);
      const frag = document.createDocumentFragment();
      fresh.forEach((e) => frag.append(rowEl(e)));
      body.append(frag);
      if (!entries.length) body.replaceChildren(emptyView());
    } catch (e) {
      toast(e.message, 'error');
    } finally {
      loadingMore = false;
      renderStatus();
    }
  }

  // ── Live tail ──
  function startLive() {
    if (liveTimer) return;
    liveState = 'open';
    syncControls();
    liveTimer = setInterval(pollFresh, 2500);
  }

  function stopLive() {
    if (liveTimer) clearInterval(liveTimer);
    liveTimer = null;
    liveState = '';
  }

  async function pollFresh() {
    if (!result || !p.live) return;
    try {
      const q = { ...queryParams(p), limit: 50 };
      const res = await api.get('/traffic', q);
      const fresh = res.entries || res.logs || [];
      if (!fresh.length) return;

      const newestId = entries.length ? entries[0].id : 0;
      const unseens = fresh.filter((e) => e.id > newestId);
      if (unseens.length) {
        addFresh(unseens.reverse());
      }
    } catch { /* ignore network glitches */ }
  }

  function addFresh(list) {
    if (!result || !p.live) return;
    if (!entries.length) body.replaceChildren();
    const before = body.scrollHeight;
    const top = body.scrollTop;
    const frag = document.createDocumentFragment();
    list.forEach((e) => {
      const r = rowEl(e);
      r.classList.add('fresh');
      frag.append(r);
    });
    body.prepend(frag);
    entries = list.concat(entries);
    if (entries.length > MAX_ROWS) {
      const excess = entries.length - MAX_ROWS;
      entries.length = MAX_ROWS;
      for (let i = 0; i < excess; i++) body.lastElementChild?.remove();
    }
    if (top > 0) body.scrollTop = top + (body.scrollHeight - before);
    syncControls();
    renderStatus();
  }

  async function doExport(format) {
    try {
      toast(`Preparing ${format.toUpperCase()} export...`);
      await api.download('/traffic/export', { ...queryParams(p), format });
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  // ── Rendering ──
  function renderChart(vol) {
    if (vol.status !== 'fulfilled') {
      chartBox.replaceChildren(h('div', { class: 'vchart-empty error-text' }, vol.reason.message));
      return;
    }
    chart = volumeChart(vol.value, {
      series: TRAFFIC_SERIES,
      height: 74,
      onSelect: (from, to) => patch({ range: 'custom', date: '', live: '', from: toLocalInput(from), to: toLocalInput(Math.max(to - 1, from)) }),
    });
    chartBox.replaceChildren(chart.el);
  }

  function renderRows() {
    syncControls();
    if (!entries.length) {
      body.replaceChildren(emptyView());
      return;
    }
    const frag = document.createDocumentFragment();
    entries.forEach((e) => frag.append(rowEl(e)));
    body.replaceChildren(frag);
    body.scrollTop = 0;
  }

  function emptyView() {
    if (p.live) return emptyState('activity', 'Waiting for new requests', 'Nothing matched yet. New requests to NineGuard appear here in real time.');
    return emptyState('inbox', 'No traffic recorded yet', 'Nothing in this time range matches the current filters.',
      h('span', { class: 'input-group' },
        h('button', { class: 'btn btn-sm', onclick: () => patch({ range: '24h', date: '', from: '', to: '' }) }, 'Last 24 hours'),
        h('button', { class: 'btn btn-sm', onclick: () => patch({ range: '', date: '', from: '', to: '', key: '', key_id: '', model: '', provider: '', ip: '', status: '', q: '' }) }, 'Reset filters')));
  }

  function renderStatusBadge(code) {
    const isOk = code >= 200 && code < 400;
    const isBlk = code === 403;
    const statusClass = isOk ? 's-2xx' : (isBlk ? 's-403' : (code < 500 ? 's-warn' : 's-err'));
    const statusText = isBlk ? '403 Blocked' : (isOk ? `${code} OK` : `${code} Error`);
    const statusIcon = isBlk ? icon('shield') : (isOk ? icon('checkmark') : icon('alert'));

    return h('span', { class: `badge-status ${statusClass}` },
      statusIcon,
      statusText
    );
  }

  function rowEl(e) {
    const ms = msOf(e);
    const isErr = e.status_code === 403 || e.status_code >= 500;
    const isWarn = e.status_code >= 400 && !isErr;
    const rowCls = e.status_code === 403 ? 's-row-403' : (isErr ? 'lv-ERROR' : (isWarn ? 'lv-WARN' : ''));

    // Time: formatted e.g. "09:59:58 AM" matching dashboard
    const dateObj = e.timestamp ? new Date(e.timestamp) : (ms ? new Date(ms) : null);
    const timeStr = dateObj ? dateObj.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' }) : '-';

    // Model prefix and short name
    const slashIdx = (e.model || '').lastIndexOf('/');
    const modShort = slashIdx >= 0 ? e.model.slice(slashIdx + 1) : (e.model || '-');
    const modPrefix = slashIdx >= 0 ? e.model.slice(0, slashIdx + 1) : '';

    // Latency and Stream badge
    const latStr = e.duration_ms > 0 ? `${fmtNum(e.duration_ms)}ms` : '< 1ms';
    const streamBadge = e.stream ? h('span', { class: 'badge', style: { fontSize: '9.5px', padding: '1px 4px', marginLeft: '4px' } }, 'SSE') : null;

    const row = h('div', { class: `row ${rowCls}`, onclick: () => toggleDetail(row, e) },
      // 1. Time
      h('span', { class: 'c-time', title: e.timestamp ? new Date(e.timestamp).toLocaleString() : timeStr }, timeStr),
      // 2. Guard Status
      h('span', null, renderStatusBadge(e.status_code)),
      // 3. Client Key
      h('span', { class: 'c-key', title: `${e.api_key_name || 'Client Key'}${e.api_key ? ` (${e.api_key})` : ''}` },
        h('b', null, highlight(e.api_key_name || 'Client Key', terms)),
        e.api_key ? h('span', { class: 'muted' }, highlight(e.api_key, terms)) : null
      ),
      // 4. Target Model
      h('span', { class: 'c-model', title: `${e.model || '-'}${e.error_message ? `\nError: ${e.error_message}` : ''}` },
        modPrefix ? h('span', { class: 'source-ns' }, modPrefix) : null,
        h('span', { class: 'strong' }, highlight(modShort, terms)),
        e.model_removed ? h('span', { class: 'badge removed removed-tag', title: 'This model was removed from its provider' }, 'removed') : null,
        (heavyThreshold > 0 && (e.total_tokens || 0) >= heavyThreshold) ? h('span', {
          class: 'badge tf-badge tf-badge-heavy',
          title: `Heavy request: ${fmtNum(e.total_tokens)} tokens (>= ${fmtNum(heavyThreshold)} threshold)`
        }, icon('alert'), 'Heavy') : null,
        e.has_images ? h('span', {
          class: 'badge tf-badge tf-badge-images',
          title: `Multimodal: prompt history contains ${e.image_count || 1} image(s) in conversation context`
        }, icon('image'), String(e.image_count > 1 ? e.image_count : 1)) : null,
        (() => {
          if (e.api_format !== 'messages' && e.api_format !== 'responses') return null;
          const pb = protocolBadge(e.api_format);
          if (!pb) return null;
          return h('span', { class: `badge tf-badge ${pb.cls}`, title: pb.title }, pb.text);
        })(),
        (() => {
          const tb = thinkingBadge(e.thinking_requested, e.thinking_delivered, e.reasoning_tokens, e.api_format, e.model, e.thinking_unverified);
          if (!tb) return null;
          return h('span', { class: `badge tf-badge ${tb.cls}`, title: tb.title }, icon(tb.icon), tb.text);
        })(),
        (() => {
          const fb = fallbackBadge(e.model_fallback, e.model, e.served_model);
          if (!fb) return null;
          return h('span', { class: `badge tf-badge ${fb.cls}`, title: fb.title }, icon(fb.icon), fb.text);
        })(),
        e.plugins_applied ? h('span', {
          class: 'badge tf-badge tf-badge-plugins',
          title: `Plugins applied: ${e.plugins_applied}`
        }, icon('puzzle'), e.plugins_applied) : null,
        e.tokens_saved > 0 ? h('span', {
          class: 'badge ok',
          style: { fontSize: '9.5px', padding: '1px 5px', marginLeft: '4px' },
          title: `Tokens saved: ${e.tokens_saved}`
        }, `-${fmtCompact(e.tokens_saved)} tok`) : null,
        e.error_message ? h('span', { class: 'traffic-err-msg' }, '(', highlight(e.error_message, terms), ')') : null
      ),
      // 5. Tokens
      h('span', { class: 'num c-tokens' },
        h('span', {
          title: `Prompt: ${fmtNum(e.prompt_tokens || 0)} · Comp: ${fmtNum(e.completion_tokens || 0)}${e.cache_read_tokens > 0 ? ` · Cache: ${formatCacheHitRate(e.cache_read_tokens, e.prompt_tokens)} (${fmtNum(e.cache_read_tokens)})` : ''}${e.reasoning_tokens > 0 ? ` · Reasoning: ${fmtNum(e.reasoning_tokens)}` : ''}${e.usage_estimated ? '\n≈ Estimated usage (upstream reported no token counts)' : ''}`
        },
          e.usage_estimated ? '≈ ' : '',
          fmtCompact(e.total_tokens || 0)
        ),
        (() => {
          const hitRate = formatCacheHitRate(e.cache_read_tokens, e.prompt_tokens);
          if (!hitRate) return null;
          return h('span', {
            class: 'badge',
            style: { fontSize: '8.5px', padding: '0px 3px', marginLeft: '3px', opacity: 0.8 },
            title: `Cache hit rate: ${hitRate} (${fmtCompact(e.cache_read_tokens)} read / ${fmtCompact(e.prompt_tokens)} prompt)`
          }, hitRate);
        })()
      ),
      // 6. Est. Cost
      h('span', {
        class: 'num c-cost',
        title: costTooltip(e.cost_usd, costSettings.effective_currency, costSettings.effective_rate, costSettings.fx_rate_synced_at)
      }, formatCost(e.cost_usd, costSettings.effective_currency, costSettings.effective_rate, 0)),
      // 6. Latency
      h('span', { class: 'num c-lat' },
        latStr,
        streamBadge
      ),
      // 7. Client IP
      h('span', { class: 'c-ip muted', title: e.client_ip || '' },
        highlight(e.client_ip || '-', terms)
      )
    );
    return row;
  }

  function toggleDetail(row, e) {
    if (getSelection()?.toString()) return;
    const open = row.nextElementSibling?.classList.contains('detail');
    body.querySelectorAll('.detail').forEach((d) => {
      d.previousElementSibling?.classList.remove('open');
      d.remove();
    });
    if (open) return;
    row.classList.add('open');
    row.after(detailEl(e));
  }

  function formatDuration(ms) {
    if (ms < 1000) return `${ms}ms`;
    return `${(ms / 1000).toFixed(2)}s`;
  }

  function detailEl(e) {
    const ms = msOf(e);
    let statusText = `${e.status_code}`;
    if (e.status_code === 200) statusText = '200 OK';
    else if (e.status_code === 403) statusText = '403 Forbidden (Blocked by NineGuard Firewall)';
    else if (e.status_code === 400) statusText = '400 Bad Request';
    else if (e.status_code === 401) statusText = '401 Unauthorized';
    else if (e.status_code === 404) statusText = '404 Not Found';
    else if (e.status_code === 429) statusText = '429 Too Many Requests (Rate Limited)';
    else if (e.status_code === 500) statusText = '500 Internal Server Error';
    else if (e.status_code === 502) statusText = '502 Bad Gateway (Upstream Provider Error)';
    else if (e.status_code === 503) statusText = '503 Service Unavailable';
    else if (e.status_code === 504) statusText = '504 Gateway Timeout';
    else if (e.status_code >= 200 && e.status_code < 300) statusText = `${e.status_code} OK`;
    else if (e.status_code >= 400 && e.status_code < 500) statusText = `${e.status_code} Client Error`;
    else if (e.status_code >= 500) statusText = `${e.status_code} Server Error`;

    const meta = [
      ['Timestamp', e.timestamp ? new Date(e.timestamp).toLocaleString() : '-'],
      ['Guard Status', statusText],
      ['API Protocol', e.api_format || 'chat (OpenAI)'],
      ['Client Key', e.api_key_name ? `${e.api_key_name} (${e.api_key})` : (e.api_key || '-')],
      ['Target Model', e.model ? (e.model_removed ? `${e.model} (removed from provider)` : e.model) : '-'],
      ['Served Model', e.served_model ? (e.model_fallback ? `${e.served_model} (Fallback from ${e.model})` : e.served_model) : (e.model || '-')],
      ['Thinking Status', (() => {
        if (e.thinking_delivered) {
          return `Delivered (${e.reasoning_tokens > 0 ? fmtNum(e.reasoning_tokens) + ' reasoning tokens' : 'observed in response'})`;
        }
        if (e.thinking_requested) {
          if (e.thinking_unverified) {
            return 'Unverified (thinking was requested but upstream did not report whether it reasoned)';
          }
          return 'Lost (requested by client, but no reasoning returned upstream)';
        }
        return 'Not requested';
      })()],
      ['Images in Prompt Context', e.has_images ? `${e.image_count || 1} image(s) in conversation history` : 'None (text only)'],
      ['Provider', e.provider_id || '(default upstream)'],
      ['Estimated Cost', e.cost_usd != null ? formatCost(e.cost_usd, costSettings.effective_currency, costSettings.effective_rate, 0) : '— (unpriced or estimated usage)'],
      ['Tokens', `${fmtNum(e.total_tokens)} (prompt: ${fmtNum(e.prompt_tokens)}, completion: ${fmtNum(e.completion_tokens)})${e.usage_estimated ? ' [≈ Estimated]' : ''}`],
      ['Cache Breakdown', (e.cache_read_tokens || e.cache_write_tokens)
        ? `Read: ${fmtNum(e.cache_read_tokens || 0)} (${formatCacheHitRate(e.cache_read_tokens, e.prompt_tokens)} hit rate) · Write: ${fmtNum(e.cache_write_tokens || 0)}`
        : 'None'],
      ['Tokens Saved', e.tokens_saved ? `${fmtNum(e.tokens_saved)} tokens` : '0'],
      ['Plugin Overhead (est.)', e.tokens_overhead ? `+${fmtNum(e.tokens_overhead)} tokens` : '0'],
      ['Plugins Applied', e.plugins_applied || '(none)'],
      ['Plugins Skipped', e.plugins_skipped || '(none)'],
      ['Plugin Errors', e.plugin_errors || '(none)'],
      ['Plugin Latency', e.plugin_ms ? `${e.plugin_ms}ms` : '0ms'],
      ['Latency', formatDuration(e.duration_ms)],
      ['Mode', e.stream ? 'Server-Sent Events (SSE)' : 'Synchronous JSON'],
      ['Client IP', e.client_ip || '-'],
    ];

    const action = (ic, text, fn) => h('button', { class: 'btn btn-sm', type: 'button', onclick: fn }, icon(ic), text);

    const payloadContainer = h('div', { class: 'payload-container', style: { marginTop: '12px', borderTop: '1px solid var(--border)', paddingTop: '10px' } });

    api.get(`/traffic/${e.id}/payload`).then((pay) => {
      if (!pay || (!pay.request_body && !pay.response_body)) return;

      const reqPre = h('pre', { class: 'detail-msg', style: { maxHeight: '250px', overflowY: 'auto' } });
      const respPre = h('pre', { class: 'detail-msg', style: { maxHeight: '250px', overflowY: 'auto' } });

      try {
        reqPre.textContent = JSON.stringify(JSON.parse(pay.request_body), null, 2);
      } catch {
        reqPre.textContent = pay.request_body || '(empty)';
      }

      try {
        respPre.textContent = JSON.stringify(JSON.parse(pay.response_body), null, 2);
      } catch {
        respPre.textContent = pay.response_body || '(empty)';
      }

      const btnReq = h('button', {
        class: 'tab active',
        type: 'button',
        onclick: () => {
          btnReq.classList.add('active');
          btnResp.classList.remove('active');
          reqPre.style.display = 'block';
          respPre.style.display = 'none';
        }
      }, 'Prompt / Request Body');

      const btnResp = h('button', {
        class: 'tab',
        type: 'button',
        onclick: () => {
          btnResp.classList.add('active');
          btnReq.classList.remove('active');
          reqPre.style.display = 'none';
          respPre.style.display = 'block';
        }
      }, 'Response Body');

      respPre.style.display = 'none';

      const copyCurlBtn = h('button', {
        class: 'btn btn-sm',
        type: 'button',
        onclick: () => {
          const origin = location.origin || 'http://localhost:8080';
          const ep = endpointPathForFormat(e.api_format);
          const anthropicHdr = (e.api_format === 'messages' || (typeof e.api_format === 'string' && e.api_format.trim().toLowerCase() === 'messages'))
            ? ' \\\n  -H "anthropic-version: 2023-06-01"'
            : '';
          const curl = `curl -X POST ${origin}${ep} \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer <NINEGUARD_API_KEY>"${anthropicHdr} \\\n  -d '${(pay.request_body || '').replace(/'/g, "'\\''")}'`;
          copy(curl);
        }
      }, icon('copy'), 'Copy as cURL');

      payloadContainer.replaceChildren(
        h('div', { style: { display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '8px' } },
          h('div', { class: 'tabs', style: { padding: '2px', display: 'inline-flex', gap: '4px' } }, btnReq, btnResp),
          h('div', { style: { display: 'flex', gap: '6px' } }, copyCurlBtn)
        ),
        reqPre,
        respPre
      );
    }).catch(() => {});

    return h('div', { class: 'detail' },
      h('div', { class: 'detail-meta' }, meta.map(([k, v]) => h('div', null, h('span', { class: 'k' }, k), h('span', { class: 'v', title: v }, v || '-')))),
      e.error_message ? h('div', { class: 'note warn', style: { marginBottom: '10px' } }, icon('alert'), h('b', null, 'Error: '), e.error_message) : null,
      h('pre', { class: 'detail-msg' }, highlight(e.message || JSON.stringify(e, null, 2), terms)),
      payloadContainer,
      h('div', { class: 'detail-actions' },
        action('copy', 'Copy message', () => copy(e.message || '')),
        action('copy', 'Copy JSON', () => copy(JSON.stringify(e, null, 2))),
        e.api_format ? action('filter', 'Filter ' + e.api_format, () => patch({ api_format: e.api_format })) : null,
        e.api_key_name || e.api_key ? action('key', 'Filter key', () => patch(e.api_key_id ? { key_id: e.api_key_id, key: '' } : { key: e.api_key_name || e.api_key, key_id: '' })) : null,
        e.model ? action('box', 'Filter model', () => patch({ model: e.model })) : null,
        e.provider_id ? action('server', 'Filter provider', () => patch({ provider: e.provider_id })) : null,
        e.status_code ? action('shield', `Filter status ${e.status_code}`, () => patch({ status: `${e.status_code}` })) : null,
        e.client_ip ? action('search', 'Filter IP', () => patch({ q: `ip:${e.client_ip}` })) : null,
        action('crosshair', 'Surrounding requests', () => patch({
          key: '', key_id: '', model: '', provider: '', ip: '', status: '', q: '', live: '', date: '',
          range: 'custom', from: toLocalInput(ms - 60e3), to: toLocalInput(ms + 60e3),
        }))));
  }

  function renderStatus(loading) {
    const liveText = liveState === 'open' ? 'Live: streaming' : '';
    status.replaceChildren(...[
      h('span', null, loading ? 'Loading...' : `${fmtNum(entries.length)} requests, newest first`),
      h('span', null, `${availableProviders.length} providers`),
      p.live && liveText ? h('span', { class: 'warn' }, icon('activity'), liveText) : null,
      h('span', { class: 'spacer' }),
      cursor && !loading ? h('button', { class: 'btn btn-sm', type: 'button', disabled: loadingMore, onclick: loadMore }, loadingMore ? 'Loading...' : 'Load older') : null,
    ].filter(Boolean));
  }

  loadCatalogs();

  return {
    update(params) {
      const prev = keyOf(p);
      p = params;
      syncControls();
      const changed = keyOf(p) !== prev || !result;
      if (!p.live) stopLive();
      if (changed) {
        stopLive();
        const loading = reload();
        if (p.live) loading.then(startLive);
      } else if (p.live) {
        startLive();
      }
    },
    refresh: () => {
      loadCatalogs();
      reload().then(() => { if (p.live) { stopLive(); startLive(); } });
    },
    destroy() {
      stopLive();
      chart?.destroy();
    },
  };
}

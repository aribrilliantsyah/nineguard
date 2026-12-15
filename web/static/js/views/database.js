// Database (administrators): storage overview, Period Backups and Retention Prunes.
import { api } from '../api.js';
import { h, icon, fmtNum, fmtBytes, fmtDateTime, toast, confirmDialog, emptyState, localDate } from '../ui.js';
import { store } from '../state.js';

const PRUNE_TIMEOUT = 10 * 60 * 1000; // VACUUM rewrites the whole file

const tsMs = (s) => (s ? Date.parse(s.replace(' ', 'T') + 'Z') : 0);
const when = (s) => (s ? fmtDateTime(tsMs(s)) : '—');

export function mount(root) {
  let alive = true;
  const body = h('div');
  const refreshBtn = h('button', { class: 'btn', type: 'button', onclick: () => load() }, icon('refresh'), 'Refresh');
  root.append(h('div', { class: 'page' },
    h('div', { class: 'page-head' },
      h('div', null, h('h1', null, 'Database'), h('p', null, 'Back up by period and clean up Traffic Explorer and Log Explorer history')),
      h('div', { class: 'page-actions' }, refreshBtn)),
    body));

  // Shimmer placeholders shaped like the four cards while stats load.
  const skeleton = () => [
    h('div', { class: 'grid grid-2e' }, [1, 2].map(() => h('div', { class: 'card skel', style: { height: '170px' } }))),
    h('div', { class: 'grid grid-2e mt' }, [1, 2].map(() => h('div', { class: 'card skel', style: { height: '300px' } }))),
  ];

  const card = (title, sub, ...content) => h('div', { class: 'card' },
    h('div', { class: 'card-head' }, h('div', null, h('h2', null, title), sub ? h('p', { class: 'card-sub' }, sub) : null)), ...content);
  const kv = (items) => h('dl', { class: 'kv' }, items.map(([k, v]) => [h('dt', null, k), h('dd', null, v)]).flat());

  // initial=true shows the shimmer; a refresh keeps the current cards and only marks the button busy.
  async function load(initial = false) {
    if (store.authEnabled && store.role !== 'admin') {
      body.replaceChildren(emptyState('lock', 'Access Denied', 'Only administrators can manage the database.'));
      return;
    }
    if (initial || !body.childElementCount) body.replaceChildren(...skeleton());
    refreshBtn.disabled = true;
    let d;
    try {
      d = await api.get('/database/stats');
    } catch (e) {
      if (alive) body.replaceChildren(emptyState('alert', 'Could not load database stats', e.message));
      return;
    } finally {
      refreshBtn.disabled = false;
    }
    if (alive) render(d);
  }

  function render(d) {
    const s = d.stats;
    body.replaceChildren(
      h('div', { class: 'grid grid-2e' },
        card('Storage', 'Current size of the SQLite file', kv([
          ['Database size', fmtBytes(s.size_bytes)],
          ['Reclaimable', fmtBytes(s.reclaimable_bytes)],
          ...(s.disk_total_bytes ? [['Disk free', `${fmtBytes(s.disk_free_bytes)} of ${fmtBytes(s.disk_total_bytes)} (${Math.round((s.disk_free_bytes / s.disk_total_bytes) * 100)}%)`]] : []),
          ['Recorded payloads', `${fmtNum(s.payloads)} · ${fmtBytes(s.payload_bytes)}`],
          ['Traffic rows', fmtNum(s.traffic.rows)],
          ['System log rows', fmtNum(s.system_logs.rows)],
        ])),
        card('History', 'Raw rows and summarized history', kv([
          ['Traffic detail', s.traffic.rows ? `${when(s.traffic.oldest)} – ${when(s.traffic.newest)}` : 'none'],
          ['Summarized traffic', s.rollup.rows ? `${s.rollup.oldest_day} – ${s.rollup.newest_day} · ${fmtNum(s.rollup.requests)} requests` : 'none'],
          ['Logs', s.system_logs.rows ? `${when(s.system_logs.oldest)} – ${when(s.system_logs.newest)}` : 'none'],
        ]),
        h('p', { class: 'note' }, icon('info'), 'Reports, usage summaries, key totals and lifetime quotas add summarized traffic to the raw rows, so cleaning up traffic keeps their numbers.'))),
      h('div', { class: 'grid grid-2e mt' }, backupCard(), cleanupCard(d)));
  }

  function backupCard() {
    const today = localDate();
    const scope = h('select', { class: 'select wide', 'aria-label': 'Backup period' },
      h('option', { value: 'month' }, 'Month'), h('option', { value: 'year' }, 'Year'), h('option', { value: 'range' }, 'Date range'));
    const month = h('input', { class: 'input', type: 'month', value: today.slice(0, 7), 'aria-label': 'Month' });
    const year = h('input', { class: 'input', type: 'number', min: '2000', max: '9999', step: '1', value: today.slice(0, 4), 'aria-label': 'Year' });
    const from = h('input', { class: 'input', type: 'date', value: today.slice(0, 8) + '01', 'aria-label': 'From' });
    const to = h('input', { class: 'input', type: 'date', value: today, 'aria-label': 'To' });
    const fields = {
      month: h('label', { class: 'field' }, h('span', null, 'Month'), month),
      year: h('label', { class: 'field' }, h('span', null, 'Year'), year),
      range: h('div', { class: 'grid grid-2' },
        h('label', { class: 'field' }, h('span', null, 'From'), from),
        h('label', { class: 'field' }, h('span', null, 'To (inclusive)'), to)),
    };
    const sync = () => { for (const [k, el] of Object.entries(fields)) el.hidden = k !== scope.value; };
    scope.addEventListener('change', sync);
    sync();

    const btn = h('button', { class: 'btn btn-primary', type: 'button' }, icon('download'), 'Download backup');
    btn.addEventListener('click', async () => {
      btn.disabled = true;
      btn.replaceChildren(icon('clock'), 'Preparing backup…');
      try {
        await api.download('/database/backup', { scope: scope.value, month: month.value, year: year.value, from: from.value, to: to.value });
        toast('Backup downloaded');
      } catch (e) {
        toast(e.message, 'error');
      } finally {
        btn.disabled = false;
        btn.replaceChildren(icon('download'), 'Download backup');
      }
    });
    return card('Backup', 'SQLite file with all settings, keys and providers, plus traffic and logs of the chosen period',
      h('div', { class: 'field' }, h('span', null, 'Period'), scope), fields.month, fields.year, fields.range,
      h('p', { class: 'note' }, icon('info'), 'Periods use your timezone. Login sessions are left out. Provider secrets stay encrypted, so restoring needs the same data/.master.key.'),
      h('div', { class: 'page-actions mt' }, btn));
  }

  function cleanupCard(d) {
    const s = d.stats;
    const trafficKeep = Date.parse(d.traffic_keep_from);
    const logsKeep = Date.parse(d.logs_keep_from);


    const run = async ({ title, message, confirmText, payload }) => {
      await confirmDialog({
        title, body: message, confirmText, danger: true,
        onConfirm: async () => {
          try {
            const r = await api.post('/database/prune', payload, { timeout: PRUNE_TIMEOUT });
            const n = r.traffic_deleted + r.logs_deleted + r.payloads_deleted;
            const summarized = r.summarized_days ? ` · ${fmtNum(r.summarized_days)} days summarized` : '';
            if (r.compacted) toast(`Deleted ${fmtNum(n)} rows${summarized} · ${fmtBytes(r.size_before)} → ${fmtBytes(r.size_after)}`);
            else toast(`Deleted ${fmtNum(n)} rows${summarized}. File not shrunk: ${r.compact_skipped || 'unknown reason'}`, n ? 'ok' : 'error');
            load();
          } catch (e) {
            toast(e.message, 'error');
            throw e;
          }
        },
      });
    };

    const trafficMsg = `Summarizes, then deletes, Traffic Explorer rows and recorded payloads before ${fmtDateTime(trafficKeep)}. `
      + 'Usage Reports, usage summaries, cost, key totals and lifetime quotas keep their numbers; per-request detail of those rows (Traffic Explorer, payloads, latency, plugins) is gone.';

    // VACUUM needs about twice the live data free; without that, delete only.
    const live = s.size_bytes - s.reclaimable_bytes;
    const lowDisk = s.disk_total_bytes && s.disk_free_bytes < 2 * live;
    return card('Clean up', 'Delete old history, then compact the file when the disk has room',
      lowDisk
        ? h('p', { class: 'note' }, icon('alert'), `Low disk: ${fmtBytes(s.disk_free_bytes)} free. Clean up deletes rows right away without a backup; the file shrinks once there is room (about ${fmtBytes(2 * live)}), until then new rows reuse the space.`)
        : h('p', { class: 'note' }, icon('alert'), 'Download a backup first if you need the old rows: deleted rows cannot be restored from the dashboard.'),
      s.payloads
        ? h('p', { class: 'note' }, icon('info'), `Recorded payloads use ${fmtBytes(s.payload_bytes)}. They are only for inspection and replay, never for reports.`)
        : null,
      kv([
        ['Traffic kept from', fmtDateTime(trafficKeep)],
        ['Logs kept from', fmtDateTime(logsKeep)],
      ]),
      h('div', { class: 'page-actions mt' },
        h('button', {
          class: 'btn btn-danger', type: 'button', disabled: !s.payloads,
          onclick: () => run({ title: 'Clear all recorded payloads?', message: `Deletes ${fmtNum(s.payloads)} recorded request/response bodies (${fmtBytes(s.payload_bytes)}). Traffic rows and reports are kept.`, confirmText: 'Clear payloads', payload: { target: 'payloads' } }),
        }, icon('trash'), 'Payloads: clear all'),
        h('button', {
          class: 'btn btn-danger', type: 'button', disabled: !s.traffic.rows,
          onclick: () => run({ title: 'Clean up Traffic Explorer?', message: trafficMsg, confirmText: 'Summarize & delete', payload: { target: 'traffic' } }),
        }, icon('trash'), 'Traffic: keep last month'),
        h('button', {
          class: 'btn btn-danger', type: 'button', disabled: !s.system_logs.rows,
          onclick: () => run({ title: 'Clean up Log Explorer?', message: `Deletes system and audit logs before ${fmtDateTime(logsKeep)}.`, confirmText: 'Keep last month', payload: { target: 'logs' } }),
        }, icon('trash'), 'Logs: keep last month'),
        h('button', {
          class: 'btn btn-danger', type: 'button', disabled: !s.system_logs.rows,
          onclick: () => run({ title: 'Clear all Log Explorer entries?', message: `Deletes all ${fmtNum(s.system_logs.rows)} system and audit log rows.`, confirmText: 'Clear all logs', payload: { target: 'logs', all: true } }),
        }, icon('trash'), 'Logs: clear all')));
  }

  load();
  return { destroy() { alive = false; } };
}

# Usage Reports Breakdown Tidy-up

- Date: 2026-12-02
- Status: Superseded by upstream f359239 (align usage report rows as table columns); the fork took upstream's design in the v1.6.1 upstream merge
- Scope: web dashboard only (`Usage Reports` → per Client API Key and per AI Model breakdowns); no API, schema or enforcement changes.

## Problem

The breakdown list (one card per key or model, with Total Tokens, Est. Cost, Requests, Avg Latency, System Share, View Logs) is hard to scan:

1. **Columns do not line up.** Header and each card are separate flex rows with `justify-content: space-between`; the header's entity cell has `flex: 1; min-width: 200px` but the card's entity cell has neither, so every card's metric block starts where its key name and masked key end.
2. **The tokens cell overflows.** `↓ 378.4M · 8246.1Mc / ↑ 50.6M` is squeezed into 145px and wraps into three lines, splitting arrows from numbers.
3. **`fmtCompact` has no billions**: 8,246,100,000 renders as `8246.1M`.
4. **The ratio bar misleads.** It splits prompt vs completion, and prompt includes cache; a key whose input is 88% cache shows a nearly all-blue "input" bar.
5. **Inconsistent numbers and symbols.** Totals use thousands separators, the OK count does not (`✓ 48757`); the header says `✕ Blk`, rows show `× 2`.
6. **Repeated, cryptic labels in every row**: `est. list`, `reqs`, `avg lat`, `Share`, the `c` cache suffix.
7. **Text too small**: 9.5–11px muted text (header sub-labels 9.5px).
8. **Not keyboard accessible.** The expandable row is a `div` with `onclick`; no focus, no `aria-expanded`.
9. **The `key` icon inside the name badge reads like ♂** at that size.
10. Keys and models rows are near-identical copies (~100 lines each, 127 inline `style` objects in `reports.js`); token colors are hardcoded hex.

## Decisions

- **One grid for header and rows.** `.report-grid` with `grid-template-columns: minmax(200px, 1fr) 170px 120px 110px 72px 100px 96px` (entity, tokens, cost, requests, latency, share, action), `column-gap: 12px`, used by the header and every card header row: 940px of content. Numeric cells right-aligned, `font-variant-numeric: tabular-nums`.
- **Fit by container, not viewport.** The list wrapper is `container-type: inline-size`; below 978px of its own width the rows stack (940px grid + 36px row padding + 2px card border) (see below). Measured content width: viewport − 334px with the 236px sidebar (1440 → 1106, 1280 → 946, 1024 → 690, so it stacks there), viewport − 68px below 860px where the sidebar hides.
- **Tokens cell**, three lines, no wrapping (`white-space: nowrap`):
  1. total, `fmtNum`, bold;
  2. `fresh · cache · out` in `fmtCompact`, colored fresh/cache/out, tooltip with full numbers (cache split into read and write);
  3. a three-segment bar fresh / cache / out (segments < 1% are drawn at 2px so they stay visible; 0 draws nothing).
- **Split rule:** `cache = cache_read + cache_write`, `fresh = max(0, prompt − cache)`, `out = completion`.
- **`fmtCompact`** gains `B` (≥ 1e9) and `T` (≥ 1e12), one decimal, trailing `.0` dropped (`8246100000` → `8.2B`). It is shared, so every view benefits.
- **Labels live only in the header.** Header: `Client API Key` / `AI Model`, `Tokens` (sub: `Fresh · Cache · Out`), `Est. Cost` (sub: `list price`), `Requests` (sub: `OK · Blocked`), `Avg Latency`, `Share`, empty action header. Rows carry values only: cost value (`≥` kept for unpriced), `49,742` with `✓ 48,757 · ✕ 2` beneath (`✕` part only when > 0, both `fmtNum`), latency value, share bar + percent.
- **Share bar** width is the true percentage (no 3% minimum); percent text shows one decimal.
- **Type scale:** nothing in the table under 11px; values 13–14px; header 11px uppercase, sub-labels 11px normal case.
- **Token colors** become tokens on `:root` and `[data-theme="dark"]`: `--tok-fresh`, `--tok-cache`, `--tok-out` (light `#2563eb`, `var(--muted)`, `#16a34a`; dark `#60a5fa`, `var(--muted)`, `#34d399`); `.tok-in`, `.tok-out`, `.tok-dot-*`, `.token-ratio-*` use them.
- **Accessibility:** the entity cell is a `<button class="breakdown-toggle" aria-expanded aria-controls>` (chevron + name + masked key); the detail panel has the matching `id`. Clicking elsewhere on the row still toggles for the mouse; `View Logs` stops propagation as today. `renderContent()` rebuilds the list, so after a toggle focus returns to the toggle with the same `data-toggle-id` (pattern of `toggleKey()` in `views/quotas.js`).
- **Name badge** loses the `key` icon; the name is bold text, the masked key is muted `code`, `unlinked` badge unchanged.
- **One row renderer** for keys and models: `renderBreakdownRow(item, { kind, id, name, sub, onLogs })`; inline styles in the breakdown move to classes in `main.css`.
- **Below 978px of container width** the grid becomes two columns: entity spans the full width, metrics flow in pairs with their header label shown inline (`data-label` + `::before`), action full width. The list header is hidden as today.
- Expanded sub-tables (models per key, keys per model) keep their layout; only number formatting (`fmtNum` everywhere) and the token colors change.

## Out of scope

Other pages (Endpoints & Keys, Plugins, Dashboard, Models) get their own audit with screenshots and a separate spec. No change to the summary cards, chart, filters or API.

## Verification

`node --check` on edited files, `node --test web/jstest/*.mjs`, `CGO_ENABLED=0 go build -tags server ./...`, then rebuild + restart and check Usage Reports grouped by key and by model at 1440px, 1024px and 390px in light and dark: columns aligned across rows with names of different lengths, a key with ≥ 1B cache tokens, a row with 0 tokens, keyboard Tab/Enter/Space expands a row and the screen reader state changes.

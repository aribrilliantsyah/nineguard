# Usage Reports Breakdown Tidy-up Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The per-key and per-model breakdown in Usage Reports shows aligned columns, readable token splits and accessible expand rows.

**Architecture:** Pure formatting helpers (`fmtCompact`, token split, segment widths) get unit tests; one shared row renderer in `reports.js` renders both breakdowns on a CSS grid shared with the header.

**Tech Stack:** Vanilla JS ES modules, CSS (`web/static/styles/main.css`), `node --test`.

**Spec:** `docs/superpowers/specs/2026-12-02-usage-reports-tidy-design.md`

## Global Constraints

- Branch `feat/ui-usage-reports-tidy`; one squashed commit to `main`, scope `ui`.
- Web only: no Go, API or schema change.
- Grid: `grid-template-columns: minmax(200px, 1fr) 170px 120px 110px 72px 100px 96px`, `column-gap: 12px`; stack via `@container (max-width: 940px)` on the list wrapper (`container-type: inline-size`), not a viewport media query.
- No table text under 11px. Token colors only via `--tok-fresh`, `--tok-cache`, `--tok-out`.
- Lucide sprite icons only, no emoji. Keep CRLF; minimal diffs outside the breakdown.
- Gates: `node --check` on edited JS, `node --test web/jstest/*.mjs`, `CGO_ENABLED=0 go build -tags server ./...`; rebuild and restart before the browser check.

## Review Focus

1. Item with `prompt_tokens` < `cache_read + cache_write` (bad upstream usage) → fresh clamps to 0, bar still sums to 100% — test in Task 1.
2. Item with all token fields 0 or missing → no bar, `0` total, no `NaN` — test in Task 1.
3. Very long key or model name → truncates with ellipsis inside its cell, never pushes other columns — checked in Task 2 browser step with a 60-character name.
4. `fmtCompact` callers elsewhere (dashboard, portal, traffic) with values ≥ 1e9 now show `B` — Task 1 test covers the boundary values.
5. Keyboard: Enter/Space on the toggle expands once (no double toggle from the row click handler) and focus stays on that toggle after the re-render — checked in Task 2.

---

### Task 1: Formatting helpers

**Files:**
- Modify: `web/static/js/ui.js:147` (`fmtCompact`)
- Create: `web/static/js/reporthelpers.js`
- Test: `web/jstest/reporthelpers.test.mjs`

**Interfaces:**
- Produces:
  `fmtCompact(n)` → `'999'`, `'1.5k'`, `'12k'`, `'1.5M'`, `'8.2B'`, `'1.2T'` (k rule unchanged).
  `export function tokenSplit(item)` → `{ fresh, cache, cacheRead, cacheWrite, out, total }` from `prompt_tokens`, `cache_read_tokens`, `cache_write_tokens`, `completion_tokens` (or `comp_tokens`), `total_tokens`; missing fields are 0.
  `export function segmentWidths(split)` → `{ fresh, cache, out }` percentages of `fresh + cache + out` summing to 100, or `null` when that sum is 0.

- [ ] **Step 1: Write failing tests**
  - `fmtCompact`: `999`→`'999'`, `1500`→`'1.5k'`, `999999`→`'1000k'` (existing rule, unchanged), `1_500_000`→`'1.5M'`, `8_246_100_000`→`'8.2B'`, `1_000_000_000`→`'1B'`, `1_234_000_000_000`→`'1.2T'`.
  - `tokenSplit({prompt_tokens:8624.5e6, cache_read_tokens:8246.1e6, cache_write_tokens:0, completion_tokens:50.6e6})` → `fresh 378.4e6`, `cache 8246.1e6`, `out 50.6e6`.
  - `tokenSplit({prompt_tokens:100, cache_read_tokens:150, completion_tokens:10})` → `fresh 0`, `cache 150`.
  - `tokenSplit({})` → all 0; `segmentWidths(tokenSplit({}))` → `null`.
  - `segmentWidths({fresh:1, cache:2, out:1})` → `{fresh:25, cache:50, out:25}`.
- [ ] **Step 2: Run** `node --test web/jstest/*.mjs` → FAIL (module missing, `8246.1M`).
- [ ] **Step 3: Implement** the three functions in the named files.
- [ ] **Step 4: Run** `node --test web/jstest/*.mjs` → PASS.
- [ ] **Step 5: Commit** `feat(ui): billions in compact numbers and token split helpers`.

### Task 2: Shared breakdown row on a container-sized grid

**Files:**
- Modify: `web/static/styles/main.css:1579-1718` (token colors, `.report-list-header`, `.breakdown-metrics`, 960px block) and `:2057-2066` (mobile breakdown rules)
- Modify: `web/static/js/views/reports.js` (`renderListHeader` :622, `renderKeysBreakdown` :649, `renderModelsBreakdown` :843, `renderRatioBar` :442, `renderContent` :1061; import `tokenSplit`, `segmentWidths`)

**Interfaces:**
- Consumes: Task 1 helpers.
- CSS classes: `.report-list` (wrapper, `container-type: inline-size`), `.report-grid` (header and row), `.rg-entity`, `.rg-num` (right-aligned, tabular), `.rg-sub` (11px muted line), `.rg-share`, `.rg-action`, `.breakdown-toggle` (button reset, focus ring via the existing `:focus-visible` style), `.tok-bar` with `.tok-bar-fresh|cache|out`, `.tok-fresh|cache|out`; vars `--tok-fresh|cache|out`. Under `@container (max-width: 940px)` cells show `data-label` via `.rg-num::before { content: attr(data-label) }`. Delete the replaced `.report-list-header .col-*` and `.breakdown-metrics .metric-col-*` rules.
- Produces (internal to `reports.js`):
  `renderBreakdownRow(item, { kind: 'keys'|'models', id, name, sub, badges, expanded, onToggle, onLogs, detail })` → card element; `renderTokenCell(item)`; `renderTokenBar(split)` replacing `renderRatioBar` in both breakdown rows and the expanded sub-tables.

- [ ] **Step 1:** Add the CSS. Replace the two duplicated header-row blocks with `renderBreakdownRow`; header copy and row content exactly as in the spec's Decisions; `fmtNum` for OK/blocked counts; share bar width = `token_share`; no `key` icon; `button.breakdown-toggle` with `aria-expanded`, `aria-controls` = detail panel id (`bd-${kind}-${index}`) and `data-toggle-id` = the card id; row click toggles only when the event target is not inside the toggle or a button. After `renderContent()` re-renders on a toggle, focus the toggle with the same `data-toggle-id` when focus was inside the list (pattern of `toggleKey()` in `views/quotas.js:166`).
- [ ] **Step 2: Verify** `node --check web/static/js/views/reports.js web/static/js/reporthelpers.js web/static/js/ui.js` and `node --test web/jstest/*.mjs` → PASS.
- [ ] **Step 3: Verify in browser** after `CGO_ENABLED=0 go build -tags server ./...` + restart: Usage Reports by key and by model at 1440 / 1024 / 390px, light and dark. Expect: values of different-length names line up; `8.2B` shown for cache; Tab reaches each toggle, Enter and Space expand exactly once; a temporary 60-character key name ellipsizes without shifting columns.
- [ ] **Step 4: Commit** `feat(ui): aligned, accessible usage report breakdown`.

### Task 3: Docs

- [ ] **Step 1:** Spec Status → `Implemented`; add a line to `docs/FUTURE_PLANNED_FEATURES.md` for the follow-up audit of Endpoints & Keys, Plugins, Dashboard and Models.
- [ ] **Step 2:** Run all gates → PASS; squash before merge.

# Traffic Rollup & Payload Retention Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When traffic is deleted, summarize the deleted rows into `traffic_rollup` (day × key × model × provider) in the same transaction, have reports, lifetime quotas and totals add that summary to the remaining raw rows, and make payloads cheap to keep and easy to clear.

**Architecture:** `internal/rollup` owns the table and `DeleteTraffic`, the only path that deletes traffic. `internal/maintenance.PruneTraffic` calls it. History readers in `traffic`, `keys` and `models` add a `traffic_rollup` aggregate to their raw aggregate. Nothing is scheduled; detail stays until the operator cleans up.

**Tech Stack:** Go 1.27, modernc SQLite (one connection), vanilla JS dashboard.

**Spec:** `docs/superpowers/specs/2026-12-08-traffic-rollup-design.md` (ADR 0016)

## Global Constraints

- SQLite has one open connection: never start a query while `rows` is open; inside a transaction use only `tx`.
- Migrations idempotent in `internal/db/db.go` `migrate()`.
- Summary and delete of a batch commit in one transaction; batches of 20 000 rows; WAL checkpoint after each.
- Day buckets in setting `rollup_timezone`, default `Asia/Jakarta`; `day_start` stored as UTC `YYYY-MM-DD HH:MM:SS`.
- `cost_usd` in the summary is NULL while every summarized row was NULL (ADR 0012), never 0.
- Model ids grouped as `COALESCE(NULLIF(model_id,''), model)`, NOCASE (ADR 0008); unlinked keys keep `api_key_name` (ADR 0003).
- `payload_retention_hours` in [1, 168], default 24; new installs `record_payloads = errors_only`.
- Admin-only routes via `requireAdmin`, audited. No change to access checks or quota enforcement beyond the `total` sum.

## Review Focus

- Two deletes of rows from the same day/key/model: counters add up, `cost_usd` stays NULL only if both parts were NULL.
- Report for `all` returns identical totals, per-key and per-model numbers before and after a prune.
- A request at `2026-11-30 18:00:00` UTC is summarized into day `2026-12-01` (Asia/Jakarta).
- Deleted key: summarized rows stay visible as an unlinked key with its historical name.
- Prune fails midway (e.g. disk full): already-committed batches are both summarized and deleted; the rest untouched.

---

### Task 1: Schema, settings, summarizing delete

**Files:**
- Modify: `internal/db/db.go` (`migrate()`)
- Create: `internal/rollup/rollup.go`, `internal/rollup/rollup_test.go`
- Modify: `internal/maintenance/maintenance.go` (`PruneTraffic` uses `rollup.DeleteTraffic`)

**Interfaces:**
- Produces:
  - table `traffic_rollup` per spec §3, PK `(day, api_key_id, api_key_name, model_id, provider_id)`, indexes `(day_start)`, `(api_key_id, model_id)`; settings `rollup_timezone='Asia/Jakarta'`, `payload_retention_hours='24'`; fresh `record_payloads='errors_only'`
  - `func Location(d *db.DB) *time.Location`
  - `type DeleteResult struct { TrafficDeleted, PayloadsDeleted, SummarizedDays int64 }`
  - `func DeleteTraffic(d *db.DB, before time.Time) (DeleteResult, error)` — summarize + delete rows with `timestamp < before`, batched

- [ ] **Step 1: Write failing tests** in `internal/rollup/rollup_test.go`:
  - `TestDeleteTrafficSummarizes`: k1/`p/a` rows before the cutoff: status 200 cost 0.1, status 200 cost NULL, status 500 cost NULL, status 403 cost NULL; one more row after the cutoff. After `DeleteTraffic`: one summary row with requests 4, ok 2, error 1, blocked 1, cost 0.1, unpriced 1 (cost NULL and status < 400); payloads of deleted rows gone; the later row and its payload kept.
  - `TestDeleteTrafficMergesSameDay`: two deletes of rows on the same day → counters summed; cost NULL + NULL stays NULL, NULL + 0.2 = 0.2.
  - `TestDayBucketUsesRollupTimezone`: `2026-11-30 18:00:00` UTC → day `2026-12-01`, `day_start` `2026-11-30 17:00:00`.
  - `TestDeleteTrafficManyBatches`: 45 001 rows → all summarized, totals equal the raw sums.
  - `TestRollupMigrationIdempotent`: `InitDB` twice; table and settings present; existing `record_payloads='all'` preserved.
- [ ] **Step 2:** `CGO_ENABLED=0 go test -tags server ./internal/rollup` → FAIL.
- [ ] **Step 3:** Implement. Per batch: fill temp table `rollup_batch(id INTEGER PRIMARY KEY)` with `SELECT id FROM traffic_logs WHERE timestamp < ? ORDER BY timestamp LIMIT 20000`. Build temp table `rollup_days(day TEXT, start TEXT, end TEXT)` in Go for every local day between the batch's MIN and MAX timestamp (computed with `time.Date` in `rollup_timezone`, so DST-safe). Upsert the summary from `traffic_logs JOIN rollup_batch JOIN rollup_days ON timestamp >= start AND timestamp < end GROUP BY day, key, model, provider`. Delete payloads, traffic, temp rows; commit; checkpoint.
- [ ] **Step 4:** Same command → PASS; `CGO_ENABLED=0 go test -tags server ./internal/maintenance` → PASS.
- [ ] **Step 5:** Commit `feat(rollup): summarize traffic before deleting it`.

### Task 2: History readers

**Files:**
- Modify: `internal/traffic/traffic.go` (`GetUsageReports` totals, cross, keys, models; `lastActiveBy`), `internal/traffic/quota.go` (`GetQuotaUsage` for `total`), `internal/traffic/modelquota.go` (`GetModelQuotaUsage`, `GetModelUsageSince` for `total`), `internal/keys/keys.go` (`keyStatsFrom`), `internal/models/models.go` (list totals)
- Test: `internal/traffic/rollup_reader_test.go`, `internal/keys/rollup_totals_test.go`

**Interfaces:**
- Consumes: `traffic_rollup`, `rollup.DeleteTraffic` (tests only).

Rule: rollup rows are in a period when `day_start >= From` and `day_start < To` (unbounded sides ignored). Key grouping uses the same `'id:'||k.id` / `'name:'||api_key_name` expression against `traffic_rollup r LEFT JOIN api_keys k ON k.id = r.api_key_id`. Merge raw and rollup by group in Go (maps already exist), summing counters and weighting average latency by `duration_ms_sum`.

- [ ] **Step 1: Write failing tests:**
  - `TestReportSameBeforeAndAfterPrune`: seed raw traffic for two keys and three models across 60 days; capture `GetUsageReports("all")`, `("30d")`, `("last_month")`; `DeleteTraffic(now-20d)`; reports equal (totals, cost, per key, per model, requests by status).
  - `TestTotalQuotaSurvivesPrune`: `total` key quota and model quota usage unchanged after prune; `daily` unaffected.
  - `TestDeletedKeyStaysUnlinkedInRollup`.
  - `TestKeyAndModelListTotalsIncludeRollup` (keys, models).
- [ ] **Step 2:** `CGO_ENABLED=0 go test -tags server ./internal/traffic ./internal/keys ./internal/models -run 'Prune|Rollup|Unlinked'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS; `CGO_ENABLED=0 go test -tags server ./internal/traffic ./internal/keys ./internal/models ./internal/handler` → PASS.
- [ ] **Step 5:** Commit `feat(traffic): reports, totals and lifetime quotas include summarized traffic`.

### Task 3: Payload retention and API

**Files:**
- Modify: `internal/traffic/payloads.go` (`GetPayloadRetentionHours() int`, `SetPayloadRetentionHours(int) error`), `internal/handler/handler.go` (traffic settings), `internal/handler/maintenance.go` (stats `payload_bytes`, `rollup_rows`, `rollup_oldest_day`; prune `target: payloads`; traffic result `summarized_days`), `internal/maintenance/maintenance.go` (`PrunePayloads() (PruneResult, error)`), `cmd/nineguard/main.go` (hourly purge with the setting)
- Test: `internal/handler/maintenance_test.go`, `internal/traffic/payloads_test.go`

- [ ] **Step 1: Write failing tests:** `TestPayloadRetentionBounds` (0, 169 rejected; default 24); `TestPrunePayloadsKeepsTraffic`; `TestPruneTrafficReportsSummarizedDays`.
- [ ] **Step 2:** `CGO_ENABLED=0 go test -tags server ./internal/handler ./internal/traffic -run 'Payload|Prune'` → FAIL.
- [ ] **Step 3:** Implement and wire.
- [ ] **Step 4:** Same → PASS; `CGO_ENABLED=0 go build -tags server ./...`.
- [ ] **Step 5:** Commit `feat(db): payload retention and payload clear`.

### Task 4: Dashboard and docs

**Files:** `web/static/js/views/database.js`, `web/static/js/views/traffic.js`, `GLOSSARY.md`, `README.md`, `docs/ARCHITECTURE.md` (Indonesian), spec Status → Implemented, ADR 0016 → Accepted.

- [ ] **Step 1:** Database page: Storage shows Payloads size and "Summarized history: N days since <oldest>"; Clean up adds "Payloads: clear all"; the traffic confirm text says rows are summarized for reports and lifetime quotas, only per-request detail is lost; success toast shows summarized days.
- [ ] **Step 2:** Traffic settings dialog: "Keep payloads (hours)" 1–168.
- [ ] **Step 3:** Docs: GLOSSARY (Traffic Rollup, Payload Retention; Retention Prune updated), README row, ARCHITECTURE note.
- [ ] **Step 4:** `node --check` edited JS; `CGO_ENABLED=0 go test -tags server ./...`; `node --test web/jstest/*.mjs`; rebuild and run on a copy of a real DB: report for `all` identical before/after "Traffic: keep last month"; payload clear shrinks Storage.
- [ ] **Step 5:** Commit `feat(ui): payload controls and summarized history`.

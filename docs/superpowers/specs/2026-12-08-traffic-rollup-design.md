# Traffic Rollup & Payload Retention — Design Spec

- Date: 2026-12-08
- Status: Implemented
- Related: `docs/adr/0016-traffic-rollup-on-delete.md`, ADR 0003 (traffic linked by key id), ADR 0005/0010 (quota windows), ADR 0008 (resolved model id), ADR 0012 (stored Estimated Cost), `GLOSSARY.md` (Traffic Rollup, Payload Retention, Retention Prune, Period Backup)

## 1. Problem

A production instance reached 14 GB, 99% of it `traffic_payloads` (`record_payloads = all`, 512 KB cap per body, 7-day purge). The Database page could not clear payloads: "keep last month" never touches rows younger than a month. When the operator does delete old traffic, reports, lifetime quotas and key totals lose those requests, because every one of them reads `traffic_logs` directly.

## 2. Decisions (settled with the user)

| # | Question | Decision |
|---|---|---|
| 1 | When is traffic summarized | Only when traffic rows are deleted. Nothing is deleted or summarized on a schedule; detail stays until the operator cleans up. |
| 2 | What a report shows | Summary of the deleted rows + the raw rows that still exist. |
| 3 | Lifetime (`total`) quotas | Include the summary, so usage survives the delete. |
| 4 | Payloads | "Payloads: clear all" button, payload size on the Storage card, a retention setting (default 24 h), new installs default `record_payloads = errors_only`. |
| 5 | Summary granularity | One row per **day** × key × model × provider (see §3); day in `rollup_timezone`, default `Asia/Jakarta`. |

## 3. Data model

New table `traffic_rollup`:

| Column | Type | Meaning |
|---|---|---|
| `day` | TEXT `YYYY-MM-DD` | local day of the request in `rollup_timezone` |
| `day_start` | TEXT | that day's start as a UTC `YYYY-MM-DD HH:MM:SS` (period filters compare instants) |
| `api_key_id` | TEXT NOT NULL DEFAULT '' | key id; '' when the row had none |
| `api_key_name` | TEXT NOT NULL DEFAULT '' | historical key name (ADR 0003 unlinked grouping) |
| `api_key` | TEXT NOT NULL DEFAULT '' | masked key |
| `model_id` | TEXT NOT NULL COLLATE NOCASE | `COALESCE(NULLIF(model_id,''), model)` (ADR 0008) |
| `provider_id` | TEXT NOT NULL DEFAULT '' | |
| `requests`, `ok_requests`, `error_requests`, `blocked_requests` | INTEGER | all; status < 400; ≥ 400 and ≠ 403; = 403 |
| `prompt_tokens`, `completion_tokens`, `total_tokens`, `cache_read_tokens`, `cache_write_tokens`, `reasoning_tokens`, `tokens_saved` | INTEGER | sums over all rows (reports' existing semantics) |
| `duration_ms_sum` | INTEGER | weighted average latency |
| `cost_usd` | REAL NULL | `SUM(cost_usd)`; NULL while every summarized row was NULL (ADR 0012) |
| `unpriced_requests` | INTEGER | cost NULL and status < 400 |
| `last_active_at` | TEXT | MAX(timestamp), UTC |

Primary key `(day, api_key_id, api_key_name, model_id, provider_id)`. Setting `rollup_timezone` (IANA, default `Asia/Jakarta`).

Why daily, not monthly: a day bucket lets 7d / 30d / custom-range reports and Usage Reports' period filters use summarized history; monthly buckets would drop every partial month. Size stays small: ~365 days × keys × models per year (a 10-key, 20-model instance: ≤ 73k rows, a few MB).

A row is either raw or summarized, never both, so readers simply add the two.

## 4. Summarize-then-delete

Every delete of `traffic_logs` rows goes through `rollup.DeleteTraffic(db, before time.Time)`. Per batch of 20 000 rows, in one transaction:

1. Pick the batch ids into a temp table.
2. `INSERT INTO traffic_rollup … SELECT … FROM traffic_logs WHERE id IN batch GROUP BY day, key, model, provider ON CONFLICT DO UPDATE` adding counters, `cost_usd = CASE WHEN both NULL THEN NULL ELSE COALESCE(a,0)+COALESCE(b,0) END`, `last_active_at = MAX`.
3. Delete those ids' payloads, then the traffic rows.
4. Commit, checkpoint the WAL.

Because summary and delete share a transaction, a crash never double counts or loses a row. The existing space-aware compaction runs once after the last batch.

Callers:
- "Traffic: keep last month" on the Database page (existing cutoff, including the quota-window floor).
- Nothing else deletes traffic today; future deletes must use `DeleteTraffic`.

System logs are only deleted (no summary). Payloads are only deleted.

## 5. Readers

| Reader | Change |
|---|---|
| Usage Reports (`GetUsageReports`, CSV export) | Totals, per-key, per-model, key × model cross: raw rows in the period + rollup rows whose `day_start` is in the period. Average latency weighted by `duration_ms_sum`. Plugin breakdown raw only. |
| Key Quota / Model Quota `total` | raw sum + rollup sum for the key (and model). |
| Key Quota / Model Quota daily/weekly/monthly | Unchanged (raw). The prune cutoff never enters an active window (existing `QuotaRetentionFloor`). |
| Key list totals (`keyStatsFrom`), Models list totals, Last Active | raw + rollup sums / MAX(`last_active_at`). |
| Usage Summary per key (`/usage`, admin key usage panel) | Totals, tokens, cost, thinking, fallbacks, Active Days, daily series, per-model breakdown: raw + rollup (status-dependent sums use the stored `ok_*` columns). Sessions and Peak Hour need per-request timestamps: raw only. |
| Dashboard, Traffic Explorer, velocity, Re-price | Raw only (per-request detail). |

Key columns are part of the rollup primary key, so a NULL in raw traffic is stored as `char(0)` and readers map it back to NULL; raw and summarized history then group identically.

Viewer timezone ≠ `rollup_timezone`: rollup days are included by `day_start`; a report day boundary can shift summarized requests by up to the offset difference. Rolling windows (7d, 30d) that start mid-day include a summarized day only if its start is inside the window. Accepted and documented.

## 6. Payload retention

- Setting `payload_retention_hours` (1–168, default 24). The purge job uses it and runs hourly instead of every 12 h.
- New installs insert `record_payloads = errors_only`; existing values are untouched.
- Database page: Storage card shows payload bytes; Clean up card gains "Payloads: clear all" (batched delete + space-aware compaction). Payloads never touch reports.
- Traffic settings dialog gets the retention field.

## 7. API

| Method | Path | Change |
|---|---|---|
| GET | `/api/v1/database/stats` | adds `payload_bytes`, `rollup_rows`, `rollup_oldest_day` |
| POST | `/api/v1/database/prune` | `target: "traffic"` summarizes then deletes; result adds `summarized_days`; new `target: "payloads"` |
| GET/POST | `/api/v1/settings/traffic` | adds `payload_retention_hours` |

All admin-only (`requireAdmin`), audited.

## 8. Out of scope

- Automatic traffic deletion on a schedule or on disk pressure.
- Restoring raw rows from the summary; Period Backup stays the way to keep raw detail.
- Summarizing system logs or payloads.
- Changing quota enforcement (ADR 0005) beyond the `total` sum.

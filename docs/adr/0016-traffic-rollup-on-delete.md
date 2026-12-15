# 0016. Deleted traffic is summarized first, and readers add the summary

- Status: Accepted
- Date: 2026-12-08
- Related: [0003](0003-traffic-linked-by-key-id.md), [0005](0005-token-quotas-utc-windows.md), [0008](0008-resolved-model-id-in-traffic.md), [0012](0012-estimated-cost-stored-per-request.md)

## Context

Usage Reports, lifetime (`total`) quotas, key and model totals and Last Active all read `traffic_logs`. Operators must delete old traffic when the disk fills, and today that silently lowers those numbers.

Options considered:

1. Keep raw traffic forever; only prune payloads.
2. Summarize finished months on a schedule and delete them automatically.
3. Keep raw traffic until the operator deletes it; every delete first adds the deleted rows to a daily summary (`traffic_rollup`) in the same transaction. History readers add raw rows and summary rows.

## Decision

Option 3. Detail stays as long as the operator wants it; deleting never loses totals. Daily buckets (in `rollup_timezone`, default `Asia/Jakarta`) keep 7d / 30d / custom-range reports working after a delete.

## Consequences

- A row is either raw or summarized, never both, so readers add the two without double counting; summary and delete commit together.
- Per-request detail of deleted rows is gone: Traffic Explorer, payloads, latency percentiles, plugin breakdown, Sessions, Peak Hour and the Dashboard show raw rows only. Usage Reports, Usage Summaries (`/usage`, key usage panel), key and model totals, Last Active and lifetime quotas include the summary.
- Report day boundaries for summarized days follow `rollup_timezone`, not the viewer's timezone; a viewer in another zone may see summarized requests shifted by the offset difference.
- Re-price (ADR 0012) cannot change summarized cost.
- Any future code path that deletes traffic must go through the summarizing delete.

# 0017. Manual Quota Reset: a stored reset floor inside the running window

- Status: Accepted; Decisions 5 and 8 amended by [0018](0018-self-service-quota-resets.md)
- Date: 2026-12-02
- Amends: [0005](0005-token-quotas-utc-windows.md) (stateless windows), [0010](0010-quota-reset-schedule.md) (one schedule per key)

## Context

A key holder who runs out of a Key Quota or a Model Quota (e.g. 180M tokens weekly on one model) has to wait for the next reset. Admins want to give the allowance back early, per quota row, keep a count of how often that happened, and let key holders ask for it from the portal.

Usage is not a stored counter. It is summed from `traffic_logs` between the Quota Window start and now (ADR 0005), and the window comes from the Effective Reset Schedule plus Transitional Windows (ADR 0010). A reset therefore has to change *where counting starts*, not zero a counter.

Options considered:

1. **Floor inside the running window.** Usage for that quota row is counted from the reset instant until the window ends. The next reset date stays.
2. **New full window from the reset instant.** Moves the key's schedule, conflicts with one schedule per key (ADR 0010 Decision 1), and changes every other quota row of the key.
3. **Bonus allowance.** Adds tokens to the limit for this window instead of clearing usage. A different feature (top-up) with its own questions; not what was asked.
4. **Delete or rewrite traffic rows.** Destroys reports and cost history.

## Decision

1. **A Quota Reset sets a floor for one quota row inside its running Quota Window** (option 1). Usage for that row counts only traffic at or after the latest reset instant; window start and next reset are unchanged. Traffic logs, Usage Reports and Estimated Cost are untouched.
2. **Scope is one quota row**: the Key Quota (scope `key`) or one Model Quota (scope `model` + Model ID, compared case-insensitively, ADR 0008). "Reset all quotas of this key" writes one reset per active row.
3. **Every reset is an append-only row in `quota_resets`**, whatever triggered it. Its instant is the floor; no other stored state exists. The effective floor of a row is `max(window start, latest reset instant of that row)`, so a reset from an earlier window expires on its own and needs no cleanup job.
4. **Reset Count** is derived from `quota_resets`: resets of that row inside the current Quota Window, and all-time.
5. **Admins reset** (dashboard role `admin`). Operators may view resets and requests but not reset, approve or reject. Key holders cannot reset; they file a **Quota Reset Request** from the portal, authenticated by their API key.
6. **A request is allowed only for a row that is exhausted** (usage ≥ limit) and only one may be pending per key and row. Approval performs a Quota Reset at approval time and links it (`quota_resets.request_id`). Rejection may carry a reason. A pending request whose window has ended is **expired**: approval is refused, and it is closed when the next request for that row is filed. A direct reset of a row that has a pending request approves that request and links the reset to it.
7. **Requests of a deleted key** are hidden from the dashboard list and cannot be approved; their rows are kept.
8. **No undo, no cap, no auto-approve.** The confirmation shows current usage; the visible Reset Count is the brake.
9. **Soft Post-Facto Enforcement (ADR 0005) is unchanged.** A request in flight at the reset instant is logged when it completes and therefore counts after the floor.

## Consequences

- Usage queries for quotas gain one correlated lookup of the latest reset; it stays one SQL statement per check on the hot path.
- A row's usage can drop to zero mid-window and the key unblocks immediately; the next request is admitted.
- Changing a key's Quota Period or schedule keeps the floor while the reset instant lies inside the new window.
- Deleting a Model Quota row keeps its reset history; re-adding the same Model ID within the window picks the floor up again.
- Portal and `/v1/quota` show the Reset Count and the latest request's status for each row; the admin's name is never shown to key holders.

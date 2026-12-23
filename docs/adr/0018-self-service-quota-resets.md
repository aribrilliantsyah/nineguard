# 0018. Self-Service Quota Resets

- Status: Accepted
- Date: 2026-12-23
- Amends: [0017](0017-manual-quota-reset.md) Decision 5 ("key holders cannot reset") and Decision 8 ("no auto-approve")

## Context

Every Quota Reset Request waited for an admin, even the first one in a window. Admins want the ordinary case to need no one, and to decide only about repeated requests.

Options considered:

1. **An allowance per quota row.** Each Key Quota or Model Quota gets a small number of resets per Quota Window.
2. **An allowance per key.** One shared pool: an exhausted model could spend the reset another model needs.
3. **Raise the limits.** Gives every key the extra tokens up front, leaves no record of who needed them, and does nothing for the second exhaustion.

## Decision

1. A **Self-Service Reset** is a Quota Reset granted at once when a key holder files a Quota Reset Request and the row has allowance left. The holder still has to ask; nothing resets when a quota runs out.
2. The **Self-Service Reset Allowance** is counted per quota row per Quota Window (option 1) and renews with that row's window. A `total` period has one window, so its allowance is for the life of the key.
3. The default is 1, also for existing databases. There is one global value (`settings.quota_self_resets`) and an optional value per key (`api_keys.quota_self_resets`), both 0 to 100. `0` turns it off.
4. Only Self-Service Resets (`quota_resets.self_service = 1`) use up the allowance. Admin resets and approved requests do not.
5. The count, the approved request and the reset are written in one transaction. The newest reset id of the row is read before usage and compared inside it, so one exhaustion cannot spend two resets.
6. Each grant is audited as `key.quota.reset_self` with username `portal`.

## Consequences

- Usage per window can reach limit × (1 + allowance), plus what Soft Post-Facto Enforcement (ADR 0005) already lets through.
- On upgrade every existing key with a quota gets the default of 1. Setting the global value to 0 restores approval for every reset.
- Pending requests stay pending when the allowance is raised. Lowering it never undoes a reset.
- Key rotation, and removing and re-adding a Model Quota, keep the reset history and so do not renew the allowance.

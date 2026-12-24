# SDK Notice Placement

- Date: 2026-12-23
- Status: Implemented
- Amends: `2026-12-20-sdk-update-notice-design.md` (where the notice is shown; the check itself does not change)
- Scope: move the CLIProxyAPI SDK version and update notice out of the sidebar brand, and bump the SDK to v8.1.36.

## Problem

The sidebar brand currently has three lines: name, NineGuard version, and `SDK v8.1.32` with a "v8.1.36 available" badge. The upstream maintainer pointed out that the extra line pushes the text off balance against the logo. The version still has to be easy to find, and an update still has to be visible when an admin opens the dashboard.

## Decisions

1. **Brand goes back to two lines**: name and NineGuard version. Remove `#brand-sdk` from `index.html`, the `.brand-sdk*` rules from `main.css`, and the block in `app.js` that fills it.
2. **One fetch per page load.** `app.js` still calls `GET /api/v1/system/sdk` once, for admins only. It keeps the result in `store.sdk` and emits an `sdk` event. Views read `store.sdk` and re-render on that event. No new endpoint, and the server side is unchanged.
3. **About page.** For admins, the badge row in the hero card (next to the NineGuard version and license) gains:
   - `CLIProxyAPI SDK vX`;
   - when `update !== 'none'`, a second badge-styled link, `vY available`, that opens `latest_url` in a new tab. For a major update its title says it needs code changes, as now.
   
   Non-admins see nothing new, because the endpoint is admin-only.
4. **Providers page banner.** For admins only, and only when `update !== 'none'`: a one-line notice between the page head and the provider list.
   - Text: "CLIProxyAPI SDK vY is available (this build has vX). Updating needs a new NineGuard build."
   - It has a "Release notes" link to `latest_url`.
   - For `major`, the text adds that the update needs code changes.
   - It cannot be dismissed. It disappears once the running build has the latest SDK.
   - It reuses existing banner/notice styling and uses no new colors.
5. **Nav dot.** When `update !== 'none'`, the Providers link in the sidebar shows a small dot, not a number, plus a title saying an SDK update is available. The bottom nav (mobile) shows the same dot on Providers.
   - This reuses the existing `sideLink` badge path, adding a dot variant.
   - When there is no update, or the user is not an admin, no dot is shown.
6. **SDK bump**: `github.com/router-for-me/CLIProxyAPI/v8` goes to v8.1.36 (`go get`, `go mod tidy`). This is its own commit, made after the UI commit (see Verification).

## Non-goals

- No change to the update check: 12h cache, 1h backoff, `NINEGUARD_SDK_UPDATE_CHECK=off`, admin-only `GET /api/v1/system/sdk`.
- No dismiss state, and no update button.

## Verification

- `CGO_ENABLED=0 go test -tags server ./...`, `CGO_ENABLED=0 go build -tags server ./...`, `node --test web/jstest/*.mjs`, and `node --check` on every edited JS file.
- Browser check as admin, against a build that reports an update. Do the UI commit and its browser check **before** the SDK bump: that build has v8.1.32 while v8.1.36 is out, so it reports an update. After the bump, check the no-update case.
  - The brand has two lines.
  - The About badges show the SDK and the update.
  - The Providers banner and link work.
  - The sidebar and bottom-nav dots appear.
  - There are no console errors, and the 390px width does not overflow.
- As an admin with no update: no banner and no dot, and About shows the SDK version only.
- As an operator: none of the SDK UI is shown.

## Docs

- `README.md` "SDK Update Notice" row: describe About plus the Providers notice.
- Old spec: add a line saying where the notice is shown now, pointing to this spec.
- This spec: set `Status: Implemented` when shipped.

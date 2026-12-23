# SDK Update Notice

- Date: 2026-12-20
- Status: Implemented
- Scope: show the embedded CLIProxyAPI SDK version in the dashboard and tell admins when a newer SDK release exists. Notice only: updating stays manual (bump `go.mod`, rebuild, release).
- Placement changed: see `2026-12-23-sdk-notice-placement-design.md`.

## Problem

NineGuard's OAuth engine runs on the CLIProxyAPI SDK (`github.com/router-for-me/CLIProxyAPI/v8`), compiled into the binary. Its OAuth refresh fixes reach users only when the fork bumps the SDK. Nothing in NineGuard shows which SDK version a build has, or that a newer one exists. The fork learned about v8.1.27 only because upstream bumped it first. On 2026-12-20 the fork has v8.1.27 and the latest release is v8.1.32.

## Decisions

1. **Notice only.** No update button. A running instance cannot replace its own SDK.
2. **The check covers the SDK only**, not NineGuard builds or releases.
3. **Current version:** read at runtime from `runtime/debug.ReadBuildInfo()`, the dependency entry for `github.com/router-for-me/CLIProxyAPI` or `github.com/router-for-me/CLIProxyAPI/vN` for any N. The module path changes with every major version, so a bump to v9 or v10 keeps working. The API's `module` field is the path found. The version is never hardcoded, so it follows `go.mod` automatically. If it cannot be read (missing build info, or a `replace` to a local path), the version shows as unknown and no notice is given.
4. **Latest version:** `GET https://api.github.com/repos/router-for-me/CLIProxyAPI/releases/latest` (latest non-prerelease), unauthenticated, 5-second timeout.
   - The server checks; the browser never calls GitHub.
   - The check is lazy, with no timer: it runs only when `GET /api/v1/system/sdk` is called (the dashboard opens) and the cached result is missing or older than 12 hours. After a failure it waits 1 hour before trying again.
   - It runs in the background, so a request is never blocked by GitHub: the endpoint answers at once with the cached value (or "unknown"), and the new result shows on the next load.
   - An instance whose dashboard is never opened never calls GitHub.
5. **Comparison:** semver.
   - A newer release with the same major version (v8) is an update.
   - A newer major (v9) is shown as "new major version available, needs a code change". The module path changes with the major, so it is not a plain bump.
   - An older or equal tag gives no notice.
6. **Who sees it:** admins only. `GET /api/v1/config` is public (`auth.go` exempts it), so the SDK fields do not go there. They go in a new authenticated route, `GET /api/v1/system/sdk`, registered in `cmd/nineguard/main.go`.
7. **Where it shows:** a visible line under the sidebar brand (`#brand-sdk`), outside the brand link. A link inside a link is invalid HTML, and its clicks would also open the Dashboard.
   - The line reads `SDK v8.1.27`; its tooltip names the module (`CLIProxyAPI SDK v8.1.27`).
   - When an update exists, a small accent badge `v8.1.32 available` follows, linking to the release page. A newer major version says in its tooltip that it needs code changes.
   - No toast, no modal, no repeat nagging.
   - Amended 2026-12-20: the first version only had a hover tooltip plus a dot inside the version link. That was too easy to miss, and the dot was a nested link.
8. **Opt-out:** the env var `NINEGUARD_SDK_UPDATE_CHECK=off` disables the outbound call. The current version still shows.

## API

`GET /api/v1/system/sdk` (auth required)

```json
{
  "module": "github.com/router-for-me/CLIProxyAPI/v8",
  "current": "v8.1.27",
  "latest": "v8.1.32",
  "latest_url": "https://github.com/router-for-me/CLIProxyAPI/releases/tag/v8.1.32",
  "update": "minor",
  "checked_at": "2026-12-20T12:00:00Z",
  "check_enabled": true
}
```

`update` is `"none"`, `"minor"` (same major, newer) or `"major"` (newer major). `current`, `latest`, `latest_url` and `checked_at` are omitted when unknown.

## Out of scope

- Checking NineGuard releases or upstream NineGuard commits.
- Updating the SDK from the dashboard.
- Dependabot or any other GitHub-side automation (can be added separately).

## Testing

- Go unit test for the comparison: equal, newer patch, newer major, older, an unparsable tag, and an unknown current version.
- Go unit test for the checker against an `httptest` server: success caches the result, failure backs off, and the opt-out env var makes no request.
- `node --check` the edited JS, then check in a browser: tooltip text, dot present or absent, link opens the release.

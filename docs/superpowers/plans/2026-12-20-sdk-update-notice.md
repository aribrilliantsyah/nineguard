# SDK Update Notice Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Admins see the embedded CLIProxyAPI SDK version in the sidebar version tooltip, plus a small notice when GitHub has a newer SDK release. Notice only: nothing updates.

**Architecture:** A new package `internal/sdkupdate` reads the compiled SDK version from build info and keeps a lazily refreshed cache of the latest GitHub release. The new admin route `GET /api/v1/system/sdk` returns both. `app.js` reads it after `/config` and decorates `#brand-ver`.

**Tech Stack:** Go 1.27 stdlib only (`runtime/debug`, `net/http`, `sync`; no new module), vanilla JS.

**Spec:** `docs/superpowers/specs/2026-12-20-sdk-update-notice-design.md`

## Global Constraints

- No new Go module dependency. Semver comparison is a small local function, not `golang.org/x/mod` (which is in `go.sum` only).
- A request never waits on GitHub: the refresh runs in a goroutine; the handler returns the cached state.
- At most one refresh runs at a time. Cache TTL is 12h; after a failure the next try waits 1h. The GitHub call has a 5s timeout.
- `NINEGUARD_SDK_UPDATE_CHECK=off` (case-insensitive) makes no outbound request; `current` is still reported.
- `/api/v1/config` stays unchanged (it is public). The new route requires auth (global middleware) and the admin role (`requireAdmin`).
- CRLF working files; minimal diffs. Register the route in `cmd/nineguard/main.go`.

## Review Focus

- `current` comes from `debug.ReadBuildInfo()` deps, path `github.com/router-for-me/CLIProxyAPI/v8`. A `Replace` entry with a version wins. A replace to a local path (no version) gives unknown.
- Comparisons: `v8.1.27` vs `v8.1.32` gives minor. `v8.1.27` vs `v8.1.27` gives none. `v8.1.27` vs `v9.0.0` gives major. `v8.1.27` vs `v8.1.20` gives none. An unparsable tag or unknown current gives none.
- Opt-out: no HTTP request is made (the test asserts the test server's hit count is 0).

---

### Task 1: `internal/sdkupdate` (version, comparison, lazy checker)

**Files:**
- Create: `internal/sdkupdate/sdkupdate.go`, `internal/sdkupdate/sdkupdate_test.go`

- [ ] **Step 1: Failing tests first.** In `sdkupdate_test.go`:
  - `TestCompare`: a table over the Review Focus cases, calling `Compare(current, latest string) string`, which returns `"none" | "minor" | "major"`.
  - `TestCheckerCachesAndBacksOff`: an `httptest.Server` returns `{"tag_name":"v8.1.32","html_url":"https://example/rel"}`; the test counts hits.
    - Build `c := &Checker{URL: srv.URL, Current: "v8.1.27", now: fakeClock}`.
    - Call `c.Status()`. It returns at once with `Update == "none"` and no `Latest`. Wait for the refresh to finish through the test-only `c.wait()`.
    - Call `Status()` again. It has `Latest == "v8.1.32"` and `Update == "minor"`, and the hit count is 1.
    - Advance the clock 11h, call `Status()`: hits are still 1. Advance it past 12h: one more hit.
    - Make the server return 500 and advance past the TTL: the state keeps the last good `Latest`. A call 30m later makes no hit; a call 61m later makes one.
  - `TestCheckerDisabled`: with `Disabled: true`, `Status()` makes 0 hits and returns `CheckEnabled == false`, still with `Current` set.

  Run `CGO_ENABLED=0 go test ./internal/sdkupdate/` and expect a compile failure (the package does not exist yet).

- [ ] **Step 2: Implement `sdkupdate.go`.**
  - `const Module = "github.com/router-for-me/CLIProxyAPI/v8"` and `const ReleasesURL = "https://api.github.com/repos/router-for-me/CLIProxyAPI/releases/latest"`.
  - `func CurrentVersion() string`: reads `debug.ReadBuildInfo()` and finds the dep with `Path == Module`. If `Replace != nil`, it uses `Replace.Version`, or `""` when that is empty. Otherwise it uses `Version`. It returns `""` if build info is missing.
  - `func Compare(current, latest string) string`: parses `vMAJ.MIN.PATCH` (drops a `-pre`/`+build` suffix; any failure gives `"none"`). A newer latest with a different major gives `"major"`, a newer latest with the same major gives `"minor"`, anything else gives `"none"`.
  - `type Status struct`: fields `Module`, `Current`, `Latest`, `LatestURL`, `Update` and `CheckedAt` (`*time.Time`), plus `CheckEnabled bool`. JSON tags follow the spec, with `omitempty` on the optional ones.
  - `type Checker struct`:
    - exported fields `URL`, `Current` and `Disabled`, plus `Client *http.Client` (default: a 5s timeout);
    - unexported `mu`, `latest`, `latestURL`, `checkedAt`, `nextTry`, `running`, `now func() time.Time`, and a test-only `wg sync.WaitGroup` used by `wait()`.
  - `func New() *Checker`: returns `URL: ReleasesURL`, `Current: CurrentVersion()`, `Disabled: strings.EqualFold(os.Getenv("NINEGUARD_SDK_UPDATE_CHECK"), "off")`.
  - `func (c *Checker) Status() Status`:
    - Under `mu`, build the Status from the cache.
    - If not `Disabled`, not `running`, and `now >= nextTry`, set `running = true` and start `go c.refresh()`.
    - Return the Status.
  - `refresh()`:
    - GET `URL` with header `Accept: application/vnd.github+json` and a `User-Agent: nineguard` header (generic, no user data), then decode `tag_name` and `html_url`.
    - On success (200 and a non-empty tag), store both, set `checkedAt = now`, `nextTry = now + 12h`.
    - On error, keep the old values and set `nextTry = now + 1h`.
    - Always set `running = false`.

  Run `CGO_ENABLED=0 go test ./internal/sdkupdate/ -v`. Expected: PASS.

### Task 2: Admin route

**Files:**
- Modify: `internal/handler/handler.go` (add field `sdk *sdkupdate.Checker` to `Handler` and init `sdk: sdkupdate.New()` in `New`), or a new small file `internal/handler/system.go` with the handler.
- Modify: `cmd/nineguard/main.go` (register the route next to the other protected routes).
- Modify: the existing `TestRequireAuthMiddleware` coverage needs no change: the route is not exempt.

- [ ] **Step 1: Failing test.** Write `internal/handler/system_test.go`:
  - a non-admin user in context gets 403;
  - an admin gets 200 with `module` and `check_enabled` in the JSON;
  - the test sets `h.sdk = &sdkupdate.Checker{Disabled: true, Current: "v8.1.27"}`, so it never touches the network.

  Use the context helper the other handler tests use to put the user in context; check `maintenance_test.go`.

- [ ] **Step 2: Implement** `func (h *Handler) SDKStatus(w, r)`: `if requireAdmin(w, r) == nil { return }`, then `jsonResponse(w, 200, h.sdk.Status())`. Register `mux.HandleFunc("GET /api/v1/system/sdk", h.SDKStatus)` in `main.go`.

  Note: `requireAdmin`'s error text says "manage the database". Add a variant with a neutral message only if the reviewer asks; for now reuse it as is (YAGNI).

- [ ] **Step 3:** Run `CGO_ENABLED=0 go test -tags server ./internal/handler/ ./cmd/...`. Expected: PASS.

### Task 3: Sidebar tooltip and dot

**Files:**
- Modify: `web/static/js/app.js` (right after the `/config` block, around line 287)
- Modify: `web/static/styles/main.css` (one rule next to `.brand-ver`, line 131)

- [ ] **Step 1: Implement.** After `brand-ver` text is set, and only when the current user is an admin (`store.user.role === 'admin'`), run:
  ```js
  api.get('/system/sdk').then((s) => {
    const el = $('brand-ver');
    const lines = [`CLIProxyAPI SDK ${s.current || 'unknown'}`];
    if (s.update === 'minor') lines.push(`${s.latest} available`);
    if (s.update === 'major') lines.push(`${s.latest} available (new major version, needs code changes)`);
    el.title = lines.join('\n');
    if (s.update !== 'none' && s.latest_url) {
      el.append(' ', h('a', { class: 'sdk-update-dot', href: s.latest_url, target: '_blank', rel: 'noopener noreferrer', 'aria-label': lines[1] || 'SDK update available', title: lines.join('\n') }));
    }
  }).catch(() => {});
  ```
  Check that `h` is already imported in `app.js`; if it is not, build the `<a>` with `document.createElement`.

  CSS: `.sdk-update-dot { display: inline-block; width: 7px; height: 7px; border-radius: 50%; background: var(--accent); vertical-align: middle; }`.

- [ ] **Step 2:** Run `node --check web/static/js/app.js` and `node --test web/jstest/*.mjs`.

- [ ] **Step 3: Browser check** (rebuild and restart; the web files are embedded):
  - hover the version and see `CLIProxyAPI SDK v8.1.27`;
  - with v8.1.32 released, the dot shows and links to the release;
  - with `NINEGUARD_SDK_UPDATE_CHECK=off`, there is no dot and the tooltip still shows the current version;
  - a non-admin user sees no SDK line and the network tab has no `/system/sdk` request.

### Task 4: Docs

**Files:**
- Modify: `README.md` (features list: one line), `docs/ARCHITECTURE.md` (Indonesian: one short paragraph on the admin route and the lazy 12h check, opt-out env), `GLOSSARY.md` (term **SDK Update Notice**).
- Modify: the spec `Status: Implemented`.

- [ ] Run the full gates: `CGO_ENABLED=0 go test -tags server ./...`, `CGO_ENABLED=0 go build -tags server ./...` and `node --test web/jstest/*.mjs`.

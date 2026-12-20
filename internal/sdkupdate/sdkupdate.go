// Package sdkupdate reads the compiled CLIProxyAPI SDK version and lazily checks GitHub for newer releases.
package sdkupdate

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// ModuleBase is the embedded CLIProxyAPI SDK's module path without its /vN major suffix,
	// which changes with every major version (v8, v9, ...).
	ModuleBase = "github.com/router-for-me/CLIProxyAPI"
	// ReleasesURL is the GitHub API endpoint for the latest non-prerelease SDK release.
	ReleasesURL = "https://api.github.com/repos/router-for-me/CLIProxyAPI/releases/latest"

	cacheTTL       = 12 * time.Hour
	failBackoff    = 1 * time.Hour
	requestTimeout = 5 * time.Second
)

// Status describes the embedded SDK version and any available GitHub release update.
type Status struct {
	Module       string     `json:"module"`
	Current      string     `json:"current,omitempty"`
	Latest       string     `json:"latest,omitempty"`
	LatestURL    string     `json:"latest_url,omitempty"`
	Update       string     `json:"update"`
	CheckedAt    *time.Time `json:"checked_at,omitempty"`
	CheckEnabled bool       `json:"check_enabled"`
}

// Checker caches the latest SDK release and refreshes it lazily in the background.
type Checker struct {
	URL      string
	Module   string // module path found in build info, e.g. github.com/router-for-me/CLIProxyAPI/v8
	Current  string
	Disabled bool
	Client   *http.Client

	mu        sync.Mutex
	latest    string
	latestURL string
	checkedAt time.Time
	nextTry   time.Time
	running   bool
	now       func() time.Time
	wg        sync.WaitGroup
}

// New returns a Checker configured from build info and NINEGUARD_SDK_UPDATE_CHECK.
func New() *Checker {
	c := &Checker{
		URL:      ReleasesURL,
		Disabled: strings.EqualFold(os.Getenv("NINEGUARD_SDK_UPDATE_CHECK"), "off"),
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		c.Module, c.Current = moduleFromDeps(info.Deps)
	}
	return c
}

// moduleFromDeps finds the SDK among the build's dependencies, whatever its major version:
// ModuleBase itself or ModuleBase/vN. A replace with a version wins; a replace to a local
// path has none, so the version is unknown ("").
func moduleFromDeps(deps []*debug.Module) (path, version string) {
	for _, dep := range deps {
		if dep.Path != ModuleBase && !strings.HasPrefix(dep.Path, ModuleBase+"/v") {
			continue
		}
		if dep.Replace != nil {
			return dep.Path, dep.Replace.Version
		}
		return dep.Path, dep.Version
	}
	return "", ""
}

// Compare compares current and latest semver tags, returning "major", "minor", or "none".
func Compare(current, latest string) string {
	cMaj, cMin, cPatch, ok := parseSemver(current)
	if !ok {
		return "none"
	}
	lMaj, lMin, lPatch, ok := parseSemver(latest)
	if !ok {
		return "none"
	}
	if lMaj > cMaj {
		return "major"
	}
	if lMaj < cMaj {
		return "none"
	}
	if lMin > cMin || (lMin == cMin && lPatch > cPatch) {
		return "minor"
	}
	return "none"
}

func parseSemver(tag string) (maj, min, patch int, ok bool) {
	s := strings.TrimPrefix(tag, "v")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	var err error
	if maj, err = strconv.Atoi(parts[0]); err != nil || maj < 0 {
		return 0, 0, 0, false
	}
	if min, err = strconv.Atoi(parts[1]); err != nil || min < 0 {
		return 0, 0, 0, false
	}
	if patch, err = strconv.Atoi(parts[2]); err != nil || patch < 0 {
		return 0, 0, 0, false
	}
	return maj, min, patch, true
}

func (c *Checker) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Status returns the cached SDK update status immediately and triggers a background refresh if due.
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()

	module := c.Module
	if module == "" {
		module = ModuleBase
	}
	st := Status{
		Module:       module,
		Current:      c.Current,
		Latest:       c.latest,
		LatestURL:    c.latestURL,
		Update:       Compare(c.Current, c.latest),
		CheckEnabled: !c.Disabled,
	}
	if !c.checkedAt.IsZero() {
		t := c.checkedAt.UTC()
		st.CheckedAt = &t
	}

	if !c.Disabled && !c.running && !c.nowTime().Before(c.nextTry) {
		c.running = true
		c.wg.Add(1)
		go c.refresh()
	}

	return st
}

func (c *Checker) wait() {
	c.wg.Wait()
}

func (c *Checker) refresh() {
	defer c.wg.Done()

	tag, htmlURL, ok := c.fetchLatest()

	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.nowTime()
	if ok {
		c.latest = tag
		c.latestURL = htmlURL
		c.checkedAt = now
		c.nextTry = now.Add(cacheTTL)
	} else {
		c.nextTry = now.Add(failBackoff)
	}
	c.running = false
}

func (c *Checker) fetchLatest() (tag, htmlURL string, ok bool) {
	url := c.URL
	if url == "" {
		url = ReleasesURL
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", "", false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "nineguard")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", "", false
	}

	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", "", false
	}
	if payload.TagName == "" {
		return "", "", false
	}
	return payload.TagName, payload.HTMLURL, true
}

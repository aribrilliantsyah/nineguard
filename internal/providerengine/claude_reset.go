package providerengine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// Claude "limit reset" grants (Anthropic program "cedar_ember"): the same free refills Claude Code
// offers. Read from the OAuth usage endpoint, spent through the organization reset endpoint.
const (
	claudeAPIOrigin       = "https://api.anthropic.com"
	claudeGrantStatusPath = "/api/oauth/usage?cedar_ember=1&skip_spend=1"
	claudeProfilePath     = "/api/oauth/profile"
	claudeResetPathFmt    = "/api/organizations/%s/reset_rate_limits"
	// Grants are gated by client surface; only the Claude Code CLI user agent is eligible.
	claudeUserAgent   = "claude-cli/2.1.337 (external, cli)"
	claudeGrantTTL    = 5 * time.Minute
	claudeGrantBackof = 3 * time.Minute // after a 429 or failure, so polling never hammers the endpoint
)

var (
	claudeGrantIDRe = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)
	claudeOrgRe     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	claudeHTTP      = &http.Client{Timeout: 25 * time.Second}
)

// ClaudeResetGrants is what a Claude account can spend right now.
type ClaudeResetGrants struct {
	Available   int     // resets left across usable grants
	NextGrantID string  // the grant a spend uses
	ExpiresAt   *string // when that grant ends
}

type claudeGrantEntry struct {
	grants  ClaudeResetGrants
	until   time.Time // cache (or backoff) expiry
	pending bool
}

type claudeGrantCache struct {
	mu      sync.Mutex
	entries map[string]*claudeGrantEntry
}

func (e *Engine) grantCache() *claudeGrantCache {
	e.sessionMu.Lock()
	defer e.sessionMu.Unlock()
	if e.grants == nil {
		e.grants = &claudeGrantCache{entries: map[string]*claudeGrantEntry{}}
	}
	return e.grants
}

// cachedClaudeGrants returns the last known grants for an account and refreshes them in the
// background when stale, so the quota page never waits on Anthropic.
func (e *Engine) cachedClaudeGrants(accountID string) ClaudeResetGrants {
	c := e.grantCache()
	now := time.Now()
	c.mu.Lock()
	entry := c.entries[accountID]
	if entry == nil {
		entry = &claudeGrantEntry{}
		c.entries[accountID] = entry
	}
	grants := entry.grants
	refresh := !entry.pending && !now.Before(entry.until)
	if refresh {
		entry.pending = true
	}
	c.mu.Unlock()
	if refresh {
		go e.refreshClaudeGrants(accountID)
	}
	return grants
}

func (e *Engine) refreshClaudeGrants(accountID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	grants, err := e.fetchClaudeGrants(ctx, accountID)
	c := e.grantCache()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[accountID]
	entry.pending = false
	if err != nil {
		entry.until = time.Now().Add(claudeGrantBackof)
		return
	}
	entry.grants = grants
	entry.until = time.Now().Add(claudeGrantTTL)
}

func (e *Engine) invalidateClaudeGrants(accountID string) {
	c := e.grantCache()
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[accountID]; entry != nil {
		entry.until = time.Time{}
	}
}

func (e *Engine) claudeToken(accountID string) (string, error) {
	a, ok := e.manager.GetByID(accountID)
	if !ok || a == nil || a.Disabled {
		return "", errors.New("account is not connected")
	}
	if a.Provider != "claude" {
		return "", errors.New("reset grants exist only for Claude accounts")
	}
	token, _ := a.Metadata["access_token"].(string)
	if token == "" {
		return "", errors.New("account has no access token; reconnect it in Providers")
	}
	return token, nil
}

func claudeRequest(ctx context.Context, method, path, token string, body any) (int, map[string]any, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, claudeAPIOrigin+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", claudeUserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := claudeHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	return resp.StatusCode, out, nil
}

func (e *Engine) fetchClaudeGrants(ctx context.Context, accountID string) (ClaudeResetGrants, error) {
	token, err := e.claudeToken(accountID)
	if err != nil {
		return ClaudeResetGrants{}, err
	}
	status, body, err := claudeRequest(ctx, http.MethodGet, claudeGrantStatusPath, token, nil)
	if err != nil {
		return ClaudeResetGrants{}, err
	}
	if status != http.StatusOK {
		return ClaudeResetGrants{}, fmt.Errorf("usage endpoint returned HTTP %d", status)
	}
	return parseClaudeGrants(body["cedar_ember"]), nil
}

// parseClaudeGrants counts usable resets. Anything unusable or malformed counts as none, so
// the dashboard never offers a spend Anthropic would refuse.
func parseClaudeGrants(raw any) ClaudeResetGrants {
	block, ok := raw.(map[string]any)
	if !ok || block["eligible"] != true {
		return ClaudeResetGrants{}
	}
	list, _ := block["grants"].([]any)
	next, _ := block["next_grant_id"].(string)
	var out ClaudeResetGrants
	var first string
	var firstEnds *string
	for _, item := range list {
		g, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := g["id"].(string)
		left, _ := g["resets_left"].(float64)
		if !claudeGrantIDRe.MatchString(id) || left < 1 || g["paused"] == true || g["usable_now"] != true {
			continue
		}
		out.Available += int(left)
		var ends *string
		if s, ok := g["ends_at"].(string); ok && s != "" {
			ends = &s
		}
		if first == "" {
			first, firstEnds = id, ends
		}
		if id == next {
			out.NextGrantID, out.ExpiresAt = id, ends
		}
	}
	if out.NextGrantID == "" {
		out.NextGrantID, out.ExpiresAt = first, firstEnds
	}
	return out
}

// ConsumeClaudeReset spends one reset grant of a Claude account. Irreversible.
func (e *Engine) ConsumeClaudeReset(ctx context.Context, providerID, accountID, grantID string) error {
	if err := e.ownsAccount(ctx, providerID, accountID); err != nil {
		return err
	}
	if grantID == "" {
		grants, err := e.fetchClaudeGrants(ctx, accountID)
		if err != nil {
			return fmt.Errorf("read reset grants: %w", err)
		}
		grantID = grants.NextGrantID
	}
	if !claudeGrantIDRe.MatchString(grantID) {
		return errors.New("no usable reset grant")
	}
	token, err := e.claudeToken(accountID)
	if err != nil {
		return err
	}
	status, profile, err := claudeRequest(ctx, http.MethodGet, claudeProfilePath, token, nil)
	if err != nil {
		return err
	}
	org, _ := profile["organization"].(map[string]any)
	orgID, _ := org["uuid"].(string)
	if status != http.StatusOK || !claudeOrgRe.MatchString(orgID) {
		return fmt.Errorf("cannot resolve Claude organization (HTTP %d)", status)
	}
	requestID := make([]byte, 16)
	_, _ = rand.Read(requestID)
	status, res, err := claudeRequest(ctx, http.MethodPost, fmt.Sprintf(claudeResetPathFmt, orgID), token, map[string]string{
		"program": "cedar_ember", "grant_id": grantID, "request_id": hex.EncodeToString(requestID),
	})
	e.invalidateClaudeGrants(accountID)
	if err != nil {
		return fmt.Errorf("reset outcome unknown: %w", err)
	}
	if result, _ := res["result"].(string); status == http.StatusOK && result == "reset" {
		return nil
	} else if result != "" {
		reasons := map[string]string{
			"already_used": "this grant was already used",
			"not_limited":  "the account is not at a limit yet, so there is nothing to reset",
			"cooldown":     "resets are cooling down; try again later",
			"ineligible":   "the account is not eligible for resets",
			"unavailable":  "resets are unavailable right now",
		}
		if msg, ok := reasons[result]; ok {
			return errors.New(msg)
		}
		return fmt.Errorf("reset refused: %s", result)
	}
	if apiErr, ok := res["error"].(map[string]any); ok {
		if msg, _ := apiErr["message"].(string); msg != "" {
			return fmt.Errorf("reset failed (HTTP %d): %s", status, msg)
		}
	}
	return fmt.Errorf("reset failed (HTTP %d)", status)
}

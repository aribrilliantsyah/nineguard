package upstream

import (
	"context"
	"fmt"
	"sync"
	"time"

	"nineguard/internal/providers"
)

const (
	DefaultCacheTTL      = DefaultSyncInterval + CacheTTLBuffer
	DefaultForceCooldown = 30 * time.Second
)

type cachedQuota struct {
	result    *ProviderQuotaResult
	expiresAt time.Time
}

// Manager orchestrates quota fetches across various upstream provider protocols.
type Manager struct {
	router9       *Router9Adapter
	nineguard     *NineGuardAdapter
	sdk SDKQuotaSource
	instanceID    string
	lastForce     map[string]time.Time
	forceCooldown time.Duration

	cacheMu sync.RWMutex
	cache   map[string]cachedQuota // providerID -> cachedQuota
	ttl     time.Duration
}

func NewManager() *Manager {
	return &Manager{
		router9:       NewRouter9Adapter(),
		nineguard:     NewNineGuardAdapter(),
		lastForce:     make(map[string]time.Time),
		forceCooldown: DefaultForceCooldown,
		cache:         make(map[string]cachedQuota),
		ttl:           DefaultCacheTTL,
	}
}

// SetForceCooldown allows overriding the cooldown for tests.
func (m *Manager) SetForceCooldown(d time.Duration) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	m.forceCooldown = d
}

// SetInstanceID configures instance UUID for loop protection.
func (m *Manager) SetInstanceID(id string) {
	m.instanceID = id
	if m.nineguard != nil {
		m.nineguard.SetInstanceID(id)
	}
}

// SetCacheTTL allows overriding cache duration (useful for tests).
func (m *Manager) SetCacheTTL(ttl time.Duration) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	m.ttl = ttl
}

// InvalidateCache clears the cached quota for a specific provider.
func (m *Manager) InvalidateCache(providerID string) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	delete(m.cache, providerID)
}

// GetCachedQuota returns the cached quota for a provider without making any network calls.
// Returns nil when nothing is cached or the entry is past its TTL, so callers fall back to a fetch.
func (m *Manager) GetCachedQuota(p providers.Provider) *ProviderQuotaResult {
	if p.Backend == "cliproxy" { return nil }
	m.cacheMu.RLock()
	cached, ok := m.cache[p.ID]
	m.cacheMu.RUnlock()
	if ok && cached.result != nil && time.Now().Before(cached.expiresAt) {
		return cached.result
	}
	return nil
}

func countBuckets(r *ProviderQuotaResult) int {
	if r == nil {
		return 0
	}
	n := 0
	for _, c := range r.Connections {
		n += len(c.Buckets)
	}
	return n
}

// GetProviderQuotas retrieves quotas for a provider, using cache unless force=true or expired.
func (m *Manager) GetProviderQuotas(ctx context.Context, p providers.Provider, force bool) (*ProviderQuotaResult, error) {
	if p.Backend == "cliproxy" {
		if m.sdk != nil { return m.sdk.SDKQuotas(ctx, p, time.Now()) }
		return &ProviderQuotaResult{ProviderID:p.ID,ProviderName:p.Name,QuotaType:"sdk",Source:"sdk",Status:"degraded",ObservationState:"waiting",ErrorMsg:"SDK quota source is not ready",Connections:[]ConnectionQuota{}}, nil
	}
	if EffectiveQuotaType(p) == "disabled" {
		res := &ProviderQuotaResult{
			ProviderID:   p.ID,
			ProviderName: p.Name,
			QuotaType:    "disabled",
			Status:       "unsupported",
			LastUpdated:  time.Now(),
			Connections:  make([]ConnectionQuota, 0),
		}
		if providers.IsAnthropicAPI(p.Route) {
			res.ConsoleURL = AnthropicConsoleUsageURL
		}
		return res, nil
	}

	// Check cache
	m.cacheMu.RLock()
	cached, hasCache := m.cache[p.ID]
	lastForceTime := m.lastForce[p.ID]
	m.cacheMu.RUnlock()

	// If force requested but 30s cooldown hasn't passed, serve valid cache silently
	if force && hasCache && time.Since(lastForceTime) < m.forceCooldown {
		if time.Now().Before(cached.expiresAt) {
			return cached.result, nil
		}
	}

	if !force && hasCache && time.Now().Before(cached.expiresAt) {
		return cached.result, nil
	}

	var res *ProviderQuotaResult
	var err error

	switch p.QuotaType {
	case "9router":
		res, err = m.router9.FetchQuotas(ctx, p, force)
	case "nineguard":
		res, err = m.nineguard.FetchQuotas(ctx, p, force)
	default:
		return nil, fmt.Errorf("unsupported quota type: %s", p.QuotaType)
	}

	if err != nil && res == nil {
		res = &ProviderQuotaResult{
			ProviderID:   p.ID,
			ProviderName: p.Name,
			QuotaType:    p.QuotaType,
			Status:       "error",
			ErrorMsg:     err.Error(),
			LastUpdated:  time.Now(),
			Connections:  make([]ConnectionQuota, 0),
		}
	}

	// Update cache
	if res != nil {
		if countBuckets(res) == 0 && hasCache && countBuckets(cached.result) > 0 {
			// Upstream failed or returned no buckets, but we hold previously valid buckets.
			// Preserve last known good buckets (stale-on-error) so client/dashboard does not show a blank card.
			staleCopy := *cached.result
			staleCopy.Status = "degraded"
			if res.ErrorMsg != "" {
				staleCopy.ErrorMsg = fmt.Sprintf("Live refresh failed (%s) · showing cached limits", res.ErrorMsg)
			} else {
				staleCopy.ErrorMsg = "Live refresh failed · showing cached limits"
			}
			m.cacheMu.Lock()
			m.cache[p.ID] = cachedQuota{
				result:    &staleCopy,
				expiresAt: time.Now().Add(2 * time.Minute),
			}
			if force {
				m.lastForce[p.ID] = time.Now()
			}
			m.cacheMu.Unlock()
			return &staleCopy, nil
		}

		m.cacheMu.Lock()
		m.cache[p.ID] = cachedQuota{
			result:    res,
			expiresAt: time.Now().Add(m.ttl),
		}
		if force {
			m.lastForce[p.ID] = time.Now()
		}
		m.cacheMu.Unlock()
	}

	return res, err
}

// ConsumeReset spends one upstream reset: Claude grants of embedded OAuth accounts directly,
// otherwise through the 9router adapter. Invalidates the provider cache on success.
func (m *Manager) ConsumeReset(ctx context.Context, p providers.Provider, connectionID, providerKind, grantID string) error {
	if p.Backend == "cliproxy" {
		if m.sdk == nil || p.Family != "claude" {
			return fmt.Errorf("quota resets are only supported for Claude OAuth accounts")
		}
		return m.sdk.ConsumeClaudeReset(ctx, p.ID, connectionID, grantID)
	}
	if p.QuotaType != "9router" {
		return fmt.Errorf("quota resets are only supported for 9router providers and Claude OAuth accounts")
	}
	err := m.router9.ConsumeReset(ctx, p, connectionID, providerKind, grantID)
	if err == nil {
		m.InvalidateCache(p.ID)
	}
	return err
}

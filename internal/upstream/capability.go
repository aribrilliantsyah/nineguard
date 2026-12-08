package upstream

import (
	"context"
	"nineguard/internal/providers"
	"time"
)

// SDKQuotaSource supplies observations from the embedded engine, never a remote gateway, and
// spends Claude reset grants of its OAuth accounts.
type SDKQuotaSource interface {
	SDKQuotas(context.Context, providers.Provider, time.Time) (*ProviderQuotaResult, error)
	ConsumeClaudeReset(ctx context.Context, providerID, accountID, grantID string) error
}

// AnthropicConsoleUsageURL is where Anthropic API key holders read usage and rate limits.
const AnthropicConsoleUsageURL = "https://platform.claude.com/settings/usage"

func EffectiveQuotaType(p providers.Provider) string {
	if p.Backend == "cliproxy" {
		return "sdk"
	}
	// Anthropic API keys expose no quota endpoint; a 9router/NineGuard tracker there only fails.
	if p.QuotaType == "" || providers.IsAnthropicAPI(p.Route) {
		return "disabled"
	}
	return p.QuotaType
}
func SupportsQuotaTracking(p providers.Provider) bool {
	kind := EffectiveQuotaType(p)
	return kind != "" && kind != "disabled"
}
func (m *Manager) SetSDKQuotaSource(source SDKQuotaSource) { m.sdk = source }

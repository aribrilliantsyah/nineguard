package traffic

// Usage history = raw traffic_logs rows + Traffic Rollup rows of deleted traffic (ADR 0016).
// A request is in exactly one of the two, so readers add them. usageFrom projects both into
// the same columns: one raw row counts as one request, a rollup row carries its counters.
// Column names match traffic_logs where they exist (timestamp, api_key_id, api_key_name,
// api_key, model, model_id, provider_id), so existing WHERE fragments and key/model grouping
// expressions apply unchanged; status-dependent sums use the ok_/error_/blocked_ columns.

const rawUsage = `SELECT timestamp, timestamp AS last_at, api_key_id, api_key_name, api_key, model, model_id, provider_id,
	1 AS requests,
	CASE WHEN status_code < 400 THEN 1 ELSE 0 END AS ok_requests,
	CASE WHEN status_code >= 400 AND status_code != 403 THEN 1 ELSE 0 END AS error_requests,
	CASE WHEN status_code = 403 THEN 1 ELSE 0 END AS blocked_requests,
	COALESCE(prompt_tokens, 0) AS prompt_tokens,
	COALESCE(completion_tokens, 0) AS completion_tokens,
	COALESCE(total_tokens, 0) AS total_tokens,
	CASE WHEN status_code < 400 THEN COALESCE(prompt_tokens, 0) ELSE 0 END AS ok_prompt_tokens,
	CASE WHEN status_code < 400 THEN COALESCE(completion_tokens, 0) ELSE 0 END AS ok_completion_tokens,
	CASE WHEN status_code < 400 THEN COALESCE(total_tokens, 0) ELSE 0 END AS ok_total_tokens,
	COALESCE(cache_read_tokens, 0) AS cache_read_tokens,
	COALESCE(cache_write_tokens, 0) AS cache_write_tokens,
	CASE WHEN status_code < 400 THEN COALESCE(cache_read_tokens, 0) ELSE 0 END AS ok_cache_read_tokens,
	CASE WHEN status_code < 400 THEN COALESCE(cache_write_tokens, 0) ELSE 0 END AS ok_cache_write_tokens,
	CASE WHEN status_code < 400 THEN COALESCE(reasoning_tokens, 0) ELSE 0 END AS ok_reasoning_tokens,
	CASE WHEN status_code < 400 AND usage_estimated = 1 THEN 1 ELSE 0 END AS estimated_requests,
	COALESCE(tokens_saved, 0) AS tokens_saved,
	COALESCE(duration_ms, 0) AS duration_ms_sum,
	cost_usd,
	CASE WHEN status_code < 400 THEN cost_usd END AS ok_cost_usd,
	CASE WHEN cost_usd IS NULL AND status_code < 400 THEN 1 ELSE 0 END AS unpriced_requests,
	CASE WHEN thinking_requested = 1 THEN 1 ELSE 0 END AS thinking_requested,
	CASE WHEN thinking_delivered = 1 THEN 1 ELSE 0 END AS thinking_delivered,
	CASE WHEN thinking_requested = 1 AND thinking_delivered = 0 THEN 1 ELSE 0 END AS thinking_lost,
	CASE WHEN model_fallback = 1 THEN 1 ELSE 0 END AS fallbacks
FROM traffic_logs`

// rollupUsage exposes day_start as timestamp so period filters compare the day's start instant.
// Key columns the rollup stores as char(0) for NULL (rollup.NullKey) are turned back into
// NULL, so filters such as "model_id IS NOT NULL" and the key join behave as on raw rows.
const rollupUsage = `SELECT * FROM (SELECT day_start AS timestamp, last_active_at AS last_at,
	NULLIF(api_key_id, char(0)) AS api_key_id, NULLIF(api_key_name, char(0)) AS api_key_name, NULLIF(api_key, '') AS api_key,
	NULLIF(model, char(0)) AS model, NULLIF(model_id, char(0)) AS model_id, NULLIF(provider_id, char(0)) AS provider_id,
	requests, ok_requests, error_requests, blocked_requests,
	prompt_tokens, completion_tokens, total_tokens, ok_prompt_tokens, ok_completion_tokens, ok_total_tokens,
	cache_read_tokens, cache_write_tokens, ok_cache_read_tokens, ok_cache_write_tokens, ok_reasoning_tokens,
	estimated_requests, tokens_saved, duration_ms_sum, cost_usd, ok_cost_usd, unpriced_requests,
	thinking_requested, thinking_delivered, thinking_lost, fallbacks
	FROM traffic_rollup)`

// usageFrom returns a parenthesized FROM source of raw + summarized usage restricted by where,
// which may reference timestamp, api_key_id, api_key_name, api_key, model, model_id and
// provider_id. The filter is applied inside each branch so the raw indexes stay usable; the
// returned args hold args twice, once per branch.
func usageFrom(where string, args []any) (string, []any) {
	if where == "" {
		where = "1=1"
	}
	src := "(" + rawUsage + " WHERE " + where + " UNION ALL " + rollupUsage + " WHERE " + where + ")"
	return src, append(append([]any{}, args...), args...)
}

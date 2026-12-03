// Pure token-split and bar-width helpers for Usage Reports.

export function tokenSplit(item) {
  const src = item || {};
  const prompt = src.prompt_tokens || 0;
  const cacheRead = src.cache_read_tokens || 0;
  const cacheWrite = src.cache_write_tokens || 0;
  const cache = cacheRead + cacheWrite;
  const fresh = Math.max(0, prompt - cache);
  const out = src.completion_tokens ?? src.comp_tokens ?? 0;
  const total = src.total_tokens || 0;
  return { fresh, cache, cacheRead, cacheWrite, out, total };
}

export function segmentWidths(split) {
  if (!split) return null;
  const fresh = split.fresh || 0;
  const cache = split.cache || 0;
  const out = split.out || 0;
  const sum = fresh + cache + out;
  if (!sum) return null;
  return {
    fresh: (fresh / sum) * 100,
    cache: (cache / sum) * 100,
    out: (out / sum) * 100,
  };
}

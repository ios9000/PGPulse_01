// Package metrickey holds the metric naming standard: the catalog of every key
// the collectors store, and the table of retired key names with their current
// replacements. It has no internal imports, so any module may use it.
//
// The standard is documented in docs/metric-naming.md. In short:
//
//   - The first segment is the tier: pg. (a PostgreSQL instance; pg.db. for
//     per-database series), os. (the database host) or cluster. (Patroni, etcd).
//   - Segments are lowercase snake_case, separated by dots.
//   - The last segment carries the unit when the value has one: _pct (0 to 100),
//     _ratio (a plain quotient, not a percentage), _bytes, _kb, _ms, _seconds,
//     _per_second, _unix.
package metrickey

import "strings"

// AnomalyPrefix marks the keys the ML detector sends to the alert evaluator:
// "anomaly." followed by a stored key. They are never stored.
const AnomalyPrefix = "anomaly."

// tiers are the allowed first segments of a stored key.
var tiers = []string{"pg.", "os.", "cluster."}

// prefixRenames rewrite a retired key prefix. Order matters: the first match
// wins, so the more specific prefix comes first.
var prefixRenames = []struct{ old, current string }{
	{"pgpulse.os.diskstat.", "os.disk."},
	{"pg.os.diskstat.", "os.disk."},
	{"os.diskstat.", "os.disk."},
	{"pgpulse.os.", "os."},
	{"pg.os.", "os."},
	{"pgpulse.cluster.", "cluster."},
	{"pg.cluster.", "cluster."},
	{"pgpulse.", "pg."},
	{"progress.", "pg.progress."},
}

// keyRenames maps a retired key to the key that replaced it. Migration
// 022_metric_naming_units.sql applies the same table to stored data; keep the
// two in step.
var keyRenames = map[string]string{
	// The value is a percentage (0 to 100), not a ratio.
	"pg.cache.hit_ratio": "pg.cache.hit_pct",
	// One spelling for time units: _seconds, _per_second, _ms.
	"os.disk.read_bytes_per_sec":       "os.disk.read_bytes_per_second",
	"os.disk.write_bytes_per_sec":      "os.disk.write_bytes_per_second",
	"pg.db.vacuum.autovacuum_age_sec":  "pg.db.vacuum.autovacuum_age_seconds",
	"pg.db.vacuum.autoanalyze_age_sec": "pg.db.vacuum.autoanalyze_age_seconds",
	"pg.io.read_time":                  "pg.io.read_time_ms",
	"pg.io.write_time":                 "pg.io.write_time_ms",
	"pg.io.extend_time":                "pg.io.extend_time_ms",
	"pg.io.fsync_time":                 "pg.io.fsync_time_ms",
}

// Canonical returns the current name of a metric key. A retired name is
// translated; a current or unknown name is returned unchanged. It also accepts
// a key prefix (as the metrics API does) and an "anomaly."-prefixed key.
//
// This is the compatibility read path: callers that take a key from outside
// (API parameters, alert rules, configuration) pass it through Canonical, so a
// client that still uses a retired name reads the same series as before.
func Canonical(key string) string {
	if rest, ok := strings.CutPrefix(key, AnomalyPrefix); ok && rest != "" {
		return AnomalyPrefix + Canonical(rest)
	}
	for _, r := range prefixRenames {
		if rest, ok := strings.CutPrefix(key, r.old); ok {
			key = r.current + rest
			break
		}
	}
	if current, ok := keyRenames[key]; ok {
		return current
	}
	return key
}

// Qualify is Canonical for keys that may have been written without a tier, as
// older ML configuration did ("cache.hit_ratio"). A key with no tier gets pg.
func Qualify(key string) string {
	if key == "" {
		return key
	}
	canonical := Canonical(key)
	if HasTier(canonical) || strings.HasPrefix(canonical, AnomalyPrefix) {
		return canonical
	}
	return Canonical("pg." + canonical)
}

// HasTier reports whether key starts with one of the standard tiers.
func HasTier(key string) bool {
	for _, t := range tiers {
		if strings.HasPrefix(key, t) {
			return true
		}
	}
	return false
}

// Renamed returns the retired-to-current table of whole-key renames. The
// result is a copy.
func Renamed() map[string]string {
	out := make(map[string]string, len(keyRenames))
	for k, v := range keyRenames {
		out[k] = v
	}
	return out
}

// Known reports whether key is in the catalog of stored keys.
func Known(key string) bool {
	_, ok := catalogSet[key]
	return ok
}

// KnownPrefix reports whether at least one catalog key starts with prefix.
func KnownPrefix(prefix string) bool {
	for _, k := range catalog {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// Catalog returns every stored metric key, sorted. The result is a copy.
func Catalog() []string {
	out := make([]string, len(catalog))
	copy(out, catalog)
	return out
}

var catalogSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(catalog))
	for _, k := range catalog {
		m[k] = struct{}{}
	}
	return m
}()

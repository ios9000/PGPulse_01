package metrickey

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestCanonical(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"pg.cache.hit_pct", "pg.cache.hit_pct"},
		{"pg.cache.hit_ratio", "pg.cache.hit_pct"},
		{"pgpulse.cache.hit_ratio", "pg.cache.hit_pct"},
		{"anomaly.pg.cache.hit_ratio", "anomaly.pg.cache.hit_pct"},
		{"anomaly.", "anomaly."},
		{"pg.os.cpu.user_pct", "os.cpu.user_pct"},
		{"pgpulse.os.memory.total_kb", "os.memory.total_kb"},
		{"os.diskstat.util_pct", "os.disk.util_pct"},
		{"pg.os.diskstat.read_await_ms", "os.disk.read_await_ms"},
		{"os.disk.read_bytes_per_sec", "os.disk.read_bytes_per_second"},
		{"os.diskstat.write_bytes_per_sec", "os.disk.write_bytes_per_second"},
		{"pg.db.vacuum.autovacuum_age_sec", "pg.db.vacuum.autovacuum_age_seconds"},
		{"pg.io.read_time", "pg.io.read_time_ms"},
		{"pg.io.reads", "pg.io.reads"},
		{"pg.cluster.patroni.member_count", "cluster.patroni.member_count"},
		{"progress.vacuum.completion_pct", "pg.progress.vacuum.completion_pct"},
		{"pg.progress.vacuum.completion_pct", "pg.progress.vacuum.completion_pct"},
		{"pg.os.", "os."},          // prefix query
		{"pg.cache.", "pg.cache."}, // prefix query
		{"custom.metric", "custom.metric"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := Canonical(tt.in); got != tt.want {
			t.Errorf("Canonical(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestQualify(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"cache.hit_ratio", "pg.cache.hit_pct"},
		{"connections.utilization_pct", "pg.connections.utilization_pct"},
		{"pg.connections.total", "pg.connections.total"},
		{"os.cpu.user_pct", "os.cpu.user_pct"},
		{"cluster.etcd.member_count", "cluster.etcd.member_count"},
		{"pgpulse.cache.hit_ratio", "pg.cache.hit_pct"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := Qualify(tt.in); got != tt.want {
			t.Errorf("Qualify(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCatalogIsStandard(t *testing.T) {
	t.Parallel()
	segment := regexp.MustCompile(`^[a-z0-9][a-z0-9_]*$`)
	// Unit spellings the standard retired; see docs/metric-naming.md.
	retiredSuffixes := []string{"_sec", "_secs", "_per_sec", "_percent", "_millis", "_time"}

	if !sort.StringsAreSorted(catalog) {
		t.Error("catalog is not sorted")
	}
	seen := map[string]bool{}
	for _, key := range catalog {
		if seen[key] {
			t.Errorf("%s: listed twice", key)
		}
		seen[key] = true
		if !HasTier(key) {
			t.Errorf("%s: no tier prefix (pg., os., cluster.)", key)
		}
		for _, s := range strings.Split(key, ".") {
			if !segment.MatchString(s) {
				t.Errorf("%s: segment %q is not lowercase snake_case", key, s)
			}
		}
		for _, suffix := range retiredSuffixes {
			if strings.HasSuffix(key, suffix) {
				t.Errorf("%s: ends in retired unit spelling %q", key, suffix)
			}
		}
		if got := Canonical(key); got != key {
			t.Errorf("%s: catalog key is itself retired (Canonical gives %s)", key, got)
		}
	}
	for old, current := range keyRenames {
		if !Known(current) {
			t.Errorf("rename %s -> %s: target is not in the catalog", old, current)
		}
		if Known(old) {
			t.Errorf("rename %s -> %s: retired key is still in the catalog", old, current)
		}
	}
}

// repoRoot walks up from the package directory to the directory with go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

// sourceFiles returns the non-test files under root with one of the extensions.
func sourceFiles(t *testing.T, root string, exts ...string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, "_test.go") || strings.Contains(name, ".test.") {
			return nil
		}
		for _, ext := range exts {
			if strings.HasSuffix(name, ext) {
				files = append(files, path)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestCollectorKeysMatchCatalog compares the key literals in the collector
// sources with the catalog, in both directions. Collectors that embed Base
// write keys without the pg. prefix, so a literal with no tier gets pg.
func TestCollectorKeysMatchCatalog(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	literal := regexp.MustCompile(`"([a-z][a-z0-9_]*(?:\.[a-z0-9_]+)+)"`)
	// Dotted literals in collector sources that are not metric keys.
	notKeys := map[string]bool{
		"pg_stat_statements.max":   true, // GUC name
		"pg_stat_statements.track": true, // GUC name
	}

	files := sourceFiles(t, filepath.Join(root, "internal", "collector"), ".go")
	files = append(files, filepath.Join(root, "internal", "orchestrator", "db_runner.go"))

	found := map[string]bool{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
			key := m[1]
			if notKeys[key] {
				continue
			}
			if !HasTier(key) {
				key = "pg." + key
			}
			found[key] = true
		}
	}
	for key := range found {
		if !Known(key) {
			t.Errorf("collector source has %s, which is not in the catalog", key)
		}
	}
	for _, key := range catalog {
		if !found[key] {
			t.Errorf("catalog has %s, which no collector source mentions", key)
		}
	}
}

// TestConsumersUseKnownKeys checks every metric key literal outside the
// collectors (API, alert rules, remediation, RCA, playbooks, ML, forecast and
// the frontend) against the catalog. A literal that ends in a dot is a prefix
// query and must match at least one key.
func TestConsumersUseKnownKeys(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	literal := regexp.MustCompile("[\"'`]((?:pg|os|cluster)\\.[a-z0-9_]+(?:\\.[a-z0-9_]+)*\\.?)[\"'`]")

	// Keys that are not stored, with the reason each is allowed.
	notStored := map[string]string{
		"pg.test":                        "placeholder rule of the test-notification endpoint",
		"pg.statements.regression":       "synthetic RCA signal from internal/rca/statement_source.go",
		"pg.statements.new_query":        "synthetic RCA signal from internal/rca/statement_source.go",
		"pg.wal.spike_ratio":             "builtin alert rule shipped disabled until a collector emits it",
		"pg.statements.regression_ratio": "builtin alert rule shipped disabled until a collector emits it",
		"pg.disk.days_remaining":         "builtin alert rule shipped disabled until a collector emits it",
	}
	skipDirs := []string{
		filepath.Join("internal", "collector"),
		filepath.Join("internal", "metrickey"),
		filepath.Join("internal", "storage", "migrations"),
	}

	files := sourceFiles(t, filepath.Join(root, "internal"), ".go")
	files = append(files, sourceFiles(t, filepath.Join(root, "cmd"), ".go")...)
	files = append(files, sourceFiles(t, filepath.Join(root, "web", "src"), ".ts", ".tsx")...)

	for _, f := range files {
		rel, err := filepath.Rel(root, f)
		if err != nil {
			t.Fatal(err)
		}
		skip := false
		for _, d := range skipDirs {
			if strings.HasPrefix(rel, d+string(filepath.Separator)) {
				skip = true
			}
		}
		if skip {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
			key := m[1]
			if _, ok := notStored[key]; ok {
				continue
			}
			if strings.HasSuffix(key, ".") {
				if !KnownPrefix(key) {
					t.Errorf("%s: prefix %q matches no stored metric key", rel, key)
				}
				continue
			}
			if !Known(key) {
				t.Errorf("%s: %q is not a stored metric key", rel, key)
			}
		}
	}
}

// TestMigrationMatchesRenames keeps the storage migration and the rename table
// in step: every whole-key rename must appear in the migration as a pair.
func TestMigrationMatchesRenames(t *testing.T) {
	t.Parallel()
	path := filepath.Join(repoRoot(t), "internal", "storage", "migrations", "022_metric_naming_units.sql")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pair := regexp.MustCompile(`\('([a-z0-9_.]+)',\s+'([a-z0-9_.]+)'\)`)
	inSQL := map[string]string{}
	for _, m := range pair.FindAllStringSubmatch(string(src), -1) {
		inSQL[m[1]] = m[2]
	}
	for old, current := range keyRenames {
		if inSQL[old] != current {
			t.Errorf("migration 022 maps %s to %q, rename table says %q", old, inSQL[old], current)
		}
	}
	for old, current := range inSQL {
		if keyRenames[old] != current {
			t.Errorf("migration 022 renames %s to %s, which the rename table does not have", old, current)
		}
	}
}

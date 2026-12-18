package orchestrator

import (
	"strings"
	"testing"
)

const (
	kvDSN  = "host=db.internal port=5432 user=pgpulse_monitor password=monpw dbname=postgres sslmode=prefer"
	urlDSN = "postgres://pgpulse_monitor:monpw@db.internal:5432/postgres?sslmode=prefer"
)

// Names that added connection keywords to a keyword/value DSN when the DSN
// text was edited (review finding 3.3). Each must end up as a database name
// and nothing else.
var injectionNames = []string{
	"x host=203.0.113.7 port=6543 sslmode=disable",
	"x host=203.0.113.7",
	"x sslmode=disable",
	"x password=other",
	"x user=postgres",
	"x options=-csearch_path=evil",
	"x sslrootcert=/tmp/ca.pem",
	"x' host=203.0.113.7 '",
	`x\ host=203.0.113.7`,
	"app?sslmode=disable",
	"app&host=203.0.113.7",
	"app/../other",
	"app#frag",
	"my db",
	"имя",
}

func TestConnConfigForDB_NameIsOnlyEverADatabaseName(t *testing.T) {
	for _, dsn := range []string{kvDSN, urlDSN} {
		base, err := connConfigForDB(dsn, "postgres")
		if err != nil {
			t.Fatalf("base config: %v", err)
		}
		for _, name := range injectionNames {
			cfg, err := connConfigForDB(dsn, name)
			if err != nil {
				t.Errorf("dsn %q name %q: %v", dsn, name, err)
				continue
			}
			if cfg.Database != name {
				t.Errorf("name %q: Database = %q, want the name unchanged", name, cfg.Database)
			}
			if cfg.Host != "db.internal" || cfg.Port != 5432 {
				t.Errorf("name %q: connects to %s:%d, want db.internal:5432", name, cfg.Host, cfg.Port)
			}
			if cfg.User != "pgpulse_monitor" || cfg.Password != "monpw" {
				t.Errorf("name %q: user/password changed to %q/%q", name, cfg.User, cfg.Password)
			}
			if (cfg.TLSConfig == nil) != (base.TLSConfig == nil) || len(cfg.Fallbacks) != len(base.Fallbacks) {
				t.Errorf("name %q: TLS or fallback settings differ from the stored DSN", name)
			}
			if len(cfg.RuntimeParams) != len(base.RuntimeParams) {
				t.Errorf("name %q: runtime params = %v, want %v", name, cfg.RuntimeParams, base.RuntimeParams)
			}
			for _, fb := range cfg.Fallbacks {
				if fb.Host != "db.internal" {
					t.Errorf("name %q: fallback host %q", name, fb.Host)
				}
			}
		}
	}
}

func TestPoolConfigForDB_NameIsOnlyEverADatabaseName(t *testing.T) {
	for _, dsn := range []string{kvDSN, urlDSN} {
		for _, name := range injectionNames {
			cfg, err := poolConfigForDB(dsn, name)
			if err != nil {
				t.Errorf("dsn %q name %q: %v", dsn, name, err)
				continue
			}
			cc := cfg.ConnConfig
			if cc.Database != name || cc.Host != "db.internal" || cc.Port != 5432 || cc.Password != "monpw" {
				t.Errorf("name %q: got db %q at %s:%d", name, cc.Database, cc.Host, cc.Port)
			}
		}
	}
}

func TestConnConfigForDB_DSNWithoutDBName(t *testing.T) {
	cfg, err := connConfigForDB("host=db.internal user=u password=p", "app")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database != "app" || cfg.Host != "db.internal" {
		t.Errorf("got db %q at %s", cfg.Database, cfg.Host)
	}
}

func TestConnConfigForDB_RejectsImpossibleNames(t *testing.T) {
	for _, name := range []string{"", "a\x00b", strings.Repeat("a", 64)} {
		if _, err := connConfigForDB(kvDSN, name); err == nil {
			t.Errorf("connConfigForDB(%q) = nil error, want refusal", name)
		}
		if _, err := poolConfigForDB(kvDSN, name); err == nil {
			t.Errorf("poolConfigForDB(%q) = nil error, want refusal", name)
		}
	}
	if _, err := connConfigForDB(kvDSN, strings.Repeat("a", 63)); err != nil {
		t.Errorf("63-byte name refused: %v", err)
	}
}

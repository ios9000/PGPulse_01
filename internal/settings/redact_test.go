package settings

import (
	"regexp"
	"strings"
	"testing"
)

var testRedactor = NewRedactor([]byte("0123456789abcdef0123456789abcdef"))

func TestRedact_SecretSettingsAreWithheld(t *testing.T) {
	values := map[string]string{
		"primary_conninfo":        "host=primary user=repl password=ReplSecret1",
		"ssl_passphrase_command":  "echo MyKeyPassphrase",
		"archive_command":         "AWS_SECRET_ACCESS_KEY=abc123 wal-g wal-push %p",
		"restore_command":         "sshpass -p hunter2 scp backup:/wal/%f %p",
		"archive_cleanup_command": "pg_archivecleanup /mnt/secret-path %r",
		"recovery_end_command":    "curl -H 'Authorization: Bearer tok123' https://hook",
	}
	format := regexp.MustCompile(`^<redacted [0-9a-f]{16}>$`)
	for name, value := range values {
		got := testRedactor.Redact(name, value)
		if !format.MatchString(got) {
			t.Errorf("Redact(%s) = %q, want <redacted FINGERPRINT>", name, got)
		}
		for _, secret := range []string{"ReplSecret1", "MyKeyPassphrase", "abc123", "hunter2", "secret-path", "tok123", "primary", "repl"} {
			if strings.Contains(got, secret) {
				t.Errorf("Redact(%s) leaks %q: %q", name, secret, got)
			}
		}
		if !IsSecretSetting(name) {
			t.Errorf("IsSecretSetting(%s) = false", name)
		}
	}
}

func TestRedact_EmptySecretSettingStaysEmpty(t *testing.T) {
	// An unset archive_command is useful to see and holds no secret.
	if got := testRedactor.Redact("archive_command", ""); got != "" {
		t.Errorf("Redact(archive_command, \"\") = %q, want empty", got)
	}
}

func TestRedact_OrdinarySettingsAreUnchanged(t *testing.T) {
	for name, value := range map[string]string{
		"shared_buffers":           "16384",
		"max_connections":          "100",
		"shared_preload_libraries": "pg_stat_statements,timescaledb",
		"log_line_prefix":          "%m [%p] %q%u@%d ",
		"search_path":              `"$user", public`,
		"password_encryption":      "scram-sha-256",
		"ssl_cert_file":            "server.crt",
		"unix_socket_directories":  "/var/run/postgresql",
		"archive_mode":             "on",
	} {
		if got := testRedactor.Redact(name, value); got != value {
			t.Errorf("Redact(%s, %q) = %q, want unchanged", name, value, got)
		}
	}
}

func TestRedact_PasswordsInsideOtherValuesAreMasked(t *testing.T) {
	tests := []struct {
		value  string
		secret string
		keep   string
	}{
		{"host=h user=u password=TopSecret9 dbname=d", "TopSecret9", "host=h user=u password=<redacted> dbname=d"},
		{"host=h PASSWORD = 'two words' dbname=d", "two words", "host=h PASSWORD = <redacted> dbname=d"},
		{`host=h password="q\"x" port=1`, `q\"x`, "host=h password=<redacted> port=1"},
		{"sslpassword=KeyPass1 host=h", "KeyPass1", "sslpassword=<redacted> host=h"},
		{"passwd=abc", "abc", "passwd=<redacted>"},
		{"postgres://repl:UriSecret7@primary:5432/db", "UriSecret7", "postgres://repl:<redacted>@primary:5432/db"},
	}
	for _, tt := range tests {
		got := testRedactor.Redact("some_extension.conninfo", tt.value)
		if strings.Contains(got, tt.secret) {
			t.Errorf("Redact(%q) leaks the password: %q", tt.value, got)
		}
		if !strings.HasPrefix(got, tt.keep+" <redacted ") {
			t.Errorf("Redact(%q) = %q, want it to start with %q and a fingerprint", tt.value, got, tt.keep)
		}
	}
}

func TestRedact_FingerprintShowsChangeNotValue(t *testing.T) {
	a := testRedactor.Redact("primary_conninfo", "host=p user=repl password=one")
	b := testRedactor.Redact("primary_conninfo", "host=p user=repl password=two")
	again := testRedactor.Redact("primary_conninfo", "host=p user=repl password=one")
	if a == b {
		t.Error("different values give the same fingerprint")
	}
	if a != again {
		t.Error("the same value gives different fingerprints")
	}
	// The same text under another setting name must not be linkable.
	if c := testRedactor.Redact("restore_command", "host=p user=repl password=one"); c == a {
		t.Error("fingerprint does not depend on the setting name")
	}
	// Another deployment's key gives another fingerprint.
	other := NewRedactor([]byte("another-key-another-key-another-"))
	if d := other.Redact("primary_conninfo", "host=p user=repl password=one"); d == a {
		t.Error("fingerprint does not depend on the key")
	}
	// A password-only change inside an ordinary setting still shows.
	x := testRedactor.Redact("ext.conninfo", "host=h password=one")
	y := testRedactor.Redact("ext.conninfo", "host=h password=two")
	if x == y {
		t.Error("masked values hide a password change")
	}
}

func TestRedact_IsIdempotent(t *testing.T) {
	for name, value := range map[string]string{
		"primary_conninfo": "host=primary user=repl password=ReplSecret1",
		"ext.conninfo":     "host=h password=TopSecret9 dbname=d",
		"ext.uri":          "postgres://repl:UriSecret7@primary/db",
		"shared_buffers":   "16384",
	} {
		once := testRedactor.Redact(name, value)
		twice := testRedactor.Redact(name, once)
		if once != twice {
			t.Errorf("%s: redacting twice changed the value: %q then %q", name, once, twice)
		}
	}
}

func TestRedactSettings_AndDiff(t *testing.T) {
	older := map[string]SettingValue{
		"primary_conninfo": {Setting: "host=p password=one"},
		"archive_command":  {Setting: "cp %p /a/%f"},
		"work_mem":         {Setting: "4096", Unit: "kB"},
	}
	newer := map[string]SettingValue{
		"primary_conninfo": {Setting: "host=p password=two"},
		"archive_command":  {Setting: "cp %p /a/%f"},
		"work_mem":         {Setting: "4096", Unit: "kB"},
	}
	if !testRedactor.RedactSettings(older) || !testRedactor.RedactSettings(newer) {
		t.Fatal("RedactSettings reported no change")
	}
	if testRedactor.RedactSettings(older) {
		t.Error("RedactSettings reported a change on an already redacted map")
	}
	if older["work_mem"].Setting != "4096" || older["work_mem"].Unit != "kB" {
		t.Errorf("ordinary setting changed: %+v", older["work_mem"])
	}
	diff := DiffSnapshots(older, newer)
	if len(diff.Changed) != 1 || diff.Changed[0].Name != "primary_conninfo" {
		t.Fatalf("diff.Changed = %+v, want only primary_conninfo", diff.Changed)
	}
	c := diff.Changed[0]
	if strings.Contains(c.OldValue+c.NewValue, "password") || strings.Contains(c.OldValue+c.NewValue, "one") {
		t.Errorf("diff leaks the value: %+v", c)
	}
}

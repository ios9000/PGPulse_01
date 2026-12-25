package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

func TestValidateInstanceDSN_Accepts(t *testing.T) {
	tests := []struct {
		name     string
		dsn      string
		wantDSN  string
		wantHost string
		wantPort int
	}{
		{"url", "postgres://mon:s3cret@db1.example.com:5433/app?sslmode=require",
			"postgres://mon:s3cret@db1.example.com:5433/app?sslmode=require", "db1.example.com", 5433},
		{"url default port", "postgresql://mon@10.0.0.5/postgres",
			"postgres://mon@10.0.0.5:5432/postgres?password=", "10.0.0.5", 5432},
		{"url ipv6", "postgres://mon:pw@[::1]:5432/postgres",
			"postgres://mon:pw@[::1]:5432/postgres", "::1", 5432},
		{"keyword value", "host=db1 port=6432 user=mon password='a b\\'c' dbname=app sslmode=verify-full",
			"postgres://mon:a%20b%27c@db1:6432/app?sslmode=verify-full", "db1", 6432},
		{"keyword value spaces around equals", "host = db1 user = mon",
			"postgres://mon@db1:5432/?password=", "db1", 5432},
		{"url query overrides", "postgres://mon@db1/app?port=7000&dbname=other",
			"postgres://mon@db1:7000/other?password=", "db1", 7000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateInstanceDSN(tt.dsn, false)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.DSN != tt.wantDSN || got.Host != tt.wantHost || got.Port != tt.wantPort {
				t.Errorf("got %+v, want dsn=%q host=%q port=%d", got, tt.wantDSN, tt.wantHost, tt.wantPort)
			}
			// The canonical form must mean the same thing to the driver.
			cfg, err := pgx.ParseConfig(got.DSN)
			if err != nil {
				t.Fatalf("canonical DSN does not parse: %v", err)
			}
			if cfg.Host != tt.wantHost || int(cfg.Port) != tt.wantPort {
				t.Errorf("driver reads host=%q port=%d", cfg.Host, cfg.Port)
			}
		})
	}
}

func TestValidateInstanceDSN_Rejects(t *testing.T) {
	// A file that must never be opened or reported on.
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		dsn     string
		wantMsg string
	}{
		{"empty", "  ", "required"},
		{"unix socket kv", "host=/tmp/pgsec user=postgres", "Unix-socket"},
		{"unix socket url query", "postgres://postgres@/postgres?host=/var/run/postgresql", "Unix-socket"},
		{"unix socket url encoded", "postgres://postgres@%2Ftmp%2Fpgsec/postgres", "not a valid postgres:// URL"},
		{"abstract socket", "host=@pg user=postgres", "Unix-socket"},
		{"windows socket path", `host='C:\pg' user=postgres`, "Unix-socket"},
		{"no host falls back to a local socket", "user=postgres dbname=postgres", "host is required"},
		{"no host url", "postgres:///postgres?user=postgres", "host is required"},
		{"sslrootcert existing file", "host=db1 user=u sslmode=verify-full sslrootcert=" + secret, "not allowed"},
		{"sslrootcert missing file", "postgres://u@db1/x?sslmode=verify-full&sslrootcert=/nonexistent", "not allowed"},
		{"sslcert", "host=db1 user=u sslcert=/etc/passwd sslkey=/etc/passwd", "not allowed"},
		{"passfile", "host=db1 user=u passfile=/etc/passwd", "not allowed"},
		{"service", "service=local", "not allowed"},
		{"servicefile", "host=db1 user=u servicefile=/etc/passwd", "not allowed"},
		{"hostaddr", "host=db1 hostaddr=127.0.0.1 user=u", "not allowed"},
		{"options", "postgres://u@db1/x?options=-c%20search_path%3Dx", "not allowed"},
		{"target_session_attrs", "host=db1 user=u target_session_attrs=read-write", "not allowed"},
		{"multi host kv", "host=a,b user=u", "multiple hosts"},
		{"multi host url", "postgres://u@a:5432,b:5432/x", "multiple hosts"},
		{"bad port", "host=db1 port=99999 user=u", "port"},
		{"bad sslmode", "host=db1 user=u sslmode=bogus", "sslmode"},
		{"no user", "host=db1", "user is required"},
		{"bad host", "host=db1/../x user=u", "host is not a valid"},
		{"duplicate keyword", "host=db1 host=/tmp user=u", "more than once"},
		{"duplicate query keyword", "postgres://u@db1/x?host=a&host=/tmp", "more than once"},
		{"other scheme", "mysql://u@db1/x", "postgres:// URL or keyword=value"},
		{"garbage", "not a dsn", "postgres:// URL or keyword=value"},
		{"control characters", "host=db1 user=u\x00", "control characters"},
		{"too long", "host=db1 user=" + strings.Repeat("a", maxDSNLength), "too long"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := validateInstanceDSN(tt.dsn, false)
			if err == nil {
				t.Fatal("expected an error")
			}
			var de *dsnError
			if !errors.As(err, &de) {
				t.Fatalf("error is %T, want *dsnError", err)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not contain %q", err, tt.wantMsg)
			}
			for _, leak := range []string{"no such file", "cert pool", "permission denied", secret} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error %q leaks %q", err, leak)
				}
			}
		})
	}
}

func TestValidateInstanceDSN_UnixSocketsWhenAllowed(t *testing.T) {
	got, err := validateInstanceDSN("host=/var/run/postgresql port=5433 user=mon dbname=app", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg, err := pgx.ParseConfig(got.DSN)
	if err != nil {
		t.Fatalf("canonical DSN does not parse: %v", err)
	}
	if cfg.Host != "/var/run/postgresql" || cfg.Port != 5433 || cfg.Database != "app" || cfg.User != "mon" {
		t.Errorf("driver reads host=%q port=%d db=%q user=%q", cfg.Host, cfg.Port, cfg.Database, cfg.User)
	}
}

// A DSN without a password must not pick up PGPASSWORD (or PGHOST) from the
// PGPulse process environment.
func TestValidateInstanceDSN_IgnoresProcessEnvironment(t *testing.T) {
	t.Setenv("PGPASSWORD", "metadata-db-secret")
	t.Setenv("PGHOST", "/var/run/postgresql")
	got, err := validateInstanceDSN("host=db1 user=mon", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg, err := pgx.ParseConfig(got.DSN)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != "" || cfg.Host != "db1" {
		t.Errorf("driver reads host=%q password=%q", cfg.Host, cfg.Password)
	}
	// The canonical form must survive being validated again (instance update).
	again, err := validateInstanceDSN(got.DSN, false)
	if err != nil || again.DSN != got.DSN {
		t.Errorf("re-validating %q gave %q, %v", got.DSN, again.DSN, err)
	}
}

func TestClassifyConnectError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, connTestOK},
		{"refused", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, connTestUnreachable},
		{"dns", &net.DNSError{Err: "no such host", Name: "x"}, connTestUnreachable},
		{"timeout", context.DeadlineExceeded, connTestUnreachable},
		{"bad password", &pgconn.PgError{Code: "28P01"}, connTestAuthFailed},
		{"pg_hba", &pgconn.PgError{Code: "28000"}, connTestAuthFailed},
		{"unknown database", &pgconn.PgError{Code: "3D000"}, connTestAuthFailed},
		{"too many connections", &pgconn.PgError{Code: "53300"}, connTestFailed},
		{"tls refused", errors.New("server refused TLS connection"), connTestTLSFailed},
		{"x509", errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"),
			connTestTLSFailed},
		{"other", errors.New("something else"), connTestFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyConnectError(tt.err); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStatementErrorMessage(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "42601", Message: `syntax error at or near "x"`}
	if got := statementErrorMessage(pgErr, "fallback"); got != `syntax error at or near "x" (SQLSTATE 42601)` {
		t.Errorf("PgError: got %q", got)
	}
	own := errors.New("multi-statement SQL is forbidden")
	if got := statementErrorMessage(own, "fallback"); got != own.Error() {
		t.Errorf("own error: got %q", got)
	}
	wrapped := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	for _, err := range []error{wrapped, errors.Join(wrapped), context.DeadlineExceeded} {
		if got := statementErrorMessage(err, "fallback"); got != "fallback" {
			t.Errorf("%T: got %q, want fallback", err, got)
		}
	}
}

// --- handler tests ---

type fakeInstanceStore struct {
	recs      map[string]storage.InstanceRecord
	createErr error
}

func newFakeInstanceStore() *fakeInstanceStore {
	return &fakeInstanceStore{recs: map[string]storage.InstanceRecord{}}
}

func (f *fakeInstanceStore) List(context.Context) ([]storage.InstanceRecord, error) { return nil, nil }
func (f *fakeInstanceStore) Get(_ context.Context, id string) (*storage.InstanceRecord, error) {
	r, ok := f.recs[id]
	if !ok {
		return nil, nil
	}
	return &r, nil
}
func (f *fakeInstanceStore) Create(_ context.Context, rec storage.InstanceRecord) (*storage.InstanceRecord, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.recs[rec.ID] = rec
	return &rec, nil
}
func (f *fakeInstanceStore) Update(_ context.Context, rec storage.InstanceRecord) (*storage.InstanceRecord, error) {
	f.recs[rec.ID] = rec
	return &rec, nil
}
func (f *fakeInstanceStore) Delete(context.Context, string) error               { return nil }
func (f *fakeInstanceStore) Seed(context.Context, storage.InstanceRecord) error { return nil }

func newDSNTestServer(store storage.InstanceStore) *APIServer {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(config.Config{}, &mockStore{}, &mockPinger{}, nil, nil, logger,
		nil, nil, nil, nil, store, false, 0, auth.AuthDisabled)
}

func withID(r *http.Request, id string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func TestInstanceHandlers_RejectUnsafeDSN(t *testing.T) {
	store := newFakeInstanceStore()
	store.recs["a"] = storage.InstanceRecord{ID: "a", DSN: "postgres://u@db1:5432/x", Host: "db1", Port: 5432}
	s := newDSNTestServer(store)
	bad := `{"id":"b","dsn":"host=/tmp/pgsec user=postgres"}`

	t.Run("create", func(t *testing.T) {
		w := httptest.NewRecorder()
		s.handleCreateInstance(w, httptest.NewRequest(http.MethodPost, "/instances", strings.NewReader(bad)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_dsn") {
			t.Fatalf("status %d body %s", w.Code, w.Body)
		}
		if _, ok := store.recs["b"]; ok {
			t.Error("instance was stored")
		}
	})
	t.Run("update", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := withID(httptest.NewRequest(http.MethodPut, "/instances/a", strings.NewReader(bad)), "a")
		s.handleUpdateInstance(w, r)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_dsn") {
			t.Fatalf("status %d body %s", w.Code, w.Body)
		}
		if store.recs["a"].DSN != "postgres://u@db1:5432/x" {
			t.Errorf("stored DSN changed to %q", store.recs["a"].DSN)
		}
	})
	t.Run("test", func(t *testing.T) {
		w := httptest.NewRecorder()
		body := `{"dsn":"host=127.0.0.1 user=u sslmode=verify-full sslrootcert=/etc/passwd"}`
		s.handleTestConnection(w, withID(httptest.NewRequest(http.MethodPost, "/instances/a/test",
			strings.NewReader(body)), "a"))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_dsn") {
			t.Fatalf("status %d body %s", w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "cert pool") {
			t.Errorf("body leaks the driver error: %s", w.Body)
		}
	})
	t.Run("import", func(t *testing.T) {
		csv := "c,C,host=/tmp/pgsec user=postgres\nd,D,postgres://u:p@db2/x?passfile=/etc/passwd\n" +
			"e,E,postgres://u:p@db3:5433/x\n"
		w := httptest.NewRecorder()
		s.handleBulkImport(w, httptest.NewRequest(http.MethodPost, "/instances/bulk", strings.NewReader(csv)))
		var resp struct {
			Data struct {
				Imported int      `json:"imported"`
				Skipped  int      `json:"skipped"`
				Errors   []string `json:"errors"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.Imported != 1 || resp.Data.Skipped != 2 {
			t.Fatalf("imported %d skipped %d: %v", resp.Data.Imported, resp.Data.Skipped, resp.Data.Errors)
		}
		if _, ok := store.recs["c"]; ok {
			t.Error("socket instance was stored")
		}
		if got := store.recs["e"]; got.DSN != "postgres://u:p@db3:5433/x" || got.Host != "db3" || got.Port != 5433 {
			t.Errorf("stored %+v", got)
		}
	})
}

func TestCreateInstance_StoresCanonicalDSN(t *testing.T) {
	store := newFakeInstanceStore()
	s := newDSNTestServer(store)
	body := `{"id":"a","dsn":"host=db1 port=6432 user=mon password=pw dbname=app"}`
	w := httptest.NewRecorder()
	s.handleCreateInstance(w, httptest.NewRequest(http.MethodPost, "/instances", strings.NewReader(body)))
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	got := store.recs["a"]
	if got.DSN != "postgres://mon:pw@db1:6432/app" || got.Host != "db1" || got.Port != 6432 {
		t.Errorf("stored %+v", got)
	}
	if strings.Contains(w.Body.String(), "pw@") {
		t.Errorf("response shows the password: %s", w.Body)
	}
}

func TestBulkImport_StoreErrorIsGeneric(t *testing.T) {
	store := newFakeInstanceStore()
	store.createErr = errors.New(`ERROR: null value in column "name" of relation "instances" (SQLSTATE 23502)`)
	s := newDSNTestServer(store)
	w := httptest.NewRecorder()
	s.handleBulkImport(w, httptest.NewRequest(http.MethodPost, "/instances/bulk",
		strings.NewReader("a,A,postgres://u@db1/x\n")))
	if strings.Contains(w.Body.String(), "relation") || strings.Contains(w.Body.String(), "SQLSTATE") {
		t.Errorf("body leaks the store error: %s", w.Body)
	}
	if !strings.Contains(w.Body.String(), "could not be saved") {
		t.Errorf("body: %s", w.Body)
	}
}

// TestTestConnection_ReturnsCategoryOnly points the test endpoint at a closed
// local port and checks that the answer is a category, not the dial error.
func TestTestConnection_ReturnsCategoryOnly(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	s := newDSNTestServer(newFakeInstanceStore())
	var body bytes.Buffer
	_ = json.NewEncoder(&body).Encode(map[string]string{
		"dsn": "postgres://u:p@127.0.0.1:" + itoa(port) + "/x?sslmode=disable",
	})
	w := httptest.NewRecorder()
	s.handleTestConnection(w, withID(httptest.NewRequest(http.MethodPost, "/instances/a/test", &body), "a"))

	var resp struct {
		Data struct {
			Success  bool   `json:"success"`
			Category string `json:"category"`
			Error    string `json:"error"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Success || resp.Data.Category != connTestUnreachable {
		t.Fatalf("got %+v", resp.Data)
	}
	for _, leak := range []string{"dial", "refused", "127.0.0.1", "tcp"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("body leaks %q: %s", leak, w.Body)
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

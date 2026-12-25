package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

// countingInstanceStore records how many instances were created.
type countingInstanceStore struct {
	storage.InstanceStore
	created int
}

func (c *countingInstanceStore) Create(_ context.Context, rec storage.InstanceRecord) (*storage.InstanceRecord, error) {
	c.created++
	return &rec, nil
}

func newLimitTestServer(server config.ServerConfig) (*APIServer, *countingInstanceStore) {
	cfg := config.Config{Server: server, Auth: config.AuthConfig{Enabled: false}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(cfg, &mockStore{}, &mockPinger{}, nil, nil, logger, nil, nil, nil, nil, nil, false, 0, auth.AuthDisabled)
	store := &countingInstanceStore{}
	s.instanceStore = store
	return s, store
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not a JSON error envelope: %v: %s", err, rec.Body.String())
	}
	return resp.Error.Code
}

// chunked hides the body length, as a client using chunked encoding does.
func chunked(body string) io.Reader {
	return struct{ io.Reader }{strings.NewReader(body)}
}

func TestBodyLimit_JSONRoutes(t *testing.T) {
	s, store := newLimitTestServer(config.ServerConfig{MaxBodyBytes: 256})
	h := s.Routes()

	small := `{"id":"a","name":"a","dsn":"postgres://u@db.example/postgres"}`
	large := `{"id":"a","name":"` + strings.Repeat("x", 1024) + `","dsn":"postgres://u@db.example/postgres"}`

	tests := []struct {
		name       string
		body       io.Reader
		wantStatus int
	}{
		{name: "under the limit", body: strings.NewReader(small), wantStatus: http.StatusCreated},
		{name: "declared length over the limit", body: strings.NewReader(large), wantStatus: http.StatusRequestEntityTooLarge},
		{name: "chunked body over the limit", body: chunked(large), wantStatus: http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store.created = 0
			req := httptest.NewRequest(http.MethodPost, "/api/v1/instances", tt.body)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusRequestEntityTooLarge {
				if code := errorCode(t, rec); code != "body_too_large" {
					t.Errorf("error code = %q, want body_too_large", code)
				}
				if store.created != 0 {
					t.Errorf("an oversized request created %d instances", store.created)
				}
			}
		})
	}
}

func TestBodyLimit_DefaultIsOneMiB(t *testing.T) {
	s, _ := newLimitTestServer(config.ServerConfig{})
	h := s.Routes()

	body := `{"dsn":"` + strings.Repeat("x", config.DefaultMaxBodyBytes) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/instances", chunked(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}

func csvRows(n int, pad int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "inst-%d,%s,postgres://u@db%d.example/postgres\n", i, strings.Repeat("n", pad), i)
	}
	return b.String()
}

func TestBulkImport_Limits(t *testing.T) {
	s, store := newLimitTestServer(config.ServerConfig{
		MaxBodyBytes:           256,
		BulkImportMaxBodyBytes: 4096,
		BulkImportMaxRows:      10,
	})
	h := s.Routes()

	tests := []struct {
		name        string
		body        io.Reader
		wantStatus  int
		wantCode    string
		wantCreated int
	}{
		{
			name:        "larger than the JSON limit, within the import limit",
			body:        strings.NewReader(csvRows(10, 40)),
			wantStatus:  http.StatusOK,
			wantCreated: 10,
		},
		{
			name:       "one row over the cap imports nothing",
			body:       strings.NewReader(csvRows(11, 0)),
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCode:   "too_many_rows",
		},
		{
			name:       "declared length over the import limit",
			body:       strings.NewReader(csvRows(5, 2000)),
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCode:   "body_too_large",
		},
		{
			name:       "chunked body over the import limit imports nothing",
			body:       chunked(csvRows(5, 2000)),
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCode:   "body_too_large",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store.created = 0
			req := httptest.NewRequest(http.MethodPost, bulkImportPath, tt.body)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantCode != "" {
				if code := errorCode(t, rec); code != tt.wantCode {
					t.Errorf("error code = %q, want %q", code, tt.wantCode)
				}
			}
			if store.created != tt.wantCreated {
				t.Errorf("created %d instances, want %d", store.created, tt.wantCreated)
			}
		})
	}
}

func TestHSTS_OnlyWithTLS(t *testing.T) {
	tests := []struct {
		name   string
		server config.ServerConfig
		want   string
	}{
		{name: "plain HTTP", server: config.ServerConfig{}, want: ""},
		{name: "TLS", server: config.ServerConfig{TLSCert: "tls.crt", TLSKey: "tls.key"}, want: "max-age=31536000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newLimitTestServer(tt.server)
			rec := httptest.NewRecorder()
			s.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
			if got := rec.Header().Get("Strict-Transport-Security"); got != tt.want {
				t.Errorf("Strict-Transport-Security = %q, want %q", got, tt.want)
			}
		})
	}
}

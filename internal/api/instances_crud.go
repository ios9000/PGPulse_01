package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

// InstanceCRUDResponse is the JSON shape returned for instance CRUD operations.
type InstanceCRUDResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	DSN       string `json:"dsn"` // password masked
	Enabled   bool   `json:"enabled"`
	Source    string `json:"source"`
	MaxConns  int    `json:"max_conns"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// toInstanceCRUDResponse converts an InstanceRecord to an API response with masked DSN.
func toInstanceCRUDResponse(r storage.InstanceRecord) InstanceCRUDResponse {
	return InstanceCRUDResponse{
		ID:        r.ID,
		Name:      r.Name,
		Host:      r.Host,
		Port:      r.Port,
		DSN:       maskDSN(r.DSN),
		Enabled:   r.Enabled,
		Source:    r.Source,
		MaxConns:  r.MaxConns,
		CreatedAt: r.CreatedAt.Format(time.RFC3339),
		UpdatedAt: r.UpdatedAt.Format(time.RFC3339),
	}
}

// maskDSN hides the password in a postgres:// URL DSN.
// Key=value DSNs have their password field masked.
func maskDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		// Try key=value format: mask the password= part.
		if strings.Contains(dsn, "password=") {
			parts := strings.Fields(dsn)
			for i, p := range parts {
				if strings.HasPrefix(p, "password=") {
					parts[i] = "password=*****"
				}
			}
			return strings.Join(parts, " ")
		}
		return dsn
	}

	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(u.User.Username(), "*****")
		}
	}
	return u.String()
}

// createInstanceRequest is the JSON body for creating an instance.
type createInstanceRequest struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	DSN      string `json:"dsn"`
	Enabled  *bool  `json:"enabled"`
	MaxConns int    `json:"max_conns"`
}

func (s *APIServer) handleCreateInstance(w http.ResponseWriter, r *http.Request) {
	if s.instanceStore == nil {
		writeError(w, http.StatusServiceUnavailable, "no_store", "instance store not available")
		return
	}

	var req createInstanceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}

	if req.ID == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "id is required")
		return
	}
	if req.DSN == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "dsn is required")
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.MaxConns == 0 {
		req.MaxConns = 5
	}

	// The DSN holds a password and never goes into the audit trail.
	auditSet(r, "instance_id", req.ID)
	auditSet(r, "name", req.Name)
	auditSet(r, "enabled", enabled)

	dsn, err := validateInstanceDSN(req.DSN, s.serverCfg.AllowUnixSocketDSN)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_dsn", err.Error())
		return
	}
	auditSet(r, "host", dsn.Host)
	auditSet(r, "port", dsn.Port)

	rec := storage.InstanceRecord{
		ID:       req.ID,
		Name:     req.Name,
		DSN:      dsn.DSN,
		Host:     dsn.Host,
		Port:     dsn.Port,
		Enabled:  enabled,
		Source:   "manual",
		MaxConns: req.MaxConns,
	}

	created, err := s.instanceStore.Create(r.Context(), rec)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			writeError(w, http.StatusConflict, "duplicate", fmt.Sprintf("instance %q already exists", req.ID))
			return
		}
		s.logger.ErrorContext(r.Context(), "failed to create instance", "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "failed to create instance")
		return
	}

	writeJSON(w, http.StatusCreated, Envelope{Data: toInstanceCRUDResponse(*created)})
}

// updateInstanceRequest is the JSON body for updating an instance.
type updateInstanceRequest struct {
	Name     *string `json:"name"`
	DSN      *string `json:"dsn"`
	Enabled  *bool   `json:"enabled"`
	MaxConns *int    `json:"max_conns"`
}

func (s *APIServer) handleUpdateInstance(w http.ResponseWriter, r *http.Request) {
	if s.instanceStore == nil {
		writeError(w, http.StatusServiceUnavailable, "no_store", "instance store not available")
		return
	}

	id := chi.URLParam(r, "id")

	existing, err := s.instanceStore.Get(r.Context(), id)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to get instance for update", "id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "failed to get instance")
		return
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("instance %q not found", id))
		return
	}

	var req updateInstanceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}

	auditSet(r, "previous_host", existing.Host)
	auditSet(r, "previous_port", existing.Port)
	auditSet(r, "dsn_changed", req.DSN != nil && *req.DSN != existing.DSN)
	if req.Name != nil {
		auditSet(r, "name", *req.Name)
		existing.Name = *req.Name
	}
	if req.Enabled != nil {
		auditSet(r, "enabled", *req.Enabled)
	}
	if req.MaxConns != nil {
		auditSet(r, "max_conns", *req.MaxConns)
	}
	if req.DSN != nil {
		dsn, err := validateInstanceDSN(*req.DSN, s.serverCfg.AllowUnixSocketDSN)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_dsn", err.Error())
			return
		}
		existing.DSN, existing.Host, existing.Port = dsn.DSN, dsn.Host, dsn.Port
		auditSet(r, "host", existing.Host)
		auditSet(r, "port", existing.Port)
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	if req.MaxConns != nil {
		existing.MaxConns = *req.MaxConns
	}

	updated, err := s.instanceStore.Update(r.Context(), *existing)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to update instance", "id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "failed to update instance")
		return
	}

	writeJSON(w, http.StatusOK, Envelope{Data: toInstanceCRUDResponse(*updated)})
}

func (s *APIServer) handleDeleteInstance(w http.ResponseWriter, r *http.Request) {
	if s.instanceStore == nil {
		writeError(w, http.StatusServiceUnavailable, "no_store", "instance store not available")
		return
	}

	id := chi.URLParam(r, "id")

	if err := s.instanceStore.Delete(r.Context(), id); err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("instance %q not found", id))
			return
		}
		s.logger.ErrorContext(r.Context(), "failed to delete instance", "id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "failed to delete instance")
		return
	}

	writeJSON(w, http.StatusOK, Envelope{Data: map[string]string{"id": id, "status": "deleted"}})
}

// handleBulkImport accepts CSV with columns: id, name, dsn, enabled, max_conns.
// Skips rows with errors and returns a summary.
func (s *APIServer) handleBulkImport(w http.ResponseWriter, r *http.Request) {
	if s.instanceStore == nil {
		writeError(w, http.StatusServiceUnavailable, "no_store", "instance store not available")
		return
	}

	maxRows := s.serverCfg.BulkImportMaxRows
	if maxRows <= 0 {
		maxRows = config.DefaultBulkImportMaxRows
	}

	reader := csv.NewReader(r.Body)
	reader.TrimLeadingSpace = true

	var imported, skipped int
	var errors []string
	var importedIDs []string
	defer func() {
		auditSet(r, "imported_ids", importedIDs)
		auditSet(r, "skipped", skipped)
	}()

	// Read the whole file before creating anything, so a file over the row
	// cap or the body limit imports nothing.
	var records [][]string
	rows := 0
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		rows++
		if rows > maxRows {
			writeError(w, http.StatusRequestEntityTooLarge, "too_many_rows",
				fmt.Sprintf("bulk import accepts at most %d rows per request", maxRows))
			return
		}
		if err != nil {
			var parseErr *csv.ParseError
			if !stderrors.As(err, &parseErr) {
				// Not a malformed row: the body could not be read (cut off at
				// the size limit, or the client went away). The body-limit
				// middleware turns this 400 into a 413 when the limit was hit.
				writeError(w, http.StatusBadRequest, "bad_request", "could not read the request body")
				return
			}
			errors = append(errors, fmt.Sprintf("CSV parse error: %v", err))
			skipped++
			continue
		}
		records = append(records, record)
	}

	for _, record := range records {
		if len(record) < 3 {
			errors = append(errors, fmt.Sprintf("row needs at least 3 fields (id, name, dsn), got %d", len(record)))
			skipped++
			continue
		}

		id := strings.TrimSpace(record[0])
		name := strings.TrimSpace(record[1])
		dsn := strings.TrimSpace(record[2])

		if id == "" || dsn == "" {
			errors = append(errors, fmt.Sprintf("skipping row: id and dsn are required (id=%q)", id))
			skipped++
			continue
		}

		enabled := true
		if len(record) > 3 {
			if v := strings.TrimSpace(record[3]); v != "" {
				enabled, _ = strconv.ParseBool(v)
			}
		}

		maxConns := 5
		if len(record) > 4 {
			if v := strings.TrimSpace(record[4]); v != "" {
				if mc, err := strconv.Atoi(v); err == nil && mc > 0 {
					maxConns = mc
				}
			}
		}

		valid, err := validateInstanceDSN(dsn, s.serverCfg.AllowUnixSocketDSN)
		if err != nil {
			errors = append(errors, fmt.Sprintf("instance %q: %v", id, err))
			skipped++
			continue
		}

		rec := storage.InstanceRecord{
			ID:       id,
			Name:     name,
			DSN:      valid.DSN,
			Host:     valid.Host,
			Port:     valid.Port,
			Enabled:  enabled,
			Source:   "csv_import",
			MaxConns: maxConns,
		}

		if _, err := s.instanceStore.Create(r.Context(), rec); err != nil {
			reason := "could not be saved"
			if strings.Contains(err.Error(), "duplicate key") {
				reason = "already exists"
			}
			s.logger.WarnContext(r.Context(), "bulk import: failed to create instance", "id", id, "error", err)
			errors = append(errors, fmt.Sprintf("instance %q: %s", id, reason))
			skipped++
			continue
		}

		imported++
		importedIDs = append(importedIDs, id)
	}

	writeJSON(w, http.StatusOK, Envelope{
		Data: map[string]any{
			"imported": imported,
			"skipped":  skipped,
			"errors":   errors,
		},
	})
}

// handleTestConnection connects to an instance and runs SELECT version().
// A DSN in the body is validated like any other caller-supplied DSN; without
// one, the stored DSN of the instance in the path is used. The response
// carries an outcome category, never the driver's error text, so the endpoint
// cannot be used to read file-system or socket detail off the PGPulse host.
func (s *APIServer) handleTestConnection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DSN string `json:"dsn"`
	}

	var dsn string
	if err := json.NewDecoder(r.Body).Decode(&req); err == nil && req.DSN != "" {
		valid, err := validateInstanceDSN(req.DSN, s.serverCfg.AllowUnixSocketDSN)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_dsn", err.Error())
			return
		}
		dsn = valid.DSN
		auditSet(r, "host", valid.Host)
		auditSet(r, "port", valid.Port)
	} else {
		id := chi.URLParam(r, "id")
		if id == "" || s.instanceStore == nil {
			writeError(w, http.StatusBadRequest, "validation_error", "dsn is required")
			return
		}
		inst, err := s.instanceStore.Get(r.Context(), id)
		if err != nil || inst == nil {
			writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("instance %q not found", id))
			return
		}
		dsn = inst.DSN
		auditSet(r, "instance_id", id)
		auditSet(r, "host", inst.Host)
		auditSet(r, "port", inst.Port)
	}

	testCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	fail := func(stage string, err error) {
		category := classifyConnectError(err)
		reqID, _ := r.Context().Value(requestIDKey).(string)
		s.logger.WarnContext(r.Context(), "instance connection test failed",
			"stage", stage, "category", category, "request_id", reqID, "error", err)
		writeJSON(w, http.StatusOK, Envelope{
			Data: map[string]any{
				"success":  false,
				"category": category,
				"error":    connTestMessages[category],
			},
		})
	}

	conn, err := pgx.Connect(testCtx, dsn)
	if err != nil {
		fail("connect", err)
		return
	}
	defer func() { _ = conn.Close(context.Background()) }()

	var version string
	if err := conn.QueryRow(testCtx, "SELECT version()").Scan(&version); err != nil {
		fail("query", err)
		return
	}

	writeJSON(w, http.StatusOK, Envelope{
		Data: map[string]any{
			"success":  true,
			"category": connTestOK,
			"version":  version,
		},
	})
}

// parseKeyValueDSN extracts host and port from a keyword/value DSN string.
// Returns empty string and defaultPort if the DSN cannot be parsed.
func parseKeyValueDSN(dsn string, defaultPort int) (string, int) {
	var host string
	port := defaultPort
	for _, part := range strings.Fields(dsn) {
		if strings.HasPrefix(part, "host=") {
			host = strings.TrimPrefix(part, "host=")
		} else if strings.HasPrefix(part, "port=") {
			if p, err := strconv.Atoi(strings.TrimPrefix(part, "port=")); err == nil {
				port = p
			}
		}
	}
	return host, port
}

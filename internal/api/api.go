// Package api is the daemon's JSON HTTP interface, versioned under /api/v1
// (plan section 7). The Streamlit GUI is only a client of this API.
//
// Pipeline position: handlers read the engine's immutable Snapshot, the
// receiver's atomic counters, PulseStore (read lock), the alert evaluator
// (mutex) and the monitor status. No handler mutates aggregation state; the
// only write is PUT /api/v1/rules, which goes through the evaluator.
//
// Conventions: UTC RFC 3339 timestamps; explicit null for unavailable data;
// errors as {"code": ..., "message": ...} with 400 invalid input, 403
// non-loopback Host, 404 unknown record, 415 wrong content type, 503 backend
// unavailable.
//
// Local hardening (review decision 5): requests must carry a loopback Host
// header (blocks DNS rebinding), mutating requests must be
// application/json (blocks plain cross-site form posts), and no CORS headers
// are ever sent (so browsers refuse cross-origin reads).
package api

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pulsemetrics/internal/aggregate"
	"pulsemetrics/internal/alerts"
	"pulsemetrics/internal/config"
	"pulsemetrics/internal/monitor"
	"pulsemetrics/internal/receiver"
	"pulsemetrics/internal/store"
)

// Version is the daemon version reported by the API.
const Version = "3.0.0"

// maxBodyBytes bounds request bodies (only PUT /rules has one).
const maxBodyBytes = 64 << 10

// Deps are the components the API reads from. Interfaces are used where a
// test needs a fake.
type Deps struct {
	Engine    interface{ Snapshot() *aggregate.Snapshot }
	Receiver  interface{ Stats() receiver.Stats }
	Monitor   interface{ Status() monitor.Status }
	Store     *store.Store
	Alerts    *alerts.Evaluator
	Config    config.Config
	QueueLen  func() int
	BenchDir  string
	StartedAt time.Time
	Now       func() time.Time
}

// server holds Deps for the handler methods.
type server struct{ d Deps }

// Handler builds the routed, hardened http.Handler.
func Handler(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &server{d: d}
	mux := http.NewServeMux()
	// Go 1.22 method-and-path patterns: other methods get 405 automatically.
	// ROUTES — Each method and path selects one handler on the shared server.
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /api/v1/metrics", s.metrics)
	mux.HandleFunc("GET /api/v1/history", s.history)
	mux.HandleFunc("GET /api/v1/windows", s.windowList)
	mux.HandleFunc("GET /api/v1/windows/{id}", s.window)
	mux.HandleFunc("GET /api/v1/compare", s.compare)
	mux.HandleFunc("GET /api/v1/alerts", s.alertsList)
	mux.HandleFunc("GET /api/v1/rules", s.rulesGet)
	// WRITE — Replace the complete rule list through this PUT endpoint.
	mux.HandleFunc("PUT /api/v1/rules", s.rulesPut)
	mux.HandleFunc("GET /api/v1/benchmarks", s.benchmarks)
	mux.HandleFunc("GET /api/v1/cardinality", s.cardinality)
	mux.HandleFunc("GET /api/v1/config", s.configGet)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such route")
	})
	return hardening(mux)
}

// hardening applies the Host and Content-Type checks before routing.
func hardening(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// HOST — Reject requests addressed to non-loopback host names.
		if !loopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, "forbidden_host", "requests must use a loopback host name")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			// FORMAT — Requests that may write must declare a JSON content type.
			ct := r.Header.Get("Content-Type")
			if !strings.HasPrefix(ct, "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
				return
			}
			// LIMIT — Bound body reads before handing the request to a decoder.
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// loopbackHost accepts localhost, 127.0.0.0/8 and ::1, with or without port.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// writeJSON sends v with status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// STATUS — Send the HTTP status before encoding the response body.
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v) // the client went away; nothing useful to do
}

// apiError is the error envelope.
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError sends the error envelope.
func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, apiError{Code: errCode, Message: msg})
}

// queryParams are the common range/paging parameters.
type queryParams struct {
	from, to time.Time
	limit    int
	cursor   string
}

// parseRange reads from, to (RFC 3339), limit (1..1000) and cursor.
func parseRange(r *http.Request) (queryParams, error) {
	q := r.URL.Query()
	var p queryParams
	var err error
	// TIME — Parse the optional start and end bounds in RFC 3339 format.
	if v := q.Get("from"); v != "" {
		if p.from, err = time.Parse(time.RFC3339, v); err != nil {
			return p, errors.New("from must be an RFC 3339 time, e.g. 2026-11-28T10:00:00Z")
		}
	}
	if v := q.Get("to"); v != "" {
		if p.to, err = time.Parse(time.RFC3339, v); err != nil {
			return p, errors.New("to must be an RFC 3339 time")
		}
	}
	if !p.from.IsZero() && !p.to.IsZero() && p.to.Before(p.from) {
		return p, errors.New("to must not be before from")
	}
	p.limit = store.MaxQueryRecords
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		// PAGE — Reject invalid limits instead of returning an unbounded response.
		if err != nil || n < 1 || n > store.MaxQueryRecords {
			return p, errors.New("limit must be an integer from 1 to 1000")
		}
		p.limit = n
	}
	// CURSOR — The store interprets this opaque resume position.
	p.cursor = q.Get("cursor")
	return p, nil
}

// storeReady writes 503 and returns false when there is no store.
func (s *server) storeReady(w http.ResponseWriter) bool {
	// UNAVAILABLE — Return a structured failure when there is no open store.
	if s.d.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "PulseStore is not open")
		return false
	}
	return true
}

// storeError maps store errors to HTTP codes.
func storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		// STATUS — Distinguish a missing record from a failed disk read.
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case strings.Contains(err.Error(), "invalid cursor"):
		writeError(w, http.StatusBadRequest, "invalid_cursor", err.Error())
	default:
		writeError(w, http.StatusServiceUnavailable, "store_error", err.Error())
	}
}

// nullableString returns nil for "" so JSON shows null.
func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

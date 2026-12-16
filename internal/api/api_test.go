// API tests against a real engine (fake clock) and a real PulseStore in a
// temporary directory: routing, status codes, hardening, history gaps,
// comparison, rules and benchmark validation.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pulsemetrics/internal/aggregate"
	"pulsemetrics/internal/alerts"
	"pulsemetrics/internal/config"
	"pulsemetrics/internal/model"
	"pulsemetrics/internal/protocol"
	"pulsemetrics/internal/receiver"
	"pulsemetrics/internal/store"
)

type fakeRecv struct{}

func (fakeRecv) Stats() receiver.Stats { return receiver.Stats{Rejections: map[string]uint64{}} }

// fixture builds an engine + store with three windows of "requests" data,
// then a 30 s period with no data (two empty windows plus downtime), then
// one more window.
type fixture struct {
	h      http.Handler
	engine *aggregate.Engine
	ids    []string
	bench  string
}

func newFixture(t *testing.T) *fixture {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	// ISOLATION — Use temporary history and rules, separate from the running daemon.
	dir := t.TempDir()
	st, err := store.Open(store.Options{Dir: filepath.Join(dir, "store"), Retention: 24 * time.Hour, CapBytes: 1 << 30})
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	// CLEANUP — Register a callback that runs even if the test fails.
	t.Cleanup(func() { st.Close() })
	ev, _ := alerts.Load(filepath.Join(dir, "rules.json"))

	// CLOCK — Supply deterministic time to both engine and handler.
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	f := &fixture{bench: filepath.Join(dir, "bench")}
	eng, err := aggregate.New(aggregate.Options{
		Window: 10 * time.Second, MaxActiveMetrics: 8, IdleEvictWindows: 100, MaxTimerSamples: 100,
		TimerMode: aggregate.TimerModeExact, Epsilon: 0.005, CardinalityM: 1024, HashSeed: 1, Now: clock,
		// CALLBACK — Model the daemon's evaluate-then-append order.
		OnSeal: func(b *model.WindowBatch) error {
			ev.Evaluate(b)
			if len(b.Metrics) > 0 {
				f.ids = append(f.ids, b.ID)
			}
			return st.Append(b)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.engine = eng
	for i := 1; i <= 3; i++ {
		eng.Observe(protocol.Observation{Name: "requests", Type: protocol.TypeCounter, Delta: uint64(i * 10)})
		now = now.Add(10 * time.Second)
		eng.Tick()
	}
	// GAP — Advance the clock without any requests observations.
	now = now.Add(30 * time.Second) // nothing observed for 30 s
	eng.Tick()
	eng.Observe(protocol.Observation{Name: "requests", Type: protocol.TypeCounter, Delta: 1})
	now = now.Add(10 * time.Second)
	eng.Tick()

	// HANDLER — Build the same routes with controlled test dependencies.
	f.h = Handler(Deps{
		Engine: eng, Receiver: fakeRecv{}, Store: st, Alerts: ev, Config: config.Default(),
		QueueLen: func() int { return 0 }, BenchDir: f.bench, StartedAt: now, Now: clock,
	})
	return f
}

// do performs a request with a loopback Host unless host is given.
func (f *fixture) do(t *testing.T, method, target, body, contentType, host string) (*httptest.ResponseRecorder, map[string]any) {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = "127.0.0.1:8080"
	if host != "" {
		req.Host = host
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// TestHealthAndMetrics: health reports store and engine; metrics lists the
// registered counter with its latest summary.
func TestHealthAndMetrics(t *testing.T) {
	f := newFixture(t)
	rec, body := f.do(t, "GET", "/health", "", "", "")
	if rec.Code != 200 || body["store"] == nil || body["network_loss"] != nil {
		t.Fatalf("health %d %v", rec.Code, body)
	}
	_, body = f.do(t, "GET", "/api/v1/metrics", "", "", "")
	ms := body["metrics"].([]any)
	if len(ms) != 1 || ms[0].(map[string]any)["name"] != "requests" {
		t.Errorf("metrics = %v", ms)
	}
}

// TestHardening: non-loopback Host is refused; PUT without JSON content type
// is refused; unknown routes give the error envelope.
func TestHardening(t *testing.T) {
	f := newFixture(t)
	if rec, body := f.do(t, "GET", "/health", "", "", "evil.example:8080"); rec.Code != 403 || body["code"] != "forbidden_host" {
		t.Errorf("rebinding host: %d %v", rec.Code, body)
	}
	if rec, _ := f.do(t, "PUT", "/api/v1/rules", `{"rules":[]}`, "text/plain", ""); rec.Code != 415 {
		t.Errorf("text/plain PUT: %d", rec.Code)
	}
	if rec, body := f.do(t, "GET", "/nope", "", "", ""); rec.Code != 404 || body["code"] != "not_found" {
		t.Errorf("unknown route: %d %v", rec.Code, body)
	}
	if rec := httptest.NewRecorder(); true {
		req := httptest.NewRequest("GET", "/health", nil)
		req.Host = "localhost:8080"
		f.h.ServeHTTP(rec, req)
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Error("CORS header must never be sent")
		}
	}
}

// TestHistoryWithGap: four records in order and one gap of 30 s where no
// data existed; invalid parameters give 400.
func TestHistoryWithGap(t *testing.T) {
	f := newFixture(t)
	rec, body := f.do(t, "GET", "/api/v1/history?name=requests", "", "", "")
	if rec.Code != 200 {
		t.Fatalf("history %d %v", rec.Code, body)
	}
	recs := body["records"].([]any)
	gaps := body["gaps"].([]any)
	if len(recs) != 4 || len(gaps) != 1 {
		t.Fatalf("records %d gaps %d: %v", len(recs), len(gaps), gaps)
	}
	if g := gaps[0].(map[string]any); g["seconds"].(float64) != 30 {
		t.Errorf("gap %v", g)
	}
	for _, bad := range []string{"/api/v1/history", "/api/v1/history?name=x&from=yesterday", "/api/v1/history?name=x&limit=5000", "/api/v1/history?name=x&cursor=zz"} {
		if rec, _ := f.do(t, "GET", bad, "", "", ""); rec.Code != 400 {
			t.Errorf("%s: %d, want 400", bad, rec.Code)
		}
	}
}

// TestWindowAndCompare: one window by ID with its storage location; a
// comparison of two windows computed in Go; unknown IDs give 404.
func TestWindowAndCompare(t *testing.T) {
	f := newFixture(t)
	rec, body := f.do(t, "GET", "/api/v1/windows/"+f.ids[0], "", "", "")
	if rec.Code != 200 || body["storage"].(map[string]any)["segment_file"] == "" {
		t.Fatalf("window %d %v", rec.Code, body)
	}
	if rec, _ := f.do(t, "GET", "/api/v1/windows/nope", "", "", ""); rec.Code != 404 {
		t.Errorf("missing window: %d", rec.Code)
	}
	_, body = f.do(t, "GET", "/api/v1/compare?name=requests&a="+f.ids[0]+"&b="+f.ids[2], "", "", "")
	for _, r := range body["rows"].([]any) {
		row := r.(map[string]any)
		if row["field"] == "sum" && (row["a"].(float64) != 10 || row["b"].(float64) != 30 || row["difference"].(float64) != 20 || row["relative_change"].(float64) != 2) {
			t.Errorf("sum row %v", row)
		}
	}
}

// TestRules: invalid rules are refused with 400; valid rules are stored.
func TestRules(t *testing.T) {
	f := newFixture(t)
	bad := `{"rules":[{"id":"x","metric":"requests","metric_type":"counter","field":"p99","comparator":">","threshold":1,"unit":"count"}]}`
	if rec, body := f.do(t, "PUT", "/api/v1/rules", bad, "application/json", ""); rec.Code != 400 {
		t.Errorf("bad rule: %d %v", rec.Code, body)
	}
	good := `{"rules":[{"id":"req-high","metric":"requests","metric_type":"counter","field":"sum","comparator":">","threshold":15,"unit":"count"}]}`
	if rec, body := f.do(t, "PUT", "/api/v1/rules", good, "application/json", ""); rec.Code != 200 {
		t.Fatalf("good rule: %d %v", rec.Code, body)
	}
	_, body := f.do(t, "GET", "/api/v1/alerts", "", "", "")
	if len(body["states"].([]any)) != 1 {
		t.Errorf("states %v", body["states"])
	}
}

// TestCardinalityAndBenchmarks: cardinality returns label, coverage and a
// history; benchmark files without required metadata are rejected, valid
// ones are served.
func TestCardinalityAndBenchmarks(t *testing.T) {
	f := newFixture(t)
	_, body := f.do(t, "GET", "/api/v1/cardinality", "", "", "")
	if body["label"] == nil || len(body["history"].([]any)) == 0 {
		t.Errorf("cardinality %v", body)
	}

	os.MkdirAll(f.bench, 0o755)
	os.WriteFile(filepath.Join(f.bench, "fake.json"), []byte(`{"algorithm":"x"}`), 0o644)
	os.WriteFile(filepath.Join(f.bench, "real.json"), []byte(`{"schema_version":1,"algorithm":"gk-kg-2024","run_id":"r1","baseline":"exact-sort","go_version":"go1.24","results":[{"workload":"uniform"}]}`), 0o644)
	_, body = f.do(t, "GET", "/api/v1/benchmarks", "", "", "")
	if len(body["reports"].([]any)) != 1 || len(body["rejected"].([]any)) != 1 {
		t.Errorf("benchmarks %v", body)
	}
	_, body = f.do(t, "GET", "/api/v1/benchmarks?algorithm=hypertwobits-2024", "", "", "")
	if len(body["reports"].([]any)) != 0 {
		t.Errorf("filter failed: %v", body)
	}
}

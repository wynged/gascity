package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/beads"
	"github.com/gastownhall/gascity/internal/connect/workerbearer"
	"github.com/gastownhall/gascity/internal/mail"
	"github.com/gastownhall/gascity/internal/session"
)

// workerHostState is a fakeState that also runs worker operations, recording
// each request it is handed.
type workerHostState struct {
	*fakeState
	mode     string
	drainErr error
	restErr  error

	mu       sync.Mutex
	drains   []WorkerSessionRequest
	restarts []WorkerSessionRequest
}

func (w *workerHostState) WorkerReconcilerMode() string { return w.mode }

func (w *workerHostState) WorkerDrainAck(_ context.Context, req WorkerSessionRequest) (WorkerOpOutcome, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.drains = append(w.drains, req)
	if w.drainErr != nil {
		return WorkerOpOutcome{}, w.drainErr
	}
	return WorkerOpOutcome{Message: "Drain acknowledged.", Warnings: []string{"a warning"}}, nil
}

func (w *workerHostState) WorkerRequestRestart(_ context.Context, req WorkerSessionRequest) (WorkerOpOutcome, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.restarts = append(w.restarts, req)
	if w.restErr != nil {
		return WorkerOpOutcome{}, w.restErr
	}
	return WorkerOpOutcome{Message: "Restart requested."}, nil
}

var _ WorkerSessionHost = (*workerHostState)(nil)

// workerFixture is a city with one open session row at generation 3, its
// bearer, and the two listeners' handlers.
type workerFixture struct {
	state   *workerHostState
	store   beads.Store
	id      string
	bearer  string
	worker  http.Handler
	main    http.Handler
	session beads.Bead
}

func newWorkerFixture(t *testing.T) *workerFixture {
	t.Helper()
	fs := newSessionFakeState(t)
	state := &workerHostState{fakeState: fs, mode: "v2"}
	store := fs.cityBeadStore
	b := createTestSessionBead(t, store, map[string]string{
		"template":       "myrig/worker",
		"session_name":   "myrig--worker-box",
		"state":          "active",
		"generation":     "3",
		"instance_token": "tok-3",
	}, "box worker")
	bearer, err := workerbearer.Mint(fs.CityPath(), fs.CityName(), b.ID, 3)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	sm := NewSupervisorMux(&stateCityResolver{state: state}, nil, false, "test", "", time.Now())
	sm.WithAllowedHosts([]string{"example.com"})
	return &workerFixture{state: state, store: store, id: b.ID, bearer: bearer, worker: sm.WorkerHandler(), main: sm.Handler(), session: b}
}

func (f *workerFixture) url(tail string) string {
	return cityURL(f.state, "/worker"+tail)
}

func (f *workerFixture) do(t *testing.T, h http.Handler, method, url, bearer, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, url, r)
	req.Header.Set("X-GC-Request", "true")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func problemType(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	return p.Type
}

func TestWorkerRoutesAreServedOnlyOnTheWorkerListener(t *testing.T) {
	f := newWorkerFixture(t)
	// The main listener refuses every worker route, however authenticated.
	for _, tail := range []string{"/self", "/mail", "/drain-ack"} {
		if rec := f.do(t, f.main, http.MethodGet, f.url(tail), f.bearer, ""); rec.Code != http.StatusNotFound {
			t.Errorf("main listener %s = %d, want 404: %s", tail, rec.Code, rec.Body)
		}
	}
	// The worker listener serves nothing but the worker routes.
	for _, url := range []string{
		"/health", "/v0/cities", "/openapi.json", cityURL(f.state, "/mail"), cityURL(f.state, "/sessions"),
		"/v0/city/" + f.state.CityName() + "%2Fworker/self",
		"/v0/city/" + f.state.CityName() + "/worker/../mail",
		"/v0/city//worker/self",
	} {
		if rec := f.do(t, f.worker, http.MethodGet, url, f.bearer, ""); rec.Code != http.StatusNotFound {
			t.Errorf("worker listener %s = %d, want 404: %s", url, rec.Code, rec.Body)
		}
	}
	if rec := f.do(t, f.worker, http.MethodGet, f.url("/self"), f.bearer, ""); rec.Code != http.StatusOK {
		t.Fatalf("worker listener /worker/self = %d, want 200: %s", rec.Code, rec.Body)
	}
}

func TestWorkerSelfDescribesTheBearersSession(t *testing.T) {
	f := newWorkerFixture(t)
	rec := f.do(t, f.worker, http.MethodGet, f.url("/self"), f.bearer, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var got WorkerSelfBody
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := WorkerSelfBody{SessionID: f.id, SessionName: "myrig--worker-box", Template: "myrig/worker", Generation: 3, ReconcilerMode: "v2"}
	if got != want {
		t.Fatalf("self = %+v, want %+v", got, want)
	}

	if err := f.store.SetMetadata(f.id, "state", string(session.StateDraining)); err != nil {
		t.Fatal(err)
	}
	rec = f.do(t, f.worker, http.MethodGet, f.url("/self"), f.bearer, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.DrainPending {
		t.Fatalf("draining row: self = %+v (%v), want drain_pending", got, err)
	}
}

func TestWorkerRoutesRefuseBearersThatDoNotNameTheCurrentIncarnation(t *testing.T) {
	f := newWorkerFixture(t)
	otherCity, err := workerbearer.Mint(t.TempDir(), f.state.CityName(), f.id, 3)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := workerbearer.Mint(f.state.CityPath(), f.state.CityName(), "gc-nope", 3)
	if err != nil {
		t.Fatal(err)
	}
	staleGen, err := workerbearer.Mint(f.state.CityPath(), f.state.CityName(), f.id, 2)
	if err != nil {
		t.Fatal(err)
	}
	for name, auth := range map[string]string{
		"no header":      "",
		"not bearer":     "Basic Zm9vOmJhcg==",
		"junk":           "Bearer junk",
		"other city key": "Bearer " + otherCity,
		"missing row":    "Bearer " + missing,
		"old generation": "Bearer " + staleGen,
	} {
		req := httptest.NewRequest(http.MethodGet, f.url("/self"), nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		f.worker.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401: %s", name, rec.Code, rec.Body)
			continue
		}
		if typ := problemType(t, rec); !strings.HasSuffix(typ, ":worker-unauthorized") {
			t.Errorf("%s: problem type = %q, want worker-unauthorized", name, typ)
		}
		if strings.Contains(rec.Body.String(), "gcb1.") {
			t.Errorf("%s: the refusal echoed a bearer: %s", name, rec.Body)
		}
	}

	// A restart moves the generation: the minted bearer dies with it.
	if err := f.store.SetMetadata(f.id, "generation", "4"); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, f.worker, http.MethodGet, f.url("/self"), f.bearer, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("after a generation bump: status = %d, want 401", rec.Code)
	}
	if err := f.store.SetMetadata(f.id, "generation", "3"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(f.id); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, f.worker, http.MethodGet, f.url("/self"), f.bearer, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("closed row: status = %d, want 401", rec.Code)
	}
}

func TestWorkerMailSendsFromTheBearersSession(t *testing.T) {
	f := newWorkerFixture(t)
	rec := f.do(t, f.worker, http.MethodPost, f.url("/mail"), f.bearer, `{"to":"human","subject":"done","body":"all green"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var sent mail.Message
	if err := json.Unmarshal(rec.Body.Bytes(), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.From != f.id {
		t.Fatalf("From = %q, want the bearer's session %q", sent.From, f.id)
	}
	// A body that names a sender is refused (the body has no from field),
	// never sent as that sender.
	rec = f.do(t, f.worker, http.MethodPost, f.url("/mail"), f.bearer, `{"to":"human","subject":"x","from":"human"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a body naming a sender = %d, want 422: %s", rec.Code, rec.Body)
	}
	// No bearer, nothing sent.
	if rec := f.do(t, f.worker, http.MethodPost, f.url("/mail"), "", `{"to":"human","subject":"x"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated send = %d, want 401", rec.Code)
	}
}

func TestWorkerMailIdempotencyKeyIsScopedToTheSession(t *testing.T) {
	f := newWorkerFixture(t)
	send := func() mail.Message {
		req := httptest.NewRequest(http.MethodPost, f.url("/mail"), strings.NewReader(`{"to":"human","subject":"once"}`))
		req.Header.Set("X-GC-Request", "true")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+f.bearer)
		req.Header.Set("Idempotency-Key", "k1")
		rec := httptest.NewRecorder()
		f.worker.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		var m mail.Message
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if a, b := send(), send(); a.ID != b.ID {
		t.Fatalf("a same-key retry sent again: %s then %s", a.ID, b.ID)
	}
}

func TestWorkerDrainAckIsFencedToTheRowsInstanceToken(t *testing.T) {
	f := newWorkerFixture(t)
	rec := f.do(t, f.worker, http.MethodPost, f.url("/drain-ack"), f.bearer, `{"instance_token":"tok-old"}`)
	if rec.Code != http.StatusConflict || !strings.HasSuffix(problemType(t, rec), ":worker-refused") {
		t.Fatalf("stale token: status = %d %s, want 409 worker-refused", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "tok-3") || strings.Contains(rec.Body.String(), "tok-old") {
		t.Fatalf("the refusal echoed a token: %s", rec.Body)
	}
	if len(f.state.drains) != 0 {
		t.Fatalf("a refused ack reached the controller: %+v", f.state.drains)
	}

	rec = f.do(t, f.worker, http.MethodPost, f.url("/drain-ack"), f.bearer, `{"instance_token":"tok-3"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var body WorkerOpBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.SessionID != f.id || body.Status != "acknowledged" || body.Message != "Drain acknowledged." || len(body.Warnings) != 1 {
		t.Fatalf("body = %+v", body)
	}
	want := WorkerSessionRequest{SessionID: f.id, SessionName: "myrig--worker-box", InstanceToken: "tok-3"}
	if len(f.state.drains) != 1 || f.state.drains[0] != want {
		t.Fatalf("controller got %+v, want one %+v", f.state.drains, want)
	}

	f.state.drainErr = errors.Join(ErrWorkerOpRefused, errors.New("this session holds gs-9"))
	if rec := f.do(t, f.worker, http.MethodPost, f.url("/drain-ack"), f.bearer, `{"instance_token":"tok-3"}`); rec.Code != http.StatusConflict {
		t.Fatalf("controller refusal: status = %d, want 409", rec.Code)
	}
	f.state.drainErr = errors.New("store down")
	if rec := f.do(t, f.worker, http.MethodPost, f.url("/drain-ack"), f.bearer, `{"instance_token":"tok-3"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("controller failure: status = %d, want 500", rec.Code)
	}
}

func TestWorkerRequestRestartActsOnTheBearersSession(t *testing.T) {
	f := newWorkerFixture(t)
	rec := f.do(t, f.worker, http.MethodPost, f.url("/request-restart"), f.bearer, `{"instance_token":"tok-3"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	want := WorkerSessionRequest{SessionID: f.id, SessionName: "myrig--worker-box", InstanceToken: "tok-3"}
	if len(f.state.restarts) != 1 || f.state.restarts[0] != want {
		t.Fatalf("controller got %+v, want one %+v", f.state.restarts, want)
	}
	f.state.restErr = errors.Join(ErrWorkerOpRefused, session.ErrStaleRestartRequest)
	if rec := f.do(t, f.worker, http.MethodPost, f.url("/request-restart"), f.bearer, `{"instance_token":"tok-3"}`); rec.Code != http.StatusConflict {
		t.Fatalf("stale restart: status = %d, want 409", rec.Code)
	}
}

func TestWorkerRoutesNeedAControllerHost(t *testing.T) {
	f := newWorkerFixture(t)
	sm := NewSupervisorMux(&stateCityResolver{state: f.state.fakeState}, nil, false, "test", "", time.Now())
	for _, tc := range []struct{ method, tail, body string }{
		{http.MethodGet, "/self", ""},
		{http.MethodPost, "/drain-ack", `{"instance_token":"tok-3"}`},
		{http.MethodPost, "/request-restart", `{"instance_token":"tok-3"}`},
	} {
		if rec := f.do(t, sm.WorkerHandler(), tc.method, f.url(tc.tail), f.bearer, tc.body); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without a host = %d, want 503: %s", tc.tail, rec.Code, rec.Body)
		}
	}
}

func TestWorkerClaimStampWritesOnlyTheBearersRow(t *testing.T) {
	f := newWorkerFixture(t)
	other := createTestSessionBead(t, f.store, map[string]string{"template": "myrig/worker", "generation": "1", "instance_token": "x"}, "other")
	rec := f.do(t, f.worker, http.MethodPost, f.url("/claim-stamp"), f.bearer, `{"bead_id":"gs-42"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		SessionID string `json:"session_id"`
		BeadID    string `json:"bead_id"`
		Changed   bool   `json:"changed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.SessionID != f.id || out.BeadID != "gs-42" || !out.Changed {
		t.Fatalf("body = %+v (%v)", out, err)
	}
	front := session.NewStore(beads.SessionStore{Store: f.store})
	if got, _ := front.CurrentClaimBeadID(f.id); got != "gs-42" {
		t.Fatalf("bearer's row claim = %q, want gs-42", got)
	}
	if got, _ := front.CurrentClaimBeadID(other.ID); got != "" {
		t.Fatalf("another row was stamped: %q", got)
	}
	// The same claim again writes nothing; an empty one clears it.
	rec = f.do(t, f.worker, http.MethodPost, f.url("/claim-stamp"), f.bearer, `{"bead_id":"gs-42"}`)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Changed {
		t.Fatalf("restamp = %+v (%v), want changed false", out, err)
	}
	f.do(t, f.worker, http.MethodPost, f.url("/claim-stamp"), f.bearer, `{"bead_id":""}`)
	if got, _ := front.CurrentClaimBeadID(f.id); got != "" {
		t.Fatalf("cleared claim = %q, want empty", got)
	}
}

func TestWorkerMutationsPassAReadOnlyMainListener(t *testing.T) {
	f := newWorkerFixture(t)
	sm := NewSupervisorMux(&stateCityResolver{state: f.state}, nil, true, "test", "", time.Now())
	sm.WithAllowedHosts([]string{"example.com"})
	if rec := f.do(t, sm.WorkerHandler(), http.MethodPost, f.url("/claim-stamp"), f.bearer, `{"bead_id":"gs-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("worker mutation under a read-only main listener = %d, want 200: %s", rec.Code, rec.Body)
	}
	// The main listener's other mutations stay read-only.
	if rec := f.do(t, sm.Handler(), http.MethodPost, cityURL(f.state, "/mail"), "", `{"from":"human","to":"human","subject":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("main listener mutation under read-only = %d, want 403", rec.Code)
	}
}

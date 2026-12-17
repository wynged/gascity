package main

// Box-side worker transport (gs-hs3, CN-2 as the HTTP-served binding).
//
// A session the ssh runtime starts on a box with [session.ssh] api_port set
// carries GC_WORKER_API (the box end of an ssh -R tunnel to the supervisor's
// worker listener), GC_WORKER_CITY and GC_WORKER_TOKEN (its own bearer), and
// the remote-stage marker (internal/runtime/ssh worker_env.go). On such a
// process the session-scoped infrastructure commands that a remote stage
// otherwise refuses go to the controller over the worker routes instead:
// gc mail send, gc runtime drain-ack and gc runtime request-restart for the
// session itself, and gc hook --claim's session-row reads and stamp. Each
// prints what its local path prints, through the same formatting code, and
// an error from the worker API is the answer: nothing falls back to a store
// on the box. Without the worker environment the remote-stage refusal stands.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/gastownhall/gascity/internal/api"
	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/supervisor"
)

// The worker-API environment of a box session. Keep the names in step with
// internal/runtime/ssh (workerAPIEnv, workerCityEnv, workerTokenEnv).
const (
	workerAPIEnv   = "GC_WORKER_API"
	workerCityEnv  = "GC_WORKER_CITY"
	workerTokenEnv = "GC_WORKER_TOKEN"
)

// boxWorker is this process's worker transport: the client of the city's
// worker routes, as the session's own environment names them.
type boxWorker struct {
	client *api.WorkerClient
	stage  remoteStage

	selfOnce sync.Once
	self     api.WorkerSelf
	selfErr  error
}

// boxWorkerTransport returns the worker transport when this process is a
// remote stage (by its environment, or by cityPath's record when cityPath is
// given) and carries GC_WORKER_API. ok is false otherwise, and the caller
// keeps its local path, refusal included. A GC_WORKER_API without a token or
// a city still yields the transport: its calls then fail naming what is
// missing, rather than the command quietly taking the local path.
func boxWorkerTransport(cityPath string) (*boxWorker, bool) {
	url := strings.TrimSpace(os.Getenv(workerAPIEnv))
	if url == "" {
		return nil, false
	}
	stage, ok := remoteStageFromEnv()
	if !ok && strings.TrimSpace(cityPath) != "" {
		var err error
		stage, ok, err = readRemoteStage(cityPath)
		if err != nil {
			// An unreadable record is still a remote stage (remoteStageStorageRefusal).
			ok = true
		}
	}
	if !ok {
		return nil, false
	}
	city := strings.TrimSpace(os.Getenv(workerCityEnv))
	if city == "" {
		city = strings.TrimSpace(stage.ControllerCity)
	}
	return &boxWorker{client: api.NewWorkerClient(url, city, os.Getenv(workerTokenEnv)), stage: stage}, true
}

// boxWorkerForCommand is boxWorkerTransport for a command that resolves its
// city from the process context (GC_CITY, the working directory).
func boxWorkerForCommand() (*boxWorker, bool) {
	if strings.TrimSpace(os.Getenv(workerAPIEnv)) == "" {
		return nil, false
	}
	cityPath, err := resolveCity()
	if err != nil {
		cityPath = ""
	}
	return boxWorkerTransport(cityPath)
}

// Self reads the session's own row through the worker API, once per
// transport.
func (b *boxWorker) Self() (api.WorkerSelf, error) {
	b.selfOnce.Do(func() {
		b.self, b.selfErr = b.client.Self(context.Background())
	})
	return b.self, b.selfErr
}

// runsV2 reports whether the controller latched the v2 session reconciler,
// as the worker API reports it.
func (b *boxWorker) runsV2() (bool, error) {
	self, err := b.Self()
	if err != nil {
		return false, err
	}
	return self.ReconcilerMode == config.SessionReconcilerV2, nil
}

// ownSession checks that sessionID, the id a caller's environment names, is
// the bearer's session: the worker routes act on that one alone.
func (b *boxWorker) ownSession(sessionID string) error {
	self, err := b.Self()
	if err != nil {
		return err
	}
	if id := strings.TrimSpace(sessionID); id != "" && id != self.SessionID {
		return fmt.Errorf("GC_SESSION_ID %s is not the session the worker bearer names (%s); the worker API acts on that session only", id, self.SessionID)
	}
	return nil
}

// drainPending is hookClaimOps.DrainPending over the worker API: the row's
// draining state as GET .../worker/self reads it. A bearer the listener
// refuses, or a URL that serves no worker routes, is a standing refusal (the
// fence fails closed: this pane cannot act for its session); an unreachable
// listener is a transient fault, as a store hiccup is locally.
func (b *boxWorker) drainPending(sessionID string) (bool, error) {
	if err := b.ownSession(sessionID); err != nil {
		return false, workerFenceError(err)
	}
	self, _ := b.Self()
	return self.DrainPending, nil
}

// stampSessionClaim is hookClaimOps.StampSessionClaim over the worker API
// (POST .../worker/claim-stamp); an empty beadID clears the stamp.
func (b *boxWorker) stampSessionClaim(sessionID, beadID string) error {
	if err := b.ownSession(sessionID); err != nil {
		return err
	}
	_, err := b.client.ClaimStamp(context.Background(), beadID)
	return err
}

// workerStandingRefusal marks a worker-API error the hook's drain fence
// treats as a standing refusal (storeref.StandingRefusal).
type workerStandingRefusal struct{ err error }

func (e workerStandingRefusal) Error() string         { return e.err.Error() }
func (e workerStandingRefusal) Unwrap() error         { return e.err }
func (workerStandingRefusal) StandingStorageRefusal() {}

// workerFenceError classifies a worker-API error for the drain fence: a
// refused bearer, a listener that does not serve this city's worker routes,
// and a GC_SESSION_ID that is not the bearer's session are standing; anything
// else stays as it is.
func workerFenceError(err error) error {
	var we *api.WorkerError
	if !errors.As(err, &we) || we.Kind == api.WorkerUnauthorized || we.Kind == api.WorkerNotServed {
		return workerStandingRefusal{err: err}
	}
	return err
}

// workerSelfIdentities are the names the box session goes by: its row's id
// and session name, and the identities its environment carries.
func workerSelfIdentities(self api.WorkerSelf) []string {
	var out []string
	for _, v := range []string{self.SessionID, self.SessionName, os.Getenv("GC_SESSION_ID"), os.Getenv("GC_SESSION_NAME"), os.Getenv("GC_TMUX_SESSION"), os.Getenv("GC_ALIAS"), os.Getenv("GC_AGENT")} {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// namesWorkerSelf reports whether identifier names the box session itself.
func namesWorkerSelf(self api.WorkerSelf, identifier string) bool {
	identifier = strings.TrimSpace(identifier)
	for _, v := range workerSelfIdentities(self) {
		if v == identifier {
			return true
		}
	}
	return false
}

// remoteSessionsServedByWorkerAPI reports whether the remote sessions of a
// city whose session runtime is runtime (cityRunsRemoteSessions) reach the
// controller's infrastructure classes over the worker API, so a split serves
// them: the runtime is an ssh: endpoint, or hybrid with an ssh: remote leg;
// [session.ssh] api_port is set, so their sessions get the worker env; and
// this host's supervisor runs its worker listener. A supervisor config that
// cannot be read is not proof of a listener.
func remoteSessionsServedByWorkerAPI(cfg *config.City, runtime string) bool {
	if cfg == nil || cfg.Session.SSH.APIPort <= 0 {
		return false
	}
	runtime = strings.TrimSpace(runtime)
	sshLeg := strings.HasPrefix(runtime, "ssh:") ||
		(runtime == "hybrid" && strings.HasPrefix(strings.TrimSpace(cfg.Session.EffectiveRemoteProvider()), "ssh:"))
	if !sshLeg {
		return false
	}
	enabled, err := supervisorWorkerListenerEnabled()
	return err == nil && enabled
}

// supervisorWorkerListenerEnabled reports whether this host's supervisor
// config enables the worker listener ([supervisor] worker_port not
// negative). A var so tests can stand in a supervisor config.
var supervisorWorkerListenerEnabled = func() (bool, error) {
	cfg, err := supervisor.LoadConfig(supervisor.ConfigPath())
	if err != nil {
		return false, fmt.Errorf("reading the supervisor config: %w", err)
	}
	_, enabled := cfg.Supervisor.WorkerListenAddr()
	return enabled, nil
}

// workerAPITransportHint is how a refusal over remote sessions names the
// worker API, the transport that lifts it.
const workerAPITransportHint = "a box session reaches mail send, drain-ack, request-restart and gc hook --claim's session operations over the worker API when the city sets [session.ssh] api_port and the supervisor runs its worker listener ([supervisor] worker_port), forwarded with ssh -R"

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gastownhall/gascity/internal/api"
	"github.com/gastownhall/gascity/internal/beads"
	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/events"
	"github.com/gastownhall/gascity/internal/reconcilekey"
	sessionpkg "github.com/gastownhall/gascity/internal/session"
	"github.com/gastownhall/gascity/internal/worker"
)

// The worker routes' controller half (api.WorkerSessionHost): a box
// session's own drain-ack and restart request run the code
// `gc runtime drain-ack` and `gc runtime request-restart` run in a local
// pane (drainAckThrough, recordRuntimeRestartRequest), with the controller's own
// stores, its latched reconciler mode in place of the identify probe, and its
// in-process wake in place of the controller socket. The API has already
// authenticated the session's bearer; these act on the session it names.

var _ api.WorkerSessionHost = (*controllerState)(nil)

// WorkerReconcilerMode names the session reconciler this controller latched.
func (cs *controllerState) WorkerReconcilerMode() string {
	return cs.wakeOf().latchedModeName()
}

// WorkerDrainAck acknowledges req's session's drain as the session itself:
// runtimeDrainAck with no target, the caller being the session and its
// instance token req's. A refusal (the row check, a held started claim, a
// lost CAS) wraps api.ErrWorkerOpRefused.
func (cs *controllerState) WorkerDrainAck(_ context.Context, req api.WorkerSessionRequest) (api.WorkerOpOutcome, error) {
	cfg := cs.Config()
	runsV2 := cs.wakeOf().runsV2()
	sessStore := cs.Stores().Sessions()
	work := cityWorkLegOf(cs.cityWorkStore())
	site := drainAckSite{
		mode: func(string) (*config.City, bool) { return cfg, runsV2 },
		checkRow: func(_ string, _ *config.City, _, _ string, operator bool, envToken string) (func() error, error) {
			return checkDrainAckRow(sessStore, req.SessionID, operator, envToken, time.Now())
		},
		// The seat is the row the bearer names, read exactly; a row that does
		// not read holds nothing a pass can find, as drainAckSeat answers.
		release: func(cityPath, _ string, caller drainAckCaller, stderr io.Writer) string {
			seat, err := sessStore.Get(req.SessionID)
			if err != nil {
				return ""
			}
			return releaseDrainAckSeat(workLegsFromCensus(cityPath, cfg, work, cs.wakeRigStores()), seat, caller, stderr)
		},
		poke: cs.workerPoke,
	}
	// The ack binds to the session's own incarnation: the API checked that
	// req's token is the row's, and the session is the one acking.
	stamp := drainAckInstanceTokenDigest(req.InstanceToken)
	dops := &providerDrainOps{sp: cs.SessionProvider(), requesterStamp: func(string) string { return stamp }}
	target := sessionRuntimeTarget{cityPath: cs.CityPath(), display: workerDisplay(req), sessionName: req.SessionName, sessionID: req.SessionID}
	caller := drainAckCaller{sessionID: req.SessionID, token: req.InstanceToken}
	var stdout, stderr bytes.Buffer
	switch code := drainAckThrough(site, dops, target, caller, false, &stdout, &stderr); code {
	case 0:
		return api.WorkerOpOutcome{Message: strings.TrimSpace(stdout.String()), Warnings: workerOutputLines(stderr.String())}, nil
	case drainAckRefused:
		return api.WorkerOpOutcome{}, fmt.Errorf("%w: %s", api.ErrWorkerOpRefused, workerOutputText(stderr.String()))
	default:
		return api.WorkerOpOutcome{}, errors.New(workerOutputText(stderr.String()))
	}
}

// WorkerRequestRestart records req's session's own restart request, fenced to
// req's instance token, as `gc runtime request-restart` does in a local pane
// (no op-journal op: that is the --key path's). A request its row refuses
// (another incarnation, no token, a closed row, a store that cannot fence)
// wraps api.ErrWorkerOpRefused.
func (cs *controllerState) WorkerRequestRestart(_ context.Context, req api.WorkerSessionRequest) (api.WorkerOpOutcome, error) {
	var stderr bytes.Buffer
	cfg, sp, cityPath := cs.Config(), cs.SessionProvider(), cs.CityPath()
	r := rowFirstRestart{
		verb:        "gc runtime request-restart",
		cityPath:    cityPath,
		sessionName: req.SessionName,
		display:     workerDisplay(req),
		token:       req.InstanceToken,
		poke:        cs.workerPoke,
		stderr:      &stderr,
	}
	r.record = sessionFencedReset(cityPath, cs.Stores().Sessions(), sp, cfg, req.SessionID, cs.wakeOf().runsV2, worker.FencedResetHandle.ResetFenced)
	r.hint = restartHintOps(cityPath, sp)
	var rec events.Recorder = events.Discard
	if prov := cs.EventProvider(); prov != nil {
		rec = prov
	}
	notice, err := recordRuntimeRestartRequest(r, rec)
	if err != nil {
		if workerRestartRefusal(err) {
			return api.WorkerOpOutcome{}, fmt.Errorf("%w: %s", api.ErrWorkerOpRefused, r.notRecorded(err))
		}
		return api.WorkerOpOutcome{}, errors.New(r.notRecorded(err))
	}
	return api.WorkerOpOutcome{Message: strings.TrimSpace(restartRequestedLine(notice)), Warnings: workerOutputLines(stderr.String())}, nil
}

// workerRestartRefusal reports whether a restart request's error is the
// row's refusal rather than a failure to record.
func workerRestartRefusal(err error) bool {
	return errors.Is(err, sessionpkg.ErrStaleRestartRequest) || errors.Is(err, sessionpkg.ErrRestartRequestUnfenced) ||
		errors.Is(err, sessionpkg.ErrSessionClosed) || errors.Is(err, sessionpkg.ErrRestartRequestNeedsConditionalWrite) ||
		beads.IsConditionalWritesRequired(err)
}

// workerPoke is the worker operations' controller poke: the in-process wake,
// which cannot fail.
func (cs *controllerState) workerPoke(_ string, key reconcilekey.Key) error {
	cs.Enqueue(key)
	return nil
}

// workerDisplay is how a worker operation's diagnostics name its session.
func workerDisplay(req api.WorkerSessionRequest) string {
	if name := strings.TrimSpace(req.SessionName); name != "" {
		return name
	}
	return req.SessionID
}

// workerOutputLines splits a worker operation's diagnostics into lines.
func workerOutputLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// workerOutputText is a worker operation's diagnostics on one line.
func workerOutputText(s string) string {
	if text := strings.Join(workerOutputLines(s), "; "); text != "" {
		return text
	}
	return "the operation failed without a diagnostic"
}

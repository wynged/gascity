package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/api"
	"github.com/gastownhall/gascity/internal/beads"
	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/runtime"
	sessionpkg "github.com/gastownhall/gascity/internal/session"
)

// workerTestState is a controller over drainAckRowStore's row (generation 3,
// token tok-a, session name "worker", running in a fake runtime), v2 when
// v2 is set.
func workerTestState(t *testing.T, v2 bool) (*controllerState, *beads.MemStore, beads.Bead, *runtime.Fake) {
	t.Helper()
	store, row := drainAckRowStore(t)
	sp := runtime.NewFake()
	if err := sp.Start(context.Background(), "worker", runtime.Config{}); err != nil {
		t.Fatal(err)
	}
	cs := &controllerState{cityPath: t.TempDir(), cfg: &config.City{}, cityBeadStore: store, sp: sp}
	if v2 {
		cs.wake = &controllerWake{planner: newTestPlanner()}
	}
	return cs, store, row, sp
}

func TestControllerWorkerReconcilerModeIsTheLatch(t *testing.T) {
	legacy, _, _, _ := workerTestState(t, false)
	v2, _, _, _ := workerTestState(t, true)
	if got := legacy.WorkerReconcilerMode(); got != config.SessionReconcilerLegacy {
		t.Fatalf("legacy controller mode = %q", got)
	}
	if got := v2.WorkerReconcilerMode(); got != config.SessionReconcilerV2 {
		t.Fatalf("v2 controller mode = %q", got)
	}
}

func TestControllerWorkerDrainAckV2WritesTheRowAckAndTheBoundStamp(t *testing.T) {
	cs, store, row, sp := workerTestState(t, true)
	out, err := cs.WorkerDrainAck(context.Background(), api.WorkerSessionRequest{SessionID: row.ID, SessionName: "worker", InstanceToken: "tok-a"})
	if err != nil {
		t.Fatalf("WorkerDrainAck: %v", err)
	}
	if !strings.Contains(out.Message, "Drain acknowledged") {
		t.Fatalf("message = %q", out.Message)
	}
	b := mustGetBead(t, store, row.ID)
	if got := b.Metadata[sessionpkg.DrainAckIncarnationKey]; got != "3" {
		t.Fatalf("row ack incarnation = %q, want 3", got)
	}
	if v, _ := sp.GetMeta("worker", "GC_DRAIN_ACK"); v != "1" {
		t.Fatalf("GC_DRAIN_ACK = %q, want 1", v)
	}
	// The stamp is the session's own incarnation, not the controller's
	// process environment (which names no session).
	if v, _ := sp.GetMeta("worker", drainAckRequesterInstanceTokenKey); v != drainAckInstanceTokenDigest("tok-a") {
		t.Fatalf("requester stamp = %q, want the digest of the session's token", v)
	}
	// The poke is the controller's own wake, not its socket.
	if got := plannerWakes(cs.wake.planner, wakeReasonAPI); got != 1 {
		t.Fatalf("planner wakes = %d, want 1", got)
	}
}

func TestControllerWorkerDrainAckV2RefusesAnotherIncarnationsToken(t *testing.T) {
	cs, store, row, sp := workerTestState(t, true)
	_, err := cs.WorkerDrainAck(context.Background(), api.WorkerSessionRequest{SessionID: row.ID, SessionName: "worker", InstanceToken: "tok-old"})
	if !errors.Is(err, api.ErrWorkerOpRefused) {
		t.Fatalf("WorkerDrainAck with a stale token = %v, want ErrWorkerOpRefused", err)
	}
	if strings.Contains(err.Error(), "tok-") {
		t.Fatalf("the refusal carried a token: %v", err)
	}
	if got := rowAck(t, store, row.ID); got != noRowAck {
		t.Fatalf("row ack = %q after a refusal, want none", got)
	}
	if v, _ := sp.GetMeta("worker", "GC_DRAIN_ACK"); v != "" {
		t.Fatalf("GC_DRAIN_ACK = %q after a refusal, want unset", v)
	}
}

func TestControllerWorkerDrainAckLegacySetsAndReadsBackTheFlag(t *testing.T) {
	cs, store, row, sp := workerTestState(t, false)
	if _, err := cs.WorkerDrainAck(context.Background(), api.WorkerSessionRequest{SessionID: row.ID, SessionName: "worker", InstanceToken: "tok-a"}); err != nil {
		t.Fatalf("WorkerDrainAck: %v", err)
	}
	if v, _ := sp.GetMeta("worker", "GC_DRAIN_ACK"); v != "1" {
		t.Fatalf("GC_DRAIN_ACK = %q, want 1", v)
	}
	if got := rowAck(t, store, row.ID); got != noRowAck {
		t.Fatalf("a legacy ack wrote the row: %q", got)
	}
}

func TestControllerWorkerRequestRestartIsFencedToTheToken(t *testing.T) {
	cs, store, row, _ := workerTestState(t, true)
	_, err := cs.WorkerRequestRestart(context.Background(), api.WorkerSessionRequest{SessionID: row.ID, SessionName: "worker", InstanceToken: "tok-old"})
	if !errors.Is(err, api.ErrWorkerOpRefused) {
		t.Fatalf("restart with a stale token = %v, want ErrWorkerOpRefused", err)
	}
	if got := mustGetBead(t, store, row.ID).Metadata["restart_requested"]; got != "" {
		t.Fatalf("restart_requested = %q after a refusal", got)
	}
	out, err := cs.WorkerRequestRestart(context.Background(), api.WorkerSessionRequest{SessionID: row.ID, SessionName: "worker", InstanceToken: "tok-a"})
	if err != nil {
		t.Fatalf("WorkerRequestRestart: %v", err)
	}
	if !strings.HasPrefix(out.Message, "Restart requested") {
		t.Fatalf("message = %q", out.Message)
	}
	b := mustGetBead(t, store, row.ID)
	if b.Metadata["restart_requested"] != "true" || b.Metadata["continuation_reset_pending"] != "true" {
		t.Fatalf("row = %v, want restart_requested and continuation_reset_pending", b.Metadata)
	}
}

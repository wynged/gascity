package dolt_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/orders"
)

// Fake-Dolt coverage for the live-session quiescence gate before every
// CALL DOLT_GC (bare, --full after a flatten, pending-GC retry, --gc-only).
// The probe connects without --use-db so its own connection is not counted,
// and filters out idle Sleep connections (such as gc's own supervisor pools)
// via command != 'Sleep' so only active statements gate GC.
// Scheduled passes treat an active-session skip as a routine hold (exit 0 +
// order.skipped / partial declaration, pending-GC marker kept or written);
// probe failures fail closed (exit non-zero), operator --gc-only exits non-zero
// when skipped, and --force overrides the gate.

const (
	// quiescenceProbeLogLine is the dolt.log line of the beads probe: empty
	// db= because the probe selects no database, and command != 'Sleep' so
	// idle pool connections do not block GC.
	quiescenceProbeLogLine = "db= query=SELECT COUNT(*) FROM information_schema.processlist WHERE db = 'beads' AND command != 'Sleep'"
	quiescenceBareGC       = "CALL DOLT_GC('--archive-level=0')"
	quiescenceFullGC       = "CALL DOLT_GC('--full', '--archive-level=0')"
	quiescenceHoldReason   = "DOLT_GC held by active live sessions"
)

func assertQuiescenceSkipped(t *testing.T, out, log string) {
	t.Helper()
	if strings.Contains(log, "CALL DOLT_GC") {
		t.Fatalf("GC ran against a database with live sessions:\n%s", log)
	}
	if !strings.Contains(log, quiescenceProbeLogLine) {
		t.Fatalf("GC was skipped without probing active live sessions on the beads database:\n%s", log)
	}
	if !strings.Contains(out, "db=beads") || !strings.Contains(out, "live session") || !strings.Contains(out, "--force") {
		t.Fatalf("skip must name the database, say why, and point at --force:\n%s", out)
	}
}

func assertCompactLiveSessionHoldOutcome(t *testing.T, path string, wantKind orders.ExecOutcomeKind, wantScopes ...orders.ExecOutcomeScope) {
	t.Helper()
	outcome, ok := readCompactOutcome(t, path)
	if !ok {
		t.Fatal("live-session hold wrote no order outcome declaration")
	}
	if outcome.Outcome != wantKind {
		t.Fatalf("outcome = %q, want %q: %+v", outcome.Outcome, wantKind, outcome)
	}
	if outcome.Reason != quiescenceHoldReason {
		t.Fatalf("outcome reason = %q, want %q", outcome.Reason, quiescenceHoldReason)
	}
	if !slices.Equal(outcome.Scopes, wantScopes) {
		t.Fatalf("outcome scopes = %+v, want %+v", outcome.Scopes, wantScopes)
	}
}

func TestCompactScriptBareGCSkipsDatabaseWithLiveSessions(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	out, err := fixture.run(t, "success",
		"GC_DOLT_COMPACT_BARE_GC=1", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=2", outcomeEnv)
	if err != nil {
		t.Fatalf("a skipped bare GC is routine, not a failure: %v\n%s", err, out)
	}
	assertQuiescenceSkipped(t, out, readCompactDoltLog(t, fixture))
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomeSkipped,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "working-set GC held by active live sessions"})
}

func TestCompactScriptBareGCProbesBeforeGCWhenQuiescent(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	// Sessions on another database must not block this one.
	out, err := fixture.run(t, "success",
		"GC_DOLT_COMPACT_BARE_GC=1", "GC_FAKE_DOLT_LIVE_SESSIONS=other=3", outcomeEnv)
	if err != nil {
		t.Fatalf("quiescent bare GC failed: %v\n%s", err, out)
	}
	log := readCompactDoltLog(t, fixture)
	probe, gc := strings.Index(log, quiescenceProbeLogLine), strings.Index(log, quiescenceBareGC)
	if probe < 0 || gc < 0 || probe > gc {
		t.Fatalf("live-session probe must run before CALL DOLT_GC() (probe at %d, gc at %d):\n%s", probe, gc, log)
	}
	assertNoCompactOutcome(t, outcomeFile)
}

func TestCompactScriptGCOnlySkipsDatabaseWithLiveSessions(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	out, err := fixture.runWithArgs(t, "below_threshold", []string{"--gc-only"},
		"GC_FAKE_DOLT_LIVE_SESSIONS=beads=1")
	if err == nil {
		t.Fatalf("an operator-requested reclaim that was skipped must exit non-zero:\n%s", out)
	}
	assertQuiescenceSkipped(t, out, readCompactDoltLog(t, fixture))
}

func TestCompactScriptPendingGCRetrySkipsAndKeepsMarker(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	marker := writeCompactStateMarker(t, fixture, "compact-pending-gc",
		"reason=flatten succeeded but full GC failed\nremote=\n")
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	out, err := fixture.run(t, "success",
		"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=1", outcomeEnv)
	if err != nil {
		t.Fatalf("a pending-GC retry gated by active live sessions must exit 0 (routine skip): %v\n%s", err, out)
	}
	assertQuiescenceSkipped(t, out, readCompactDoltLog(t, fixture))
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("pending-GC marker must survive a skipped retry: %v", statErr)
	}
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomeSkipped,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "pending-GC full GC held by active live sessions"})
}

func TestCompactScriptSharedHistoryPendingGCRetrySkipsAndKeepsMarker(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	marker := writeCompactStateMarker(t, fixture, "compact-pending-gc",
		"reason=writer race during flatten deferred full GC\nremote=origin\nexpected_remote_head=headcommit\nexpected_remote_head_verified=1\ncompacted_from_head=headcommit\n")
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	out, err := fixture.run(t, "remote_success",
		"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=1", outcomeEnv)
	if err != nil {
		t.Fatalf("a shared-history pending-GC retry gated by active live sessions must exit 0 (routine skip): %v\n%s", err, out)
	}
	assertQuiescenceSkipped(t, out, readCompactDoltLog(t, fixture))
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("pending-GC marker must survive a skipped shared-history retry: %v", statErr)
	}
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomeSkipped,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "pending-GC full GC held by active live sessions"})
}

func TestCompactScriptPendingGCRetryReportsPartialWhenOtherDatabaseGCs(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	if err := os.MkdirAll(filepath.Join(fixture.dataDir, "zed", ".dolt"), 0o755); err != nil {
		t.Fatalf("mkdir second dolt db: %v", err)
	}
	marker := writeCompactStateMarker(t, fixture, "compact-pending-gc",
		"reason=flatten succeeded but full GC failed\nremote=\n")
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	// beads is held by an active session; zed has no active sessions and flattens+GCs.
	out, err := fixture.run(t, "success",
		"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=1", outcomeEnv)
	if err != nil {
		t.Fatalf("mixed run with one gated pending-GC retry and one succeeding DB must exit 0: %v\n%s", err, out)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("pending-GC marker on gated db must survive: %v", statErr)
	}
	log := readCompactDoltLog(t, fixture)
	if !strings.Contains(log, "db=zed query="+quiescenceFullGC) {
		t.Fatalf("expected unblocked database zed to run full GC:\n%s", log)
	}
	if strings.Contains(log, "db=beads query=CALL DOLT_GC") {
		t.Fatalf("gated database beads must not run DOLT_GC:\n%s", log)
	}
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomePartial,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "pending-GC full GC held by active live sessions"})
}

func TestCompactScriptPendingGCRetryReportsPartialWhenOtherDatabaseFlattensAndDefers(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	if err := os.MkdirAll(filepath.Join(fixture.dataDir, "zed", ".dolt"), 0o755); err != nil {
		t.Fatalf("mkdir second dolt db: %v", err)
	}
	marker := writeCompactStateMarker(t, fixture, "compact-pending-gc",
		"reason=flatten succeeded but full GC failed\nremote=\n")
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	// beads is held by an active session on its pending-GC retry; zed flattens
	// and hits an early defer_writer_race_after_flatten return without running GC.
	// Because zed's flatten succeeded and stayed at the flattened HEAD, the run
	// outcome must be partial rather than skipped.
	out, err := fixture.run(t, "writer_race_during_verify",
		"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=1", outcomeEnv)
	if err != nil {
		t.Fatalf("mixed run with one gated pending-GC retry and one writer-race-deferred flatten must exit 0: %v\n%s", err, out)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("pending-GC marker on gated db must survive: %v", statErr)
	}
	zedMarker := filepath.Join(fixture.cityPath, ".gc", "runtime", "packs", "dolt", "compact-pending-gc", "zed")
	if _, statErr := os.Stat(zedMarker); statErr != nil {
		t.Fatalf("writer-race-deferred db zed must leave a pending-GC marker: %v\n%s", statErr, out)
	}
	log := readCompactDoltLog(t, fixture)
	if strings.Contains(log, "CALL DOLT_GC") {
		t.Fatalf("neither gated beads nor writer-race-deferred zed should run DOLT_GC:\n%s", log)
	}
	if !strings.Contains(log, "db=zed query=") || !strings.Contains(out, "db=zed writer race detected during flatten") {
		t.Fatalf("expected zed to flatten and defer via writer-race path:\n%s", out)
	}
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomePartial,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "pending-GC full GC held by active live sessions"})
}

func TestCompactScriptFlattenDefersFullGCAsPendingWhenLiveSessions(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	out, err := fixture.run(t, "success",
		"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=1", outcomeEnv)
	if err != nil {
		t.Fatalf("a flatten whose full GC was held by active live sessions must exit 0 (routine deferral): %v\n%s", err, out)
	}
	assertQuiescenceSkipped(t, out, readCompactDoltLog(t, fixture))
	markerPath := compactStateMarkerPath(fixture, "compact-pending-gc")
	markerData, readErr := os.ReadFile(markerPath)
	if readErr != nil {
		t.Fatalf("skipped full GC after a flatten must leave a pending-GC marker for the next run: %v", readErr)
	}
	if !strings.Contains(string(markerData), "reason=flatten succeeded; full GC deferred by active live sessions") {
		t.Fatalf("pending-GC marker reason should record live-session deferral, got:\n%s", markerData)
	}
	// Flatten ran while full GC was held, so the run outcome is partial.
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomePartial,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "post-flatten full GC held by active live sessions"})
}

func TestCompactScriptGCGateFailsClosedWhenProbeFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		env       []string
		pendingGC bool
	}{
		{name: "bare-gc", env: []string{"GC_DOLT_COMPACT_BARE_GC=1"}},
		{name: "gc-only", args: []string{"--gc-only"}},
		{name: "pending-gc-retry", env: []string{"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500"}, pendingGC: true},
		{name: "post-flatten", env: []string{"GC_DOLT_COMPACT_THRESHOLD_COMMITS=500"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCompactScriptFixture(t)
			if tc.pendingGC {
				writeCompactStateMarker(t, fixture, "compact-pending-gc",
					"reason=flatten succeeded but full GC failed\nremote=\n")
			}
			out, err := fixture.runWithArgs(t, "success", tc.args,
				append(tc.env, "GC_FAKE_DOLT_PROBE_FAIL=1")...)
			if err == nil {
				t.Fatalf("a failed live-session probe must exit non-zero (fail-closed):\n%s", out)
			}
			log := readCompactDoltLog(t, fixture)
			if strings.Contains(log, "CALL DOLT_GC") {
				t.Fatalf("an unconfirmed probe must be treated as not quiescent, but GC ran:\n%s", log)
			}
			if !strings.Contains(out, "db=beads") || !strings.Contains(out, "live-session probe failed") {
				t.Fatalf("probe failure must be reported against the database:\n%s", out)
			}
		})
	}
}

func TestCompactScriptForceOverridesLiveSessionGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		env  []string
		want string
	}{
		{name: "bare-gc", args: []string{"--force"}, env: []string{"GC_DOLT_COMPACT_BARE_GC=1"}, want: quiescenceBareGC},
		{name: "gc-only", args: []string{"--gc-only", "--force"}, want: quiescenceFullGC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCompactScriptFixture(t)
			out, err := fixture.runWithArgs(t, "below_threshold", tc.args,
				append(tc.env, "GC_FAKE_DOLT_LIVE_SESSIONS=beads=4")...)
			if err != nil {
				t.Fatalf("--force run failed: %v\n%s", err, out)
			}
			if log := readCompactDoltLog(t, fixture); !strings.Contains(log, tc.want) {
				t.Fatalf("--force must let %s run despite live sessions:\n%s", tc.want, log)
			}
			if !strings.Contains(out, "db=beads") || !strings.Contains(out, "--force") {
				t.Fatalf("a forced GC must be logged as such:\n%s", out)
			}
		})
	}
}

func TestCompactScriptDryRunDoesNotProbeLiveSessions(t *testing.T) {
	fixture := newCompactScriptFixture(t)
	out, err := fixture.runWithArgs(t, "success", []string{"--dry-run"},
		"GC_DOLT_COMPACT_BARE_GC=1", "GC_FAKE_DOLT_LIVE_SESSIONS=beads=2")
	if err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, out)
	}
	if log := readCompactDoltLog(t, fixture); strings.Contains(log, "processlist") {
		t.Fatalf("dry run mutates nothing and must not probe:\n%s", log)
	}
}

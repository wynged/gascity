//go:build (integration || dolt_integration) && unix

package dolt_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/gastownhall/gascity/internal/orders"
)

// Real-Dolt regressions for the live-session quiescence gate:
//  1. An idle Go database/sql pool connection (COMMAND = 'Sleep', modeling gc's
//     own supervisor NativeDoltStore / doltpool sockets) must NOT block
//     DOLT_GC, and dolt_ignore'd tables (such as wisps) survive intact.
//  2. An active query on the target database DOES block a pending-GC retry,
//     keeping the marker, exiting 0, and declaring order.skipped.

func initQuiescenceRealDoltCity(t *testing.T) (doltPath, root, cityPath, dataDir string, port int) {
	t.Helper()
	var err error
	doltPath, err = exec.LookPath("dolt")
	if err != nil {
		t.Skipf("dolt not found: %v", err)
	}

	root = repoRoot(t)
	cityPath = t.TempDir()
	dataDir = filepath.Join(cityPath, ".beads", "dolt")
	dbDir := filepath.Join(dataDir, "beads")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatalf("mkdir db dir: %v", err)
	}

	runDoltForCompactTest(t, doltPath, dbDir, "init", "--name", "Gas City", "--email", "test@example.com")
	runDoltForCompactTest(t, doltPath, dbDir, "sql", "-q",
		"CREATE TABLE beads (id INT PRIMARY KEY, name VARCHAR(20)); "+
			"INSERT INTO dolt_ignore VALUES ('wisps', true); "+
			"CREATE TABLE wisps (id INT PRIMARY KEY, body VARCHAR(40)); "+
			"INSERT INTO beads VALUES (1, 'first'); "+
			"CALL DOLT_ADD('beads', 'dolt_ignore'); "+
			"CALL DOLT_COMMIT('-m', 'seed'); "+
			"INSERT INTO wisps VALUES (1, 'survive-gc');")

	port, pid := startRealDoltServerForCompactTest(t, doltPath, dataDir)
	writeManagedRuntimeStateForScriptWithPID(t, cityPath, port, pid)
	waitForDoltServerQueryForCompactTest(t, doltPath, port)
	return doltPath, root, cityPath, dataDir, port
}

func writeRealDoltPendingGCMarker(t *testing.T, cityPath, db string) string {
	t.Helper()
	dir := filepath.Join(cityPath, ".gc", "runtime", "packs", "dolt", "compact-pending-gc")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir pending-gc dir: %v", err)
	}
	marker := filepath.Join(dir, db)
	content := fmt.Sprintf("db=%s\nreason=flatten succeeded but full GC failed\nremote=\n", db)
	if err := os.WriteFile(marker, []byte(content), 0o600); err != nil {
		t.Fatalf("write pending-gc marker: %v", err)
	}
	return marker
}

// waitForProcesslistMatch polls information_schema.processlist without
// selecting a database so the probe's own connection is never counted against
// db = 'beads'.
func waitForProcesslistMatch(t *testing.T, doltPath string, port int, query string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		rows := doltServerQueryDBForCompactTest(t, doltPath, port, "", query)
		if len(rows) > 0 && strings.TrimSpace(rows[0]) != "" && strings.TrimSpace(rows[0]) != "0" {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for processlist condition: %s", query)
		}
		<-ticker.C
	}
}

func TestCompactScriptRealDoltIdlePoolDoesNotBlockGC(t *testing.T) {
	doltPath, root, cityPath, dataDir, port := initQuiescenceRealDoltCity(t)
	marker := writeRealDoltPendingGCMarker(t, cityPath, "beads")

	// Open a Go database/sql pool against beads and leave an idle Sleep
	// connection open, matching gc's own supervisor pools.
	pool, err := sql.Open("mysql", fmt.Sprintf("root@tcp(127.0.0.1:%d)/beads", port))
	if err != nil {
		t.Fatalf("open mysql pool: %v", err)
	}
	pool.SetMaxOpenConns(2)
	pool.SetMaxIdleConns(2)
	t.Cleanup(func() { _ = pool.Close() })

	var beadCount int
	if err := pool.QueryRow("SELECT COUNT(*) FROM beads").Scan(&beadCount); err != nil {
		t.Fatalf("prime idle pool: %v", err)
	}
	waitForProcesslistMatch(t, doltPath, port,
		"SELECT COUNT(*) FROM information_schema.processlist WHERE db = 'beads' AND command = 'Sleep'")

	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	out, err := runCompactScriptForRealDoltTest(t, doltPath, root, cityPath, dataDir, port, nil, outcomeEnv)
	if err != nil {
		t.Fatalf("compact failed with only an idle Sleep pool connection: %v\n%s", err, out)
	}
	if strings.Contains(out, "skipping DOLT_GC") {
		t.Fatalf("idle Sleep pool connection should not block DOLT_GC:\n%s", out)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("pending-GC marker should be cleared after successful GC (stat err=%v)\n%s", statErr, out)
	}
	assertNoCompactOutcome(t, outcomeFile)

	// Verify the dolt_ignore'd wisps table survived full GC intact and the
	// pooled connection remains usable afterward.
	var body string
	if err := pool.QueryRow("SELECT body FROM wisps WHERE id = 1").Scan(&body); err != nil {
		t.Fatalf("read dolt_ignore'd wisps via pool after GC: %v", err)
	}
	if body != "survive-gc" {
		t.Fatalf("dolt_ignore'd wisps body = %q, want %q", body, "survive-gc")
	}
}

func TestCompactScriptRealDoltActiveQueryGatesPendingGCRetryAsSkip(t *testing.T) {
	doltPath, root, cityPath, dataDir, port := initQuiescenceRealDoltCity(t)
	marker := writeRealDoltPendingGCMarker(t, cityPath, "beads")

	pool, err := sql.Open("mysql", fmt.Sprintf("root@tcp(127.0.0.1:%d)/beads", port))
	if err != nil {
		t.Fatalf("open mysql pool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	// Hold an active statement in flight on beads while compact probes.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = pool.ExecContext(ctx, "SELECT SLEEP(120)")
	}()
	t.Cleanup(func() {
		cancel()
		_ = pool.Close()
		<-done
	})

	waitForProcesslistMatch(t, doltPath, port,
		"SELECT COUNT(*) FROM information_schema.processlist WHERE db = 'beads' AND command != 'Sleep'")

	outcomeFile, outcomeEnv := newCompactOutcomeFile(t)
	out, err := runCompactScriptForRealDoltTest(t, doltPath, root, cityPath, dataDir, port, nil, outcomeEnv)
	if err != nil {
		t.Fatalf("pending-GC retry gated by an active query should exit 0 (routine skip): %v\n%s", err, out)
	}
	if !strings.Contains(out, "db=beads") || !strings.Contains(out, "active live session") || !strings.Contains(out, "--force") {
		t.Fatalf("expected active-session skip log for beads:\n%s", out)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("pending-GC marker must survive a gated retry: %v", statErr)
	}
	assertCompactLiveSessionHoldOutcome(t, outcomeFile, orders.ExecOutcomeSkipped,
		orders.ExecOutcomeScope{Scope: "beads", Reason: "pending-GC full GC held by active live sessions"})
}

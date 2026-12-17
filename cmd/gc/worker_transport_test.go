package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/gastownhall/gascity/internal/api"
	"github.com/gastownhall/gascity/internal/beadmeta"
	"github.com/gastownhall/gascity/internal/beads"
	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/connect/workerbearer"
	"github.com/gastownhall/gascity/internal/mail"
	"github.com/gastownhall/gascity/internal/runtime"
	sessionpkg "github.com/gastownhall/gascity/internal/session"
	"github.com/gastownhall/gascity/internal/storeref"
)

// oneCityResolver serves one city's State to the supervisor mux.
type oneCityResolver struct {
	name string
	st   api.State
}

func (r oneCityResolver) ListCities() []api.CityInfo {
	return []api.CityInfo{{Name: r.name, Path: r.st.CityPath(), Running: true}}
}

func (r oneCityResolver) CityState(name string) api.State {
	if name == r.name {
		return r.st
	}
	return nil
}

// boxFixture is a controller (workerTestState's: one session row, generation
// 3, token tok-a, session name "worker") served on a real worker listener,
// and a box: a split city directory whose process environment is a box
// session's, worker API included.
type boxFixture struct {
	cs     *controllerState
	store  *beads.MemStore
	row    beads.Bead
	sp     *runtime.Fake
	url    string
	bearer string
	box    string
}

const boxFixtureCity = "ctl"

func newBoxFixture(t *testing.T, v2 bool) *boxFixture {
	t.Helper()
	t.Setenv("GC_BEADS", "file")
	t.Setenv("GC_DOLT", "skip")
	configureIsolatedRuntimeEnv(t)
	cs, store, row, sp := workerTestState(t, v2)
	cs.cityName = boxFixtureCity
	cs.cityMailProv = newCityMailProvider(nil, store, cs.cfg, cs.cityPath, nil)
	mux := api.NewSupervisorMux(oneCityResolver{name: boxFixtureCity, st: cs}, nil, false, "test", "", time.Now())
	srv := httptest.NewServer(mux.WorkerHandler())
	t.Cleanup(srv.Close)
	bearer, err := workerbearer.Mint(cs.cityPath, boxFixtureCity, row.ID, 3)
	if err != nil {
		t.Fatalf("minting the session's bearer: %v", err)
	}
	box := newRemoteStageSource(t)
	f := &boxFixture{cs: cs, store: store, row: row, sp: sp, url: srv.URL, bearer: bearer, box: box}
	f.enterBox(t)
	return f
}

// enterBox gives the test process the environment the ssh runtime gives a
// box session (internal/runtime/ssh worker_env.go), in the box's city.
func (f *boxFixture) enterBox(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		remoteStageControllerEnv: f.cs.cityPath,
		remoteStageCityEnv:       boxFixtureCity,
		workerAPIEnv:             f.url,
		workerCityEnv:            boxFixtureCity,
		workerTokenEnv:           f.bearer,
		"GC_SESSION_ID":          f.row.ID,
		"GC_SESSION_NAME":        "worker",
		"GC_TMUX_SESSION":        "",
		"GC_ALIAS":               "",
		"GC_AGENT":               "",
		"GC_TEMPLATE":            "",
		runtime.InstanceTokenEnv: "tok-a",
		"GC_CITY":                f.box,
		"GC_CITY_PATH":           "",
		"GC_SESSION":             "",
		"GC_MAIL":                "",
		"GC_HYBRID_REMOTE_MATCH": "",
	} {
		t.Setenv(k, v)
	}
	t.Chdir(f.box)
}

// runCmd runs a cobra command and returns its stdout, stderr and error.
func runCmd(cmd *cobra.Command, stdout, stderr *bytes.Buffer, args ...string) (string, string, error) {
	cmd.SetArgs(args)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func boxMailSend(args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	return runCmd(newMailSendCmd(&stdout, &stderr), &stdout, &stderr, args...)
}

func boxDrainAck(args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	return runCmd(newRuntimeDrainAckCmd(&stdout, &stderr), &stdout, &stderr, args...)
}

func boxRequestRestart(args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	return runCmd(newRuntimeRequestRestartCmd(&stdout, &stderr), &stdout, &stderr, args...)
}

// messages lists the mail the controller's provider holds for human.
func (f *boxFixture) messages(t *testing.T) []mail.Message {
	t.Helper()
	out, err := f.cs.cityMailProv.Inbox("human")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// fromSession reports whether a message's sender is the fixture's session:
// the controller's provider records it by its id or its session name.
func (f *boxFixture) fromSession(m mail.Message) bool {
	return m.From == f.row.ID || m.From == "worker"
}

func TestBoxWorkerTransportNeedsARemoteStageAndTheWorkerAPI(t *testing.T) {
	city := t.TempDir()
	t.Setenv(remoteStageControllerEnv, "")
	t.Setenv(remoteStageCityEnv, "")
	t.Setenv(workerAPIEnv, "")
	t.Setenv(workerCityEnv, "")
	t.Setenv(workerTokenEnv, "")
	if _, ok := boxWorkerTransport(city); ok {
		t.Fatal("no worker env, no stage: transport configured")
	}
	t.Setenv(workerAPIEnv, "http://127.0.0.1:18373")
	if _, ok := boxWorkerTransport(city); ok {
		t.Fatal("worker env on a process that is no remote stage: transport configured")
	}
	if err := writeRemoteStage(city, remoteStage{ControllerCity: "ctl", ControllerPath: "/srv/ctl"}); err != nil {
		t.Fatal(err)
	}
	bw, ok := boxWorkerTransport(city)
	if !ok {
		t.Fatal("worker env on a marked remote stage: no transport")
	}
	if bw.client.URL() != "http://127.0.0.1:18373" {
		t.Fatalf("worker URL = %q", bw.client.URL())
	}
	// No token: the transport still applies, and its calls name the gap
	// instead of the command taking the local path.
	if _, err := bw.Self(); err == nil || !strings.Contains(err.Error(), workerTokenEnv) {
		t.Fatalf("Self without a token = %v, want an error naming %s", err, workerTokenEnv)
	}
	t.Setenv(workerAPIEnv, "")
	if _, ok := boxWorkerTransport(city); ok {
		t.Fatal("a marked remote stage without the worker API: transport configured")
	}
}

// TestBoxSessionCommandsOverTheWorkerAPI is the box end to end: a real
// worker listener over a controller's state, the session's real bearer, and
// the cobra commands run in a box session's environment on a split remote
// stage, whose own infrastructure store is refused.
func TestBoxSessionCommandsOverTheWorkerAPI(t *testing.T) {
	t.Run("mail send lands from the session and prints the local line", func(t *testing.T) {
		f := newBoxFixture(t, true)
		stdout, stderr, err := boxMailSend("human", "-s", "hello", "-m", "from the box")
		if err != nil {
			t.Fatalf("gc mail send: %v; stderr=%s", err, stderr)
		}
		msgs := f.messages(t)
		if len(msgs) != 1 {
			t.Fatalf("controller store holds %d messages, want 1", len(msgs))
		}
		m := msgs[0]
		if !f.fromSession(m) || m.To != "human" || m.Subject != "hello" || m.Body != "from the box" {
			t.Fatalf("message = from %q to %q %q/%q, want from the session %s to human", m.From, m.To, m.Subject, m.Body, f.row.ID)
		}
		if want := "Sent message " + m.ID + " to human\n"; stdout != want {
			t.Fatalf("stdout = %q, want the local path's %q", stdout, want)
		}
		if stderr != "" {
			t.Fatalf("stderr = %q, want none", stderr)
		}
	})

	t.Run("mail send --json has the local shape", func(t *testing.T) {
		f := newBoxFixture(t, true)
		stdout, stderr, err := boxMailSend("human", "status", "--json")
		if err != nil {
			t.Fatalf("gc mail send --json: %v; stderr=%s", err, stderr)
		}
		var got mailActionResult
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("stdout %q is not one JSON result: %v", stdout, err)
		}
		msgs := f.messages(t)
		if len(msgs) != 1 || !got.OK || got.Command != "mail.send" || got.Action != "send" || got.ID != msgs[0].ID || got.Count == nil || *got.Count != 1 {
			t.Fatalf("JSON result = %+v, want the send of %v", got, msgs)
		}
		if got.Message == nil || !f.fromSession(mail.Message{From: got.Message.From}) {
			t.Fatalf("JSON message = %+v, want from %s", got.Message, f.row.ID)
		}
	})

	t.Run("mail send --from someone else is refused, nothing sent", func(t *testing.T) {
		f := newBoxFixture(t, true)
		_, stderr, err := boxMailSend("human", "hi", "--from", "someone-else")
		if err == nil || !strings.Contains(stderr, `--from "someone-else" does not match this session's own identity`) {
			t.Fatalf("--from another sender = %v %q, want the refusal", err, stderr)
		}
		if n := len(f.messages(t)); n != 0 {
			t.Fatalf("%d messages sent", n)
		}
		// Its own session id is its own identity.
		if _, stderr, err := boxMailSend("human", "hi", "--from", f.row.ID); err != nil {
			t.Fatalf("--from the session's own id: %v %s", err, stderr)
		}
	})

	t.Run("mail send --all is refused", func(t *testing.T) {
		newBoxFixture(t, true)
		if _, stderr, err := boxMailSend("--all", "hi"); err == nil || !strings.Contains(stderr, "--all is not served from a box session") {
			t.Fatalf("--all = %v %q", err, stderr)
		}
	})

	t.Run("drain-ack hits the row", func(t *testing.T) {
		f := newBoxFixture(t, true)
		stdout, stderr, err := boxDrainAck()
		if err != nil {
			t.Fatalf("gc runtime drain-ack: %v; stderr=%s", err, stderr)
		}
		if stdout != "Drain acknowledged. Controller poked for immediate stop.\n" {
			t.Fatalf("stdout = %q, want the local path's line", stdout)
		}
		if got := mustGetBead(t, f.store, f.row.ID).Metadata[sessionpkg.DrainAckIncarnationKey]; got != "3" {
			t.Fatalf("row ack incarnation = %q, want 3", got)
		}
		if v, _ := f.sp.GetMeta("worker", "GC_DRAIN_ACK"); v != "1" {
			t.Fatalf("GC_DRAIN_ACK = %q, want 1", v)
		}
	})

	t.Run("drain-ack --json has the local shape", func(t *testing.T) {
		newBoxFixture(t, true)
		stdout, stderr, err := boxDrainAck("--json")
		if err != nil {
			t.Fatalf("gc runtime drain-ack --json: %v; stderr=%s", err, stderr)
		}
		var got runtimeActionJSON
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("stdout %q: %v", stdout, err)
		}
		if !got.OK || got.Command != "runtime drain-ack" || got.Status != "acknowledged" || got.Session != "worker" {
			t.Fatalf("JSON = %+v", got)
		}
	})

	t.Run("drain-ack of another session or as operator is refused", func(t *testing.T) {
		f := newBoxFixture(t, true)
		if _, stderr, err := boxDrainAck("someone-else"); err == nil || !strings.Contains(stderr, `"someone-else" is not this session`) {
			t.Fatalf("drain-ack someone-else = %v %q", err, stderr)
		}
		if _, stderr, err := boxDrainAck("--operator", "someone-else"); err == nil || !strings.Contains(stderr, "--operator acks another session") {
			t.Fatalf("drain-ack --operator = %v %q", err, stderr)
		}
		if got := rowAck(t, f.store, f.row.ID); got != noRowAck {
			t.Fatalf("row ack = %q after refusals", got)
		}
		// Naming itself is its own ack.
		if _, stderr, err := boxDrainAck("worker"); err != nil {
			t.Fatalf("drain-ack naming its own session: %v %s", err, stderr)
		}
	})

	t.Run("drain-ack with a stale instance token is the row's refusal", func(t *testing.T) {
		f := newBoxFixture(t, true)
		t.Setenv(runtime.InstanceTokenEnv, "tok-old")
		_, stderr, err := boxDrainAck()
		if err == nil || !strings.Contains(stderr, "instance_token does not match") {
			t.Fatalf("drain-ack with tok-old = %v %q", err, stderr)
		}
		if got := rowAck(t, f.store, f.row.ID); got != noRowAck {
			t.Fatalf("row ack = %q after a refusal", got)
		}
		if code := cmdRuntimeDrainAck(nil, false, false, &bytes.Buffer{}, &bytes.Buffer{}); code != drainAckRefused {
			t.Fatalf("refusal exit status = %d, want drainAckRefused (%d), as the local path reports it", code, drainAckRefused)
		}
	})

	t.Run("request-restart hits the row", func(t *testing.T) {
		f := newBoxFixture(t, true)
		stdout, stderr, err := boxRequestRestart()
		if err != nil {
			t.Fatalf("gc runtime request-restart: %v; stderr=%s", err, stderr)
		}
		if want := restartRequestedLine(restartNotified); stdout != want {
			t.Fatalf("stdout = %q, want the local path's %q", stdout, want)
		}
		b := mustGetBead(t, f.store, f.row.ID)
		if b.Metadata["restart_requested"] != "true" {
			t.Fatalf("row = %v, want restart_requested", b.Metadata)
		}
		if _, stderr, err := boxRequestRestart("--key", "k1"); err == nil || !strings.Contains(stderr, "--key records a restart op") {
			t.Fatalf("request-restart --key = %v %q", err, stderr)
		}
	})

	t.Run("a stale bearer gets the clear error and nothing is done", func(t *testing.T) {
		f := newBoxFixture(t, true)
		stale, err := workerbearer.Mint(f.cs.cityPath, boxFixtureCity, f.row.ID, 2)
		if err != nil {
			t.Fatal(err)
		}
		for name, tok := range map[string]string{"stale generation": stale, "forged": "gcb1." + f.row.ID + ".3.AAAA"} {
			t.Setenv(workerTokenEnv, tok)
			_, stderr, err := boxMailSend("human", "hi")
			if err == nil || !strings.Contains(stderr, "rejected this session's bearer") || !strings.Contains(stderr, "worker-unauthorized") || !strings.Contains(stderr, f.url) {
				t.Fatalf("%s: mail send = %v %q, want the named 401", name, err, stderr)
			}
			if strings.Contains(stderr, tok) {
				t.Fatalf("%s: the error carried the bearer", name)
			}
			if _, stderr, err := boxDrainAck(); err == nil || !strings.Contains(stderr, "rejected this session's bearer") {
				t.Fatalf("%s: drain-ack = %v %q", name, err, stderr)
			}
			if _, stderr, err := boxRequestRestart(); err == nil || !strings.Contains(stderr, "rejected this session's bearer") {
				t.Fatalf("%s: request-restart = %v %q", name, err, stderr)
			}
		}
		if n := len(f.messages(t)); n != 0 {
			t.Fatalf("%d messages sent on refused bearers", n)
		}
		b := mustGetBead(t, f.store, f.row.ID)
		if b.Metadata["restart_requested"] != "" || rowAck(t, f.store, f.row.ID) != noRowAck {
			t.Fatalf("row changed on refused bearers: %v", b.Metadata)
		}
	})

	t.Run("an unreachable listener names the tunnel and never falls back", func(t *testing.T) {
		f := newBoxFixture(t, true)
		t.Setenv(workerAPIEnv, "http://"+closedLoopbackAddr(t))
		_, stderr, err := boxMailSend("human", "hi")
		if err == nil || !strings.Contains(stderr, "unreachable: is the ssh -R tunnel to the worker listener up?") {
			t.Fatalf("mail send to a dead tunnel = %v %q", err, stderr)
		}
		if strings.Contains(stderr, "remote stage of city") {
			t.Fatalf("a dead tunnel fell back to the local path: %q", stderr)
		}
		if _, err := os.Stat(filepath.Join(f.box, ".gc", "store")); !os.IsNotExist(err) {
			t.Fatalf("the box opened a store of its own: %v", err)
		}
	})

	t.Run("without the worker env the remote stage still refuses, naming the transport", func(t *testing.T) {
		f := newBoxFixture(t, true)
		t.Setenv(workerAPIEnv, "")
		t.Setenv(workerTokenEnv, "")
		_, stderr, err := boxMailSend("human", "hi")
		if err == nil || !strings.Contains(stderr, "remote stage of city "+boxFixtureCity) {
			t.Fatalf("mail send without the worker env = %v %q, want the remote-stage refusal", err, stderr)
		}
		for _, want := range []string{"[session.ssh] api_port", "worker listener", workerAPIEnv} {
			if !strings.Contains(stderr, want) {
				t.Errorf("refusal %q does not name %q", stderr, want)
			}
		}
		if n := len(f.messages(t)); n != 0 {
			t.Fatalf("%d messages sent", n)
		}
		if _, err := os.Stat(filepath.Join(f.box, ".gc", "store")); !os.IsNotExist(err) {
			t.Fatalf("the box created a store of its own: %v", err)
		}
	})
}

// closedLoopbackAddr is a loopback address nothing listens on.
func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// TestBoxHookClaimSessionOpsOverTheWorkerAPI: gc hook --claim's session
// reads and stamp on a box go over the worker API (the hookCity's claim ops
// and its session fence), and its reconciler mode is the controller's.
func TestBoxHookClaimSessionOpsOverTheWorkerAPI(t *testing.T) {
	f := newBoxFixture(t, true)
	ops := newHookCity(f.box, nil).claimOps()
	pending, err := ops.DrainPending(f.row.ID)
	if err != nil || pending {
		t.Fatalf("DrainPending of an awake row = %v, %v; want false", pending, err)
	}
	if err := ops.StampSessionClaim(f.row.ID, "gc-work-1"); err != nil {
		t.Fatalf("StampSessionClaim: %v", err)
	}
	if got := mustGetBead(t, f.store, f.row.ID).Metadata[beadmeta.CurrentClaimBeadIDMetadataKey]; got != "gc-work-1" {
		t.Fatalf("row current claim = %q, want gc-work-1", got)
	}
	if err := ops.StampSessionClaim(f.row.ID, ""); err != nil {
		t.Fatalf("clearing the stamp: %v", err)
	}
	if got := mustGetBead(t, f.store, f.row.ID).Metadata[beadmeta.CurrentClaimBeadIDMetadataKey]; got != "" {
		t.Fatalf("row current claim = %q after the clear", got)
	}
	if err := ops.StampSessionClaim("gc-other", "gc-work-1"); err == nil {
		t.Fatal("stamping another session's row from the box succeeded")
	}

	if err := f.store.SetMetadata(f.row.ID, "state", string(sessionpkg.StateDraining)); err != nil {
		t.Fatal(err)
	}
	pending, err = newHookCity(f.box, nil).claimOps().DrainPending(f.row.ID)
	if err != nil || !pending {
		t.Fatalf("DrainPending of a draining row = %v, %v; want true", pending, err)
	}

	if !cityRunsV2(f.box, nil) {
		t.Fatal("cityRunsV2 on a box of a v2 controller = false; want the controller's mode")
	}
	if verdict, reason := classifyHookClaimSessionOverWorker(newHookCity(f.box, nil).boxWorker(), f.row.ID); verdict != hookClaimSessionEligible {
		t.Fatalf("session fence = %v %q, want eligible", verdict, reason)
	}

	stale, err := workerbearer.Mint(f.cs.cityPath, boxFixtureCity, f.row.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(workerTokenEnv, stale)
	city := newHookCity(f.box, nil)
	if verdict, reason := classifyHookClaimSessionOverWorker(city.boxWorker(), f.row.ID); verdict != hookClaimSessionStale || !strings.Contains(reason, "worker-unauthorized") {
		t.Fatalf("session fence with a stale bearer = %v %q, want stale", verdict, reason)
	}
	_, err = city.claimOps().DrainPending(f.row.ID)
	if !storeref.IsStandingRefusal(err) || !hookDrainProbeFailsClosed(err) {
		t.Fatalf("drain probe with a stale bearer = %v, want a standing refusal (fail closed)", err)
	}
	t.Setenv(workerAPIEnv, "http://"+closedLoopbackAddr(t))
	_, err = newHookCity(f.box, nil).claimOps().DrainPending(f.row.ID)
	if err == nil || hookDrainProbeFailsClosed(err) {
		t.Fatalf("drain probe with a dead tunnel = %v, want a transient fault (fail open)", err)
	}
}

func TestBoxReconcilerModeIsTheControllers(t *testing.T) {
	f := newBoxFixture(t, false)
	// The box's own city.toml would resolve v2 by default; the controller
	// latched legacy.
	if cityRunsV2(f.box, &config.City{}) {
		t.Fatal("cityRunsV2 on a box of a legacy controller = true")
	}
}

func stubWorkerListener(t *testing.T, enabled bool, err error) {
	t.Helper()
	prev := supervisorWorkerListenerEnabled
	t.Cleanup(func() { supervisorWorkerListenerEnabled = prev })
	supervisorWorkerListenerEnabled = func() (bool, error) { return enabled, err }
}

func TestRemoteSessionsServedByWorkerAPI(t *testing.T) {
	ssh := func(port int) *config.City {
		return &config.City{Session: config.SessionConfig{Provider: "ssh:box", SSH: config.SSHSessionConfig{APIPort: port}}}
	}
	hybrid := func(remote string) *config.City {
		return &config.City{Session: config.SessionConfig{Provider: "hybrid", RemoteProvider: remote, SSH: config.SSHSessionConfig{APIPort: 18373}}}
	}
	for _, tc := range []struct {
		name     string
		cfg      *config.City
		runtime  string
		listener bool
		err      error
		want     bool
	}{
		{name: "ssh with api_port and listener", cfg: ssh(18373), runtime: "ssh:box", listener: true, want: true},
		{name: "ssh without api_port", cfg: ssh(0), runtime: "ssh:box", listener: true},
		{name: "ssh with listener disabled", cfg: ssh(18373), runtime: "ssh:box"},
		{name: "unreadable supervisor config", cfg: ssh(18373), runtime: "ssh:box", listener: true, err: errors.New("bad toml")},
		{name: "hybrid over ssh", cfg: hybrid("ssh:box"), runtime: "hybrid", listener: true, want: true},
		{name: "hybrid over k8s", cfg: hybrid(""), runtime: "hybrid", listener: true},
		{name: "k8s", cfg: ssh(18373), runtime: "k8s", listener: true},
		{name: "nil config", runtime: "ssh:box", listener: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GC_HYBRID_REMOTE_PROVIDER", "")
			stubWorkerListener(t, tc.listener, tc.err)
			if got := remoteSessionsServedByWorkerAPI(tc.cfg, tc.runtime); got != tc.want {
				t.Fatalf("remoteSessionsServedByWorkerAPI = %v, want %v", got, tc.want)
			}
		})
	}
}

// The split refusals over a remote runtime lift only when the worker API
// serves its sessions; --force=remote-runtime keeps working.
func TestSplitRefusalsLiftWhenTheWorkerAPIServesRemoteSessions(t *testing.T) {
	t.Setenv("GC_SESSION", "")
	t.Setenv("GC_BEADS", "file")
	cfg := &config.City{Session: config.SessionConfig{Provider: "ssh:box", SSH: config.SSHSessionConfig{APIPort: 18373}}}
	request := storageOperatorRequest{Cfg: cfg, CityPath: t.TempDir()}
	stubSessionInventory(t, nil, true, nil)

	stubWorkerListener(t, false, nil)
	if _, err := storageVerbSessionRefusal(request, storageVerbScope{Splits: true}); err == nil || !strings.Contains(err.Error(), "[session.ssh] api_port") {
		t.Fatalf("split with the listener off = %v, want the remote-runtime refusal naming the transport", err)
	}
	forced := request
	forced.Force.RemoteRuntime = true
	if _, err := storageVerbSessionRefusal(forced, storageVerbScope{Splits: true}); err != nil {
		t.Fatalf("--force=remote-runtime = %v, want accepted", err)
	}
	if storage, notice, err := resolveInitStorage(cfg, t.TempDir(), initStorageUnset); err != nil || storage != nil || !strings.Contains(notice, "[session.ssh] api_port") {
		t.Fatalf("gc init with the listener off = %+v %q %v, want single-store and a notice naming the transport", storage, notice, err)
	}

	stubWorkerListener(t, true, nil)
	if _, err := storageVerbSessionRefusal(request, storageVerbScope{Splits: true}); err != nil {
		t.Fatalf("split with api_port and the worker listener = %v, want accepted without --force", err)
	}
	if storage, notice, err := resolveInitStorage(cfg, t.TempDir(), initStorageSplit); err != nil || storage == nil || notice != "" {
		t.Fatalf("gc init --storage=split with the transport = %+v %q %v, want the born split", storage, notice, err)
	}
	if hold := initFromSplitHold(cfg, t.TempDir()); hold.held() {
		t.Fatalf("gc init --from a split ssh city with the transport is held: %s", hold.reason)
	}
}

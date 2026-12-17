package ssh

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/runtime"
)

// boxRunner runs each remote command on this host under sh, with PATH led by
// a directory of stub commands: the box's tmux, ps and awk as a test scripts
// them. A non-zero exit is the command's own result, as shellRunner reports
// it.
type boxRunner struct {
	bin   string
	calls [][]string
}

func (r *boxRunner) run(ctx context.Context, _ Endpoint, argv []string, stdin []byte) ([]byte, int, error) {
	r.calls = append(r.calls, argv)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"PATH=" + r.bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), exitErr.ExitCode(), nil
	}
	return stdout.Bytes(), 0, err
}

// stubBox returns a provider whose box is this host with a tmux that prints
// stdout and stderr and exits code, and a ps that prints psTable.
func stubBox(t *testing.T, stdout, stderr string, code int, psTable string) (*Provider, *boxRunner) {
	t.Helper()
	bin := t.TempDir()
	write := func(name, body string) {
		path := filepath.Join(bin, name)
		if err := os.WriteFile(path+".out", []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tmux", stdout)
	write("tmux-err", stderr)
	write("ps", psTable)
	stubs := map[string]string{
		"tmux": "#!/bin/sh\ncat \"$(dirname \"$0\")/tmux.out\"\ncat \"$(dirname \"$0\")/tmux-err.out\" >&2\nexit " + strconv.Itoa(code) + "\n",
		"ps":   "#!/bin/sh\ncat \"$(dirname \"$0\")/ps.out\"\n",
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &boxRunner{bin: bin}
	return &Provider{conn: &Conn{ep: Endpoint{User: "u", Host: "box"}, run: r}}, r
}

// withUnixSocketTable points the box scripts at table for the test.
func withUnixSocketTable(t *testing.T, table string) {
	t.Helper()
	saved := boxUnixSocketTable
	boxUnixSocketTable = table
	t.Cleanup(func() { boxUnixSocketTable = saved })
}

// unixTable writes a /proc/net/unix-shaped table binding paths and returns
// its path.
func unixTable(t *testing.T, paths ...string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("Num       RefCount Protocol Flags    Type St Inode Path\n")
	for _, p := range paths {
		b.WriteString("0000000000000000: 00000002 00000000 00010000 0001 01 4242 " + p + "\n")
	}
	path := filepath.Join(t.TempDir(), "unix")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The box's tmux decides absence, in its own words, and nothing else does:
// a server that has no such session, or no server listening on its socket
// (the file missing, or refusing, with no process holding the path bound).
// A live server whose socket file was removed, a socket the client cannot
// use, a missing tmux or any other failure could not tell, so each read is an
// error and never absent.
// Kills: a could-not-tell answer read as absent (a reap of a live session),
// or a proven absence read as unknown (a dead session never replaced).
func TestTmuxAnswerTellsAbsentFromCouldNotTell(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "default") // never created
	existing := filepath.Join(t.TempDir(), "default")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, stderr string
		code         int
		bound        []string // the box's bound unix socket paths
		absent       bool
	}{
		{"no such session", "can't find session: s\n", 1, nil, true},
		{"show-environment's no such session", "no such session: =s\n", 1, nil, true},
		{"socket refuses", "no server running on " + sock + "\n", 1, nil, true},
		{"socket missing", "error connecting to " + sock + " (No such file or directory)\n", 1, nil, true},
		{"socket missing under another locale", "error connecting to " + sock + " (Datei oder Verzeichnis nicht gefunden)\n", 1, nil, true},
		{"socket removed under a live server", "error connecting to " + sock + " (No such file or directory)\n", 1, []string{sock}, false},
		{"refusing socket still bound", "no server running on " + sock + "\n", 1, []string{sock}, false},
		{"socket denied", "error connecting to " + existing + " (Permission denied)\n", 1, nil, false},
		{"server died mid-call", "server exited unexpectedly\n", 1, nil, false},
		{"no tmux on the box", "sh: tmux: not found\n", 127, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withUnixSocketTable(t, unixTable(t, tc.bound...))
			p, _ := stubBox(t, "", tc.stderr, tc.code, "")
			live, err := p.ObserveLivenessSince("s", []string{"claude"}, time.Time{})
			names, listErr := p.ListRunning("")
			if tc.absent {
				if err != nil || live != (runtime.Liveness{}) {
					t.Errorf("ObserveLivenessSince = %+v, %v; want absent", live, err)
				}
				if listErr != nil || len(names) != 0 {
					t.Errorf("ListRunning = %v, %v; want an empty, complete listing", names, listErr)
				}
				return
			}
			if !errors.Is(err, runtime.ErrRuntimeUnavailable) || live.Present() || live.Alive {
				t.Errorf("ObserveLivenessSince = %+v, %v; want could-not-tell (ErrRuntimeUnavailable), nothing present", live, err)
			}
			if !errors.Is(listErr, runtime.ErrRuntimeUnavailable) || names != nil {
				t.Errorf("ListRunning = %v, %v; want ErrRuntimeUnavailable, no listing", names, listErr)
			}
		})
	}
}

// The full fresh read, run as the box runs it: the session's object, its
// panes and the process probe, mapped onto the runtime contract.
// Kills: a corpse, zombie or live session misread; a pane pid reported for a
// session with more than one pane (the zombie kill's condition); a degraded
// process table read dead.
func TestObserveLivenessSinceReadsTheBox(t *testing.T) {
	ps := "  100     1 zsh\n  101   100 claude\n  400     1 zsh\n"
	for _, tc := range []struct {
		name, panes, ps string
		names           []string
		want            runtime.Liveness
	}{
		{"alive", "agent 100 0 $3 900\n", ps, []string{"claude"}, runtime.Liveness{Running: true, Alive: true, ObjectID: "$3", ObjectCreated: "900", PanePID: "100"}},
		{"zombie", "agent 100 0 $3 900\n", ps, []string{"codex"}, runtime.Liveness{Running: true, ObjectID: "$3", ObjectCreated: "900", PanePID: "100"}},
		{"corpse", "agent 100 1 $3 900\n", ps, []string{"claude"}, runtime.Liveness{Corpse: true, ObjectID: "$3", ObjectCreated: "900"}},
		{"two panes, one live", "agent 100 0 $3 900\norphan 400 1 $3 900\n", ps, []string{"claude"}, runtime.Liveness{Running: true, Alive: true, ObjectID: "$3", ObjectCreated: "900"}},
		{"no process names", "agent 100 0 $3 900\n", "", nil, runtime.Liveness{Running: true, Alive: true, ObjectID: "$3", ObjectCreated: "900", PanePID: "100"}},
		{"unreadable process table", "agent 100 0 $3 900\n", "", []string{"claude"}, runtime.Liveness{Running: true, Alive: true, ObjectID: "$3", ObjectCreated: "900", PanePID: "100"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := stubBox(t, tc.panes, "", 0, tc.ps)
			got, err := p.ObserveLivenessSince("s", tc.names, time.Time{})
			if err != nil || got != tc.want {
				t.Errorf("ObserveLivenessSince = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	for _, rows := range []string{"agent 100 0\n", "agent 100 0 3 900\n", "agent 100 0 $3 9x0\n", "agent 100 0 $3 900\nagent 101 0 $4 900\n", "\n"} {
		p, _ := stubBox(t, rows, "", 0, ps)
		if got, err := p.ObserveLivenessSince("s", nil, time.Time{}); !errors.Is(err, runtime.ErrRuntimeUnavailable) || got != (runtime.Liveness{}) {
			t.Errorf("rows %q: ObserveLivenessSince = %+v, %v; want could-not-tell", rows, got, err)
		}
	}
}

// An unreachable box, and a box that refuses this client, are "could not
// tell" on every v2 read and kill: never absent, dead, a corpse or a zombie,
// never gone or killed, never an empty listing or identity. Kills: a box
// that drops off the network read as sessions to reap or replace.
func TestUnreachableBoxIsNeverDeadOrGone(t *testing.T) {
	runners := unreachableRunners()
	runners["refused"] = func() *fakeRunner { return &fakeRunner{rawPanes: true, code: -1, err: errBoxRefused} }
	for kind, newRunner := range runners {
		t.Run(kind, func(t *testing.T) {
			raw := providerWith(newRunner())
			for label, sp := range map[string]runtime.Provider{"raw": raw, "seam-backed": newSeamBacked(raw)} {
				live, err := runtime.ObserveLivenessSince(sp, "s", []string{"claude"}, time.Now())
				if err == nil || live.Present() || live.Alive || live.Corpse || live.ObjectID != "" {
					t.Errorf("%s ObserveLivenessSince = %+v, %v; want an error and nothing observed", label, live, err)
				}
				if _, err := runtime.ObserveLivenessWithError(sp, "s", nil); err == nil {
					t.Errorf("%s ObserveLivenessWithError: nil error on an unreachable box", label)
				}
				id, err := sp.(runtime.IdentityObserver).ObserveIdentity("s")
				if err == nil || errors.Is(err, runtime.ErrSessionNotFound) || id != nil {
					t.Errorf("%s ObserveIdentity = %v, %v; want an error that is not not-found", label, id, err)
				}
				killer := sp.(runtime.SessionObjectKiller)
				if res, err := killer.KillCorpseObject("s", "$3", "900"); res != runtime.SessionObjectNotKilled || err == nil {
					t.Errorf("%s KillCorpseObject = %v, %v; want not killed, with an error", label, res, err)
				}
				if res, err := killer.KillZombieObject("s", "$3", "900", "100"); res != runtime.SessionObjectNotKilled || err == nil {
					t.Errorf("%s KillZombieObject = %v, %v; want not killed, with an error", label, res, err)
				}
				if names, err := sp.ListRunning(""); err == nil || names != nil {
					t.Errorf("%s ListRunning = %v, %v; want an error, no listing", label, names, err)
				}
			}
			if kind != "refused" {
				if _, err := raw.ObserveLivenessSince("s", nil, time.Time{}); !errors.Is(err, runtime.ErrRuntimeUnavailable) {
					t.Errorf("ObserveLivenessSince err = %v, want ErrRuntimeUnavailable", err)
				}
			}
		})
	}
}

// The ssh provider is admissible by the latch's bar (PAR-SSH), raw and as
// production builds it: a fresh, error-bearing liveness read, an attested
// listing, an identity read and an attachment report.
func TestSSHMeetsTheV2RuntimeBar(t *testing.T) {
	raw := providerWith(&fakeRunner{})
	for label, sp := range map[string]runtime.Provider{"raw": raw, "seam-backed": newSeamBacked(raw)} {
		if !runtime.FreshReadable(sp) {
			t.Errorf("%s: cannot read fresh", label)
		}
		if !runtime.ListRunningAttested(sp) {
			t.Errorf("%s: listing not attested", label)
		}
		if o, ok := sp.(runtime.IdentityObserver); !ok || !o.IdentityObservable() {
			t.Errorf("%s: identity not observable", label)
		}
		if _, ok := sp.(runtime.SessionObjectKiller); !ok {
			t.Errorf("%s: no exact-object kills", label)
		}
		if !sp.Capabilities().CanReportAttachment {
			t.Errorf("%s: attachment not reported", label)
		}
	}
}

// A kill is the tmux provider's one re-check-and-kill command, run on the
// box, and each answer maps to its typed result; only the server's own "no
// such session" is gone. A missing server is not (the local provider's
// rule), nor any other failure.
// Kills: an unquoted or re-quoted command; a missing server read as gone; a
// refusal read as a kill.
func TestKillSessionObjectOnTheBox(t *testing.T) {
	for _, tc := range []struct {
		name, out, stderr string
		code              int
		corpse, zombie    runtime.SessionObjectKillResult
	}{
		{"killed", "", "", 0, runtime.SessionObjectKilled, runtime.SessionObjectKilled},
		{"refused", "refused 900 s\n", "", 0, runtime.SessionObjectLive, runtime.SessionObjectChanged},
		{"renamed", "refused 900 other\n", "", 0, runtime.SessionObjectRenamed, runtime.SessionObjectRenamed},
		{"reused id", "refused 901 s\n", "", 0, runtime.SessionObjectGone, runtime.SessionObjectGone},
		{"stale id, tmux 3.4", "refused  \n", "", 0, runtime.SessionObjectGone, runtime.SessionObjectGone},
		{"stale id, target error", "", "can't find session: $3\n", 1, runtime.SessionObjectGone, runtime.SessionObjectGone},
		{"no server", "", "no server running on /nonexistent/sock\n", 1, runtime.SessionObjectNotKilled, runtime.SessionObjectNotKilled},
		{"no socket", "", "error connecting to /nonexistent/sock (No such file or directory)\n", 1, runtime.SessionObjectNotKilled, runtime.SessionObjectNotKilled},
		{"unexpected output", "huh\n", "", 0, runtime.SessionObjectNotKilled, runtime.SessionObjectNotKilled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, r := stubBox(t, tc.out, tc.stderr, tc.code, "")
			corpse, corpseErr := p.KillCorpseObject("s", "$3", "900")
			zombie, zombieErr := p.KillZombieObject("s", "$3", "900", "100")
			if corpse != tc.corpse || zombie != tc.zombie || (corpseErr != nil) != (tc.corpse == runtime.SessionObjectNotKilled) || (zombieErr != nil) != (tc.zombie == runtime.SessionObjectNotKilled) {
				t.Errorf("corpse = %v, %v; zombie = %v, %v; want %v, %v", corpse, corpseErr, zombie, zombieErr, tc.corpse, tc.zombie)
			}
			want := "out=$(tmux " + shellQuote(runtime.TmuxKillSessionObjectArgs("$3", runtime.TmuxCorpseKillCondition("s", "900"))) + " 2>&1)"
			if len(r.calls) != 2 || !strings.Contains(r.calls[0][2], want) {
				t.Errorf("corpse kill ran %q, want a box script containing %q", r.calls, want)
			}
		})
	}
}

// Every value a kill embeds is validated first; nothing reaches the box
// otherwise.
func TestKillSessionObjectRefusesMalformedInputBeforeTheBox(t *testing.T) {
	f := &fakeRunner{}
	p := providerWith(f)
	for _, tc := range []struct{ name, id, created string }{
		{"s", "", "900"}, {"s", "3", "900"}, {"s", "$3;kill-server", "900"}, {"", "$3", "900"},
		{"a.b", "$3", "900"}, {"s", "$3", ""}, {"s", "$3", "1},#{1"},
	} {
		if got, err := p.KillCorpseObject(tc.name, tc.id, tc.created); got != runtime.SessionObjectNotKilled || !errors.Is(err, runtime.ErrInvalidSessionObject) {
			t.Errorf("KillCorpseObject(%q, %q, %q) = %v, %v; want ErrInvalidSessionObject", tc.name, tc.id, tc.created, got, err)
		}
		if got, err := p.KillZombieObject(tc.name, tc.id, tc.created, "100"); got != runtime.SessionObjectNotKilled || !errors.Is(err, runtime.ErrInvalidSessionObject) {
			t.Errorf("KillZombieObject(%q, %q, %q) = %v, %v; want ErrInvalidSessionObject", tc.name, tc.id, tc.created, got, err)
		}
	}
	for _, pid := range []string{"", "1,2", "#{pane_pid}"} {
		if got, err := p.KillZombieObject("s", "$3", "900", pid); got != runtime.SessionObjectNotKilled || !errors.Is(err, runtime.ErrInvalidSessionObject) {
			t.Errorf("KillZombieObject pid %q = %v, %v; want ErrInvalidSessionObject", pid, got, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("remote calls = %q, want none", f.calls)
	}
}

// The identity read returns the session's identity keys and only those: the
// box filters its environment, so no other value (a secret) crosses the
// connection. A session the box proves absent is not found; a box that
// cannot tell is an error, never an empty identity.
func TestObserveIdentityReadsOnlyIdentityKeys(t *testing.T) {
	env := "ANTHROPIC_API_KEY=sk-not-a-real-credential\nGC_SESSION_ID=gc-1\nGC_RUNTIME_EPOCH=2\nGC_INSTANCE_TOKEN=tok\n-GT_PROCESS_NAMES\nGC_SESSION_IDX=other\n"
	p, _ := stubBox(t, env, "", 0, "")
	got, err := p.ObserveIdentity("s")
	if err != nil {
		t.Fatalf("ObserveIdentity: %v", err)
	}
	want := map[string]string{"GC_SESSION_ID": "gc-1", "GC_RUNTIME_EPOCH": "2", "GC_INSTANCE_TOKEN": "tok"}
	if len(got) != len(want) {
		t.Fatalf("ObserveIdentity = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("ObserveIdentity[%s] = %q, want %q", k, got[k], v)
		}
	}

	p, _ = stubBox(t, "", "no such session: =s\n", 1, "")
	if _, err := p.ObserveIdentity("s"); !errors.Is(err, runtime.ErrSessionNotFound) {
		t.Errorf("absent ObserveIdentity err = %v, want ErrSessionNotFound", err)
	}
	p, _ = stubBox(t, "", "server exited unexpectedly\n", 1, "")
	if id, err := p.ObserveIdentity("s"); !errors.Is(err, runtime.ErrRuntimeUnavailable) || id != nil {
		t.Errorf("could-not-tell ObserveIdentity = %v, %v; want ErrRuntimeUnavailable", id, err)
	}
	p, _ = stubBox(t, "GC_OTHER=1\n", "", 0, "")
	if id, err := p.ObserveIdentity("s"); err != nil || id == nil || len(id) != 0 {
		t.Errorf("no-identity ObserveIdentity = %v, %v; want an empty identity", id, err)
	}
}

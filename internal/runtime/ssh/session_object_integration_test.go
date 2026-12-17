//go:build integration

package ssh

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/runtime"
)

// The v2 surface (PAR-SSH) end to end through the production connection
// (fake ssh, real tmux): the fresh read reports the session object, the
// identity read returns what Start set, a zombie and a corpse are killed by
// their exact object and nothing else is, and absence is read only on the
// box's own answer, through both "no such session" and "no server".
func TestSSHProviderV2SurfaceOnRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sp := NewSeamBacked(sshConformanceEndpoint(t))
	p := sp.(*seamBackedProvider).raw
	p.postStartSettle = 0
	ctx := context.Background()
	fresh := sp.(runtime.FreshLivenessObserver)
	killer := sp.(runtime.SessionObjectKiller)
	identity := sp.(runtime.IdentityObserver)

	start := func(name string) {
		t.Helper()
		cfg := runtime.Config{
			Command: "sleep 300",
			WorkDir: t.TempDir(),
			Env:     map[string]string{"GC_SESSION_ID": name + "-sid", "GC_INSTANCE_TOKEN": name + "-tok-not-a-real-credential"},
		}
		if err := sp.Start(ctx, name, cfg); err != nil {
			t.Fatalf("Start %s: %v", name, err)
		}
		t.Cleanup(func() { _ = p.Stop(name) })
	}
	observe := func(name string, names ...string) runtime.Liveness {
		t.Helper()
		live, err := fresh.ObserveLivenessSince(name, names, time.Now())
		if err != nil {
			t.Fatalf("ObserveLivenessSince(%s): %v", name, err)
		}
		return live
	}

	start("v2-a")
	start("v2-b")
	a := observe("v2-a", "sleep")
	if !a.Running || !a.Alive || !strings.HasPrefix(a.ObjectID, "$") || a.ObjectCreated == "" || a.PanePID == "" {
		t.Fatalf("v2-a = %+v, want running, alive, with its object and pane pid", a)
	}
	if z := observe("v2-a", "gc-no-such-agent"); !z.Running || z.Alive || z.ObjectID != a.ObjectID {
		t.Errorf("v2-a without its agent = %+v, want a running zombie of the same object", z)
	}
	if id, err := identity.ObserveIdentity("v2-a"); err != nil || id["GC_SESSION_ID"] != "v2-a-sid" || id["GC_INSTANCE_TOKEN"] != "v2-a-tok-not-a-real-credential" {
		t.Errorf("ObserveIdentity(v2-a) = %v, %v; want the identity Start set", id, err)
	}
	if names, err := sp.ListRunning("v2-"); err != nil || len(names) != 2 {
		t.Errorf("ListRunning = %v, %v; want both sessions", names, err)
	}

	// Refusals: a live pane is no corpse, another pid is not the zombie's,
	// and another creation time is another object.
	if res, err := killer.KillCorpseObject("v2-a", a.ObjectID, a.ObjectCreated); err != nil || res != runtime.SessionObjectLive {
		t.Errorf("KillCorpseObject(live) = %v, %v; want refused live", res, err)
	}
	if res, err := killer.KillZombieObject("v2-a", a.ObjectID, a.ObjectCreated, "1"); err != nil || res != runtime.SessionObjectChanged {
		t.Errorf("KillZombieObject(other pid) = %v, %v; want refused changed", res, err)
	}
	created, _ := strconv.Atoi(a.ObjectCreated)
	if res, err := killer.KillZombieObject("v2-a", a.ObjectID, strconv.Itoa(created-1), a.PanePID); err != nil || res != runtime.SessionObjectGone {
		t.Errorf("KillZombieObject(other creation) = %v, %v; want gone", res, err)
	}
	if !p.IsRunning("v2-a") {
		t.Fatal("a refused kill killed v2-a")
	}

	// The zombie kill; v2-a is then absent by the server's own answer.
	if res, err := killer.KillZombieObject("v2-a", a.ObjectID, a.ObjectCreated, a.PanePID); err != nil || res != runtime.SessionObjectKilled {
		t.Fatalf("KillZombieObject = %v, %v; want killed", res, err)
	}
	if live := observe("v2-a", "sleep"); live != (runtime.Liveness{}) {
		t.Errorf("v2-a after its kill = %+v, want absent", live)
	}
	if _, err := identity.ObserveIdentity("v2-a"); !errors.Is(err, runtime.ErrSessionNotFound) {
		t.Errorf("ObserveIdentity(v2-a) after its kill: %v, want ErrSessionNotFound", err)
	}

	// A corpse: remain-on-exit keeps v2-b's pane after its process dies.
	if _, code, err := p.tmux(ctx, "v2-b", "set-option", "-w", "-t", paneTarget("v2-b"), "remain-on-exit", "on"); err != nil || code != 0 {
		t.Fatalf("remain-on-exit: %d, %v", code, err)
	}
	b := observe("v2-b")
	pid, _ := strconv.Atoi(b.PanePID)
	if pid <= 0 {
		t.Fatalf("v2-b pane pid %q", b.PanePID)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	deadline := time.Now().Add(10 * time.Second)
	for !observe("v2-b").Corpse && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	corpse := observe("v2-b", "sleep")
	if !corpse.Corpse || corpse.Running || corpse.ObjectID != b.ObjectID || corpse.PanePID != "" {
		t.Fatalf("v2-b after its agent died = %+v, want a corpse of object %s", corpse, b.ObjectID)
	}
	if res, err := killer.KillCorpseObject("v2-b", corpse.ObjectID, corpse.ObjectCreated); err != nil || res != runtime.SessionObjectKilled {
		t.Fatalf("KillCorpseObject = %v, %v; want killed", res, err)
	}

	// The last session gone, the server exits: absence by "no server".
	deadline = time.Now().Add(10 * time.Second)
	for {
		names, err := sp.ListRunning("")
		if err == nil && len(names) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ListRunning with no server = %v, %v; want an empty, complete listing", names, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if live := observe("v2-b"); live != (runtime.Liveness{}) {
		t.Errorf("v2-b with no server = %+v, want absent", live)
	}
	if res, err := killer.KillCorpseObject("v2-b", corpse.ObjectID, corpse.ObjectCreated); res != runtime.SessionObjectNotKilled || err == nil {
		t.Errorf("KillCorpseObject with no server = %v, %v; want not killed (the local provider's rule)", res, err)
	}
}

// A live tmux server whose socket file was removed answers "error connecting"
// exactly as a dead one does; where the box lists its bound unix sockets
// (Linux), that is could-not-tell, never absent. Kills: a box's live sessions
// read gone, then reaped and started twice, because a temp cleaner removed
// the server's socket.
func TestSSHProviderRemovedSocketIsNotAbsentOnRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	if _, err := os.Stat("/proc/net/unix"); err != nil {
		t.Skip("no /proc/net/unix on this host")
	}
	p := NewProvider(sshConformanceEndpoint(t))
	p.postStartSettle = 0
	ctx := context.Background()
	if err := p.Start(ctx, "v2-c", runtime.Config{Command: "sleep 300", WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	out, _, err := p.tmux(ctx, "v2-c", "display-message", "-p", "-t", "=v2-c:", "#{socket_path} #{pid}")
	sock, serverPID, _ := strings.Cut(strings.TrimSpace(out), " ")
	if err != nil || sock == "" {
		t.Fatalf("socket path = %q, %v", out, err)
	}
	pid, _ := strconv.Atoi(serverPID)
	t.Cleanup(func() {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	})
	if err := os.Remove(sock); err != nil {
		t.Fatalf("removing the socket: %v", err)
	}
	if live, err := p.ObserveLivenessSince("v2-c", nil, time.Now()); !errors.Is(err, runtime.ErrRuntimeUnavailable) || live.Present() {
		t.Errorf("ObserveLivenessSince with the socket removed = %+v, %v; want could-not-tell", live, err)
	}
	if names, err := p.ListRunning(""); !errors.Is(err, runtime.ErrRuntimeUnavailable) || names != nil {
		t.Errorf("ListRunning with the socket removed = %v, %v; want could-not-tell", names, err)
	}
}

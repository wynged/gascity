package ssh

import (
	"context"
	"errors"
	"testing"

	"github.com/gastownhall/gascity/internal/runtime"
)

// gs-0ea: gc inside a hill session (gc runtime drain-ack) built the city's
// ssh:hill provider and ssh'd from hill to hill, which has no key for itself:
// the ack failed "Permission denied (publickey)" and the ant could not exit.
// The session's own box answers its runtime verbs locally.

// box.invalid never resolves, so a call that went to ssh would fail; the
// local runner answers without the network.
var unreachableBox = Endpoint{User: "u", Host: "box.invalid", Port: 2222}

func TestNew_OnItsOwnBoxRunsCommandsLocally(t *testing.T) {
	t.Setenv(boxEnv, unreachableBox.boxID())
	c := New(unreachableBox)
	out, code, err := c.Exec(context.Background(), "s", []string{"sh", "-c", `printf %s "$1"; exit 3`, "sh", "it's local"})
	if err != nil {
		t.Fatalf("Exec on the session's own box: %v", err)
	}
	if code != 3 || string(out) != "it's local" {
		t.Fatalf("Exec = (%q, %d), want (%q, 3)", out, code, "it's local")
	}
	// Stdin reaches a local script as it does a remote one.
	out, code, err = c.execScript(context.Background(), []byte("echo from-stdin"))
	if err != nil || code != 0 || string(out) != "from-stdin\n" {
		t.Fatalf("execScript = (%q, %d, %v), want (\"from-stdin\\n\", 0, nil)", out, code, err)
	}
}

func TestNew_MarkerForAnotherBoxStaysOnSSH(t *testing.T) {
	for name, marker := range map[string]string{
		"no marker":     "",
		"other host":    "u@other:2222",
		"other user":    "v@box.invalid:2222",
		"other port":    "u@box.invalid:22",
		"port left off": "u@box.invalid",
		"host only":     "box.invalid",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(boxEnv, marker)
			if _, ok := New(unreachableBox).run.(*shellRunner); !ok {
				t.Fatalf("marker %q chose %T for %s, want the ssh client", marker, New(unreachableBox).run, unreachableBox.boxID())
			}
		})
	}
}

func TestLocalRunner_CommandThatCannotStartIsUnavailable(t *testing.T) {
	t.Setenv(boxEnv, unreachableBox.boxID())
	_, code, err := New(unreachableBox).Exec(context.Background(), "s", []string{"gc-no-such-command-gs-0ea"})
	if !errors.Is(err, runtime.ErrRuntimeUnavailable) || code != -1 {
		t.Fatalf("Exec of a missing command = (%d, %v), want (-1, ErrRuntimeUnavailable)", code, err)
	}
}

func TestLocalRunner_CancelledContextIsUnavailable(t *testing.T) {
	t.Setenv(boxEnv, unreachableBox.boxID())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := New(unreachableBox).Exec(ctx, "s", []string{"sleep", "5"})
	if !errors.Is(err, runtime.ErrRuntimeUnavailable) {
		t.Fatalf("Exec under a cancelled context: %v, want ErrRuntimeUnavailable", err)
	}
}

// The ssh runtime names the box in every session it starts or relaunches, so
// gc inside the session knows which endpoint is its own. A value the
// controller's env carried is replaced, never passed through.
func TestProvider_SessionEnvNamesItsBox(t *testing.T) {
	p := providerWith(&fakeRunner{})
	env, err := p.projectSessionEnv(map[string]string{"GC_AGENT": "a", boxEnv: "stale@elsewhere"})
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	if got, want := env[boxEnv], "u@box"; got != want {
		t.Fatalf("%s = %q, want %q", boxEnv, got, want)
	}
	if !runtime.ArgvSafeEnvKey(boxEnv) {
		t.Fatalf("%s names a host; it must ride tmux -e, not force a staged secret file", boxEnv)
	}
}

func TestEndpoint_BoxID(t *testing.T) {
	for _, tc := range []struct {
		ep   Endpoint
		want string
	}{
		{Endpoint{Host: "hill"}, "hill"},
		{Endpoint{User: "u", Host: "hill"}, "u@hill"},
		{Endpoint{User: "u", Host: "hill", Port: 2222}, "u@hill:2222"},
		{Endpoint{Host: "::1", Port: 22}, "[::1]:22"},
	} {
		if got := tc.ep.boxID(); got != tc.want {
			t.Errorf("%+v.boxID() = %q, want %q", tc.ep, got, tc.want)
		}
	}
}

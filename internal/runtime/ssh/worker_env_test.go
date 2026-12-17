package ssh

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/runtime"
)

// identityEnv is the per-incarnation env cmd/gc assembles from a session row
// (session.RuntimeEnv): the id and the row's generation the bearer is minted
// for.
func identityEnv() map[string]string {
	return map[string]string{
		"GC_SESSION_ID":         "gs-abc",
		runtime.RuntimeEpochEnv: "7",
		"GC_AGENT":              "worker",
	}
}

// recordingMinter returns a minter that records its calls and answers a
// token derived from them.
func recordingMinter(calls *[]string) WorkerBearerMinter {
	return func(sessionID string, generation int) (string, error) {
		*calls = append(*calls, sessionID)
		return "gcb1." + sessionID + "." + strconv.Itoa(generation) + ".mac-secret", nil
	}
}

func TestProvider_ProjectSessionEnvAddsWorkerAPIWhenPortSet(t *testing.T) {
	var calls []string
	p := NewProvider(Endpoint{User: "u", Host: "box"},
		WithWorkerAPIPort("18373"),
		WithWorkerBearerMinter(recordingMinter(&calls)),
		WithControllerCity("hy", "/home/op/city_hy"),
	)
	cfgEnv := identityEnv()
	original := maps.Clone(cfgEnv)
	got, err := p.projectSessionEnv(cfgEnv)
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	if !maps.Equal(cfgEnv, original) {
		t.Fatalf("projectSessionEnv mutated cfgEnv: %v", cfgEnv)
	}
	for k, want := range map[string]string{
		workerAPIEnv:             "http://127.0.0.1:18373",
		workerCityEnv:            "hy",
		workerTokenEnv:           "gcb1.gs-abc.7.mac-secret",
		remoteStageControllerEnv: "/home/op/city_hy",
		remoteStageCityEnv:       "hy",
		boxEnv:                   "u@box",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	if len(calls) != 1 || calls[0] != "gs-abc" {
		t.Errorf("minter calls = %v, want one for gs-abc", calls)
	}
}

func TestProvider_ProjectSessionEnvWithoutWorkerPortAddsNoWorkerEnv(t *testing.T) {
	var calls []string
	p := NewProvider(Endpoint{User: "u", Host: "box"},
		WithWorkerBearerMinter(recordingMinter(&calls)),
		WithControllerCity("hy", "/home/op/city_hy"),
	)
	got, err := p.projectSessionEnv(identityEnv())
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	for _, k := range []string{workerAPIEnv, workerCityEnv, workerTokenEnv} {
		if _, ok := got[k]; ok {
			t.Errorf("%s projected without [session.ssh] api_port: %q", k, got[k])
		}
	}
	if len(calls) != 0 {
		t.Errorf("minter called without api_port: %v", calls)
	}
	// The remote-stage marker does not depend on the worker transport.
	if got[remoteStageControllerEnv] != "/home/op/city_hy" || got[remoteStageCityEnv] != "hy" {
		t.Errorf("remote-stage env = (%q, %q), want (/home/op/city_hy, hy)", got[remoteStageControllerEnv], got[remoteStageCityEnv])
	}
}

func TestProvider_ProjectSessionEnvWorkerAPIFailsLoudly(t *testing.T) {
	okMinter := func(string, int) (string, error) { return "gcb1.x.1.y", nil }
	for name, tc := range map[string]struct {
		opts []Option
		env  map[string]string
		want string
	}{
		"no minter": {
			opts: []Option{WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c")},
			env:  identityEnv(),
			want: "no worker bearer minter",
		},
		"minter fails": {
			opts: []Option{WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c"), WithWorkerBearerMinter(func(string, int) (string, error) {
				return "", errors.New("key unreadable")
			})},
			env:  identityEnv(),
			want: "key unreadable",
		},
		"minter returns empty": {
			opts: []Option{WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c"), WithWorkerBearerMinter(func(string, int) (string, error) {
				return "", nil
			})},
			env:  identityEnv(),
			want: "empty worker bearer",
		},
		"no session id": {
			opts: []Option{WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c"), WithWorkerBearerMinter(okMinter)},
			env:  map[string]string{runtime.RuntimeEpochEnv: "3"},
			want: "GC_SESSION_ID",
		},
		"no generation": {
			opts: []Option{WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c"), WithWorkerBearerMinter(okMinter)},
			env:  map[string]string{"GC_SESSION_ID": "gs-abc"},
			want: runtime.RuntimeEpochEnv,
		},
		"bad generation": {
			opts: []Option{WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c"), WithWorkerBearerMinter(okMinter)},
			env:  map[string]string{"GC_SESSION_ID": "gs-abc", runtime.RuntimeEpochEnv: "zero"},
			want: runtime.RuntimeEpochEnv,
		},
		"no city name": {
			opts: []Option{WithWorkerAPIPort("18373"), WithWorkerBearerMinter(okMinter)},
			env:  identityEnv(),
			want: "city name",
		},
		"bad port": {
			opts: []Option{WithWorkerAPIPort("70000"), WithControllerCity("hy", "/c"), WithWorkerBearerMinter(okMinter)},
			env:  identityEnv(),
			want: "[session.ssh] api_port",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := NewProvider(Endpoint{User: "u", Host: "box"}, tc.opts...)
			_, err := p.projectSessionEnv(tc.env)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("projectSessionEnv error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// The minted bearer must never appear in an error, even one built from the
// minter's own failure text.
func TestProvider_ProjectSessionEnvWorkerErrorNeverEchoesEnv(t *testing.T) {
	p := NewProvider(Endpoint{User: "u", Host: "box"}, WithWorkerAPIPort("18373"), WithControllerCity("hy", "/c"),
		WithWorkerBearerMinter(func(string, int) (string, error) { return "", errors.New("boom") }))
	env := identityEnv()
	env["GC_WORKER_TOKEN"] = "stale-secret-from-config"
	_, err := p.projectSessionEnv(env)
	if err == nil || strings.Contains(err.Error(), "stale-secret-from-config") {
		t.Fatalf("error = %v, want a failure that does not echo env values", err)
	}
}

func TestProvider_RemoteStageFallsBackToSessionCityEnv(t *testing.T) {
	p := NewProvider(Endpoint{User: "u", Host: "box"})
	env := identityEnv()
	env["GC_CITY_PATH"] = "/srv/city"
	got, err := p.projectSessionEnv(env)
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	if got[remoteStageControllerEnv] != "/srv/city" || got[remoteStageCityEnv] != "city" {
		t.Errorf("remote-stage env = (%q, %q), want (/srv/city, city)", got[remoteStageControllerEnv], got[remoteStageCityEnv])
	}

	// No controller city known: no marker, as k8s.
	got, err = p.projectSessionEnv(identityEnv())
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	if _, ok := got[remoteStageControllerEnv]; ok {
		t.Errorf("remote-stage marker projected with no controller city: %v", got)
	}
}

// The worker env and the remote-stage marker sit beside the Dolt forward and
// the box marker; none displaces another.
func TestProvider_WorkerEnvKeepsDoltForwardAndBoxMarker(t *testing.T) {
	p := NewProvider(Endpoint{User: "u", Host: "box", Port: 2222},
		WithDoltPort("13307"),
		WithWorkerAPIPort("18373"),
		WithWorkerBearerMinter(func(string, int) (string, error) { return "gcb1.gs-abc.7.m", nil }),
		WithControllerCity("hy", "/home/op/city_hy"),
	)
	env := identityEnv()
	env["GC_DOLT_MANAGED_LOCAL"] = "1"
	got, err := p.projectSessionEnv(env)
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	for k, want := range map[string]string{
		"GC_DOLT_HOST":   "127.0.0.1",
		"GC_DOLT_PORT":   "13307",
		forwardedDoltEnv: "1",
		boxEnv:           "u@box:2222",
		workerAPIEnv:     "http://127.0.0.1:18373",
		workerTokenEnv:   "gcb1.gs-abc.7.m",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

// GC_WORKER_TOKEN is a credential: Start stages it in the private env file
// and never puts it on a command line, while the inert worker URL and the
// remote-stage marker may ride argv.
func TestProvider_StartStagesWorkerTokenOffArgv(t *testing.T) {
	const token = "gcb1.gs-abc.7.SECRETMAC"
	created := false
	f := &fakeRunner{respond: answerStaging(func(argv []string) ([]byte, int, error) {
		switch {
		case isTmux("has-session")(argv):
			if created {
				return nil, 0, nil
			}
			return nil, 1, nil
		case isTmux("start-server")(argv):
			created = true
		}
		return nil, 0, nil
	})}
	p := NewProvider(Endpoint{User: "u", Host: "box"},
		WithWorkerAPIPort("18373"),
		WithWorkerBearerMinter(func(string, int) (string, error) { return token, nil }),
		WithControllerCity("hy", "/home/op/city_hy"),
	)
	p.conn.run = f
	err := p.Start(context.Background(), "s", runtime.Config{
		Command:      "agent",
		WorkDir:      "/w",
		Env:          identityEnv(),
		PreStart:     []string{"true"},
		SessionSetup: []string{"gc version"},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	script := stdinFor(f, isStagingScript)
	if !strings.Contains(script, "GC_WORKER_TOKEN="+shellQuote([]string{token})) {
		t.Errorf("staged env.sh missing GC_WORKER_TOKEN\nscript:\n%s", script)
	}
	if !strings.Contains(script, tmuxQuote("GC_WORKER_TOKEN="+token)) {
		t.Errorf("staged session.tmux missing GC_WORKER_TOKEN\nscript:\n%s", script)
	}
	for i, call := range f.calls {
		if isStagingScript(call) {
			continue
		}
		if joined := strings.Join(call, " "); strings.Contains(joined, token) {
			t.Fatalf("call %d put the worker bearer on a command line: %q", i, joined)
		}
	}
	call := firstCall(f, func(argv []string) bool {
		return len(argv) == 3 && argv[0] == "sh" && argv[1] == "-c" && strings.HasSuffix(argv[2], "gc version")
	})
	if call == nil {
		t.Fatal("missing SessionSetup call")
	}
	if !strings.Contains(call[2], ". '"+stagedDir+"/env.sh'") {
		t.Errorf("SessionSetup prelude does not source the staged env:\n%s", call[2])
	}
	// The worker URL, the city and the remote-stage marker are inert and
	// ride the prelude in the clear.
	for _, want := range []string{
		"export GC_WORKER_API='http://127.0.0.1:18373'",
		"export GC_WORKER_CITY='hy'",
		"export GC_REMOTE_STAGE_CONTROLLER='/home/op/city_hy'",
		"export GC_REMOTE_STAGE_CITY='hy'",
	} {
		if !strings.Contains(call[2], want) {
			t.Errorf("SessionSetup prelude missing %q:\n%s", want, call[2])
		}
	}
}

// The remote-stage marker is inert: a session that carries no credential
// still starts with no staging, so a box with no writable temp dir keeps
// starting such sessions.
func TestProvider_RemoteStageMarkerNeedsNoStaging(t *testing.T) {
	created := false
	f := &fakeRunner{respond: func(argv []string) ([]byte, int, error) {
		switch {
		case isTmux("has-session")(argv):
			if created {
				return nil, 0, nil
			}
			return nil, 1, nil
		case isTmux("new-session")(argv):
			created = true
		}
		return nil, 0, nil
	}}
	p := NewProvider(Endpoint{User: "u", Host: "box"}, WithControllerCity("hy", "/home/op/city_hy"))
	p.conn.run = f
	if err := p.Start(context.Background(), "s", runtime.Config{Command: "agent", Env: map[string]string{"GC_AGENT": "w"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if firstCall(f, isStagingScript) != nil {
		t.Fatal("Start staged env for a session with only the inert remote-stage marker")
	}
	ns := firstCall(f, isTmux("new-session"))
	joined := strings.Join(ns, " ")
	for _, want := range []string{"GC_REMOTE_STAGE_CONTROLLER=/home/op/city_hy", "GC_REMOTE_STAGE_CITY=hy"} {
		if !strings.Contains(joined, want) {
			t.Errorf("new-session missing -e %s: %q", want, joined)
		}
	}
}

// A mint failure aborts Start before the box is contacted.
func TestProvider_StartFailsBeforeContactingBoxWhenMintFails(t *testing.T) {
	f := &fakeRunner{}
	p := NewProvider(Endpoint{User: "u", Host: "box"},
		WithWorkerAPIPort("18373"),
		WithWorkerBearerMinter(func(string, int) (string, error) { return "", errors.New("no key") }),
		WithControllerCity("hy", "/c"),
	)
	p.conn.run = f
	err := p.Start(context.Background(), "s", runtime.Config{Command: "agent", Env: identityEnv()})
	if err == nil || !strings.Contains(err.Error(), "no key") {
		t.Fatalf("Start error = %v, want the mint failure", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("Start issued %d remote calls after a mint failure; want 0: %v", len(f.calls), f.calls)
	}
}

// Relaunch re-mints for the generation it is handed: the setup prelude sees
// the current incarnation's bearer.
func TestProvider_RelaunchMintsForCurrentGeneration(t *testing.T) {
	var gens []int
	f := &fakeRunner{respond: answerStaging(nil)}
	p := NewProvider(Endpoint{User: "u", Host: "box"},
		WithWorkerAPIPort("18373"),
		WithWorkerBearerMinter(func(_ string, generation int) (string, error) {
			gens = append(gens, generation)
			return "gcb1.tok", nil
		}),
		WithControllerCity("hy", "/c"),
	)
	p.conn.run = f
	env := identityEnv()
	env[runtime.RuntimeEpochEnv] = "9"
	if err := p.Relaunch(context.Background(), "s", runtime.Config{Command: "agent", Env: env}); err != nil {
		t.Fatalf("Relaunch: %v", err)
	}
	if len(gens) != 1 || gens[0] != 9 {
		t.Fatalf("minted generations = %v, want [9]", gens)
	}
}

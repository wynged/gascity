package ssh

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/runtime"
	"github.com/gastownhall/gascity/internal/runtime/runtimetest"
)

func TestProjectedSSHDoltEnv_WithheldManagedLocal(t *testing.T) {
	cfgEnv := runtimetest.WithheldManagedDoltEnv()
	cfgEnv["GC_AGENT"] = "worker"
	cfgEnv["GC_DOLT_USER"] = "root"
	cfgEnv["GC_DOLT_PASSWORD"] = "secret-pw"
	original := maps.Clone(cfgEnv)

	got, err := projectSessionEnv(cfgEnv, "13307")
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	if !maps.Equal(cfgEnv, original) {
		t.Fatalf("projectSessionEnv mutated caller cfgEnv: got %v, want %v", cfgEnv, original)
	}

	wantPresent := map[string]string{
		"GC_DOLT_HOST":             "127.0.0.1",
		"GC_DOLT_PORT":             "13307",
		"BEADS_DOLT_SERVER_HOST":   "127.0.0.1",
		"BEADS_DOLT_SERVER_PORT":   "13307",
		"BEADS_DOLT_AUTO_START":    "0",
		"BEADS_DOLT_SHARED_SERVER": "0",
		"BD_DOLT_SHARED_SERVER":    "false",
		"GC_AGENT":                 "worker",
		"GC_DOLT_USER":             "root",
		"GC_DOLT_PASSWORD":         "secret-pw",
	}
	for k, want := range wantPresent {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	for _, stripped := range []string{"GC_DOLT_MANAGED_LOCAL", "BEADS_DOLT_SERVER_SOCKET", "BEADS_DOLT_PORT"} {
		if v, ok := got[stripped]; ok {
			t.Errorf("%s = %q reached remote session env; want stripped", stripped, v)
		}
	}
}

func TestProjectedSSHDoltEnv_ControllerLocalTargets(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "port-only blank host",
			env: map[string]string{
				"GC_DOLT_PORT":          "31364",
				"BEADS_DOLT_PORT":       "31364",
				"BEADS_DOLT_AUTO_START": "1",
			},
		},
		{
			name: "127.0.0.1 loopback",
			env: map[string]string{
				"GC_DOLT_HOST": "127.0.0.1",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "127.0.0.2 loopback range",
			env: map[string]string{
				"GC_DOLT_HOST": "127.0.0.2",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "localhost mixed case",
			env: map[string]string{
				"GC_DOLT_HOST": " LOCALHOST ",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "ipv6 loopback",
			env: map[string]string{
				"GC_DOLT_HOST": "::1",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "bracketed ipv6 loopback",
			env: map[string]string{
				"GC_DOLT_HOST": "[::1]",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "unspecified ipv4",
			env: map[string]string{
				"GC_DOLT_HOST": "0.0.0.0",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "unspecified ipv6",
			env: map[string]string{
				"GC_DOLT_HOST": "::",
				"GC_DOLT_PORT": "31364",
			},
		},
		{
			name: "controller-local unix socket",
			env: map[string]string{
				"BEADS_DOLT_SERVER_SOCKET": "/run/gc/dolt.sock",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectSessionEnv(tc.env, " 14307 ")
			if err != nil {
				t.Fatalf("projectSessionEnv: %v", err)
			}
			for k, want := range map[string]string{
				"GC_DOLT_HOST":           "127.0.0.1",
				"GC_DOLT_PORT":           "14307",
				"BEADS_DOLT_SERVER_HOST": "127.0.0.1",
				"BEADS_DOLT_SERVER_PORT": "14307",
				"BEADS_DOLT_AUTO_START":  "0",
			} {
				if got[k] != want {
					t.Errorf("%s = %q, want %q", k, got[k], want)
				}
			}
			for _, stripped := range []string{"GC_DOLT_MANAGED_LOCAL", "BEADS_DOLT_SERVER_SOCKET", "BEADS_DOLT_PORT"} {
				if v, ok := got[stripped]; ok {
					t.Errorf("%s = %q reached remote session env; want stripped", stripped, v)
				}
			}
		})
	}
}

func TestProjectedSSHDoltEnv_FailsWithoutValidBoxPort(t *testing.T) {
	targets := []struct {
		name string
		env  map[string]string
	}{
		{"withheld managed local", runtimetest.WithheldManagedDoltEnv()},
		{"port-only", map[string]string{"GC_DOLT_PORT": "31364"}},
		{"loopback host", map[string]string{"GC_DOLT_HOST": "127.0.0.1", "GC_DOLT_PORT": "31364"}},
		{"unix socket", map[string]string{"BEADS_DOLT_SERVER_SOCKET": "/run/gc/dolt.sock"}},
	}

	for _, target := range targets {
		for _, port := range []string{"", "   ", "0", "-1", "65536", "notaport"} {
			t.Run(target.name+"/port="+port, func(t *testing.T) {
				_, err := projectSessionEnv(target.env, port)
				if err == nil {
					t.Fatalf("expected error for %s with boxPort=%q", target.name, port)
				}
				if !strings.Contains(err.Error(), "[session.ssh] dolt_port") {
					t.Errorf("error = %q, want mention of [session.ssh] dolt_port", err.Error())
				}
			})
		}
	}
}

func TestProjectedSSHDoltEnv_OmitsDoltForEmptyTargetWithoutManagedLocalMarker(t *testing.T) {
	cfgEnv := runtimetest.WithheldManagedDoltEnv()
	cfgEnv["GC_AGENT"] = "worker"
	cfgEnv["GC_DOLT_MANAGED_LOCAL"] = ""

	got, err := projectSessionEnv(cfgEnv, "")
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	for _, key := range []string{
		"GC_DOLT_HOST",
		"GC_DOLT_PORT",
		"GC_DOLT_MANAGED_LOCAL",
		"BEADS_DOLT_SERVER_HOST",
		"BEADS_DOLT_SERVER_PORT",
		"BEADS_DOLT_SERVER_SOCKET",
		"BEADS_DOLT_PORT",
		"BEADS_DOLT_AUTO_START",
	} {
		if v, ok := got[key]; ok {
			t.Errorf("%s = %q projected for a session env without a Dolt target", key, v)
		}
	}
	if got["GC_AGENT"] != "worker" {
		t.Errorf("GC_AGENT = %q, want worker", got["GC_AGENT"])
	}
}

// A managed city whose controller resolved no port to withhold sends the
// session no Dolt target at all; with a box port configured the box must still
// be pointed at the tunnel, or box-side gc starts its own Dolt (gs-5l6).
func TestProjectedSSHDoltEnv_ProjectsEmptyTargetToBoxPortWhenConfigured(t *testing.T) {
	cfgEnv := runtimetest.WithheldManagedDoltEnv()
	cfgEnv["GC_AGENT"] = "worker"
	cfgEnv["GC_DOLT_MANAGED_LOCAL"] = ""

	got, err := projectSessionEnv(cfgEnv, "40000")
	if err != nil {
		t.Fatalf("projectSessionEnv: %v", err)
	}
	want := map[string]string{
		"GC_DOLT_HOST":           "127.0.0.1",
		"GC_DOLT_PORT":           "40000",
		"BEADS_DOLT_SERVER_HOST": "127.0.0.1",
		"BEADS_DOLT_SERVER_PORT": "40000",
		"BEADS_DOLT_AUTO_START":  "0",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, key := range []string{"GC_DOLT_MANAGED_LOCAL", "BEADS_DOLT_SERVER_SOCKET", "BEADS_DOLT_PORT"} {
		if v, ok := got[key]; ok {
			t.Errorf("%s = %q reached the box", key, v)
		}
	}
	if got["GC_AGENT"] != "worker" {
		t.Errorf("GC_AGENT = %q, want worker", got["GC_AGENT"])
	}
}

func TestProjectedSSHDoltEnv_PreservesExplicitRemoteHost(t *testing.T) {
	tests := []struct {
		name string
		host string
		port string
	}{
		{"dns host", "dolt.example.com", "3308"},
		{"remote ip", "192.0.2.10", "3307"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfgEnv := map[string]string{
				"GC_AGENT":                 "worker",
				"GC_DOLT_HOST":             tc.host,
				"GC_DOLT_PORT":             tc.port,
				"GC_DOLT_MANAGED_LOCAL":    "1",
				"BEADS_DOLT_SERVER_HOST":   "stale.example.com",
				"BEADS_DOLT_SERVER_PORT":   "9999",
				"BEADS_DOLT_SERVER_SOCKET": "/run/gc/stale.sock",
				"BEADS_DOLT_PORT":          "9999",
			}
			got, err := projectSessionEnv(cfgEnv, "")
			if err != nil {
				t.Fatalf("projectSessionEnv: %v", err)
			}
			for k, want := range map[string]string{
				"GC_DOLT_HOST":           tc.host,
				"GC_DOLT_PORT":           tc.port,
				"BEADS_DOLT_SERVER_HOST": tc.host,
				"BEADS_DOLT_SERVER_PORT": tc.port,
				"BEADS_DOLT_AUTO_START":  "0",
				"GC_AGENT":               "worker",
			} {
				if got[k] != want {
					t.Errorf("%s = %q, want %q", k, got[k], want)
				}
			}
			for _, stripped := range []string{"GC_DOLT_MANAGED_LOCAL", "BEADS_DOLT_SERVER_SOCKET", "BEADS_DOLT_PORT"} {
				if v, ok := got[stripped]; ok {
					t.Errorf("%s = %q reached remote session env; want stripped", stripped, v)
				}
			}
		})
	}
}

func TestProjectedSSHDoltEnv_RejectsHostOnlyTarget(t *testing.T) {
	for _, host := range []string{"dolt.example.com", "127.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			_, err := projectSessionEnv(map[string]string{
				"GC_AGENT":     "worker",
				"GC_DOLT_HOST": host,
			}, "13307")
			if err == nil {
				t.Fatal("expected host-only GC_DOLT_HOST projection to fail")
			}
			if got := err.Error(); got != "requires both GC_DOLT_HOST and GC_DOLT_PORT when GC_DOLT_HOST is set" {
				t.Fatalf("error = %q", got)
			}
		})
	}
}

func TestProvider_StartProjectsWithheldDoltEnv(t *testing.T) {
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

	cfgEnv := runtimetest.WithheldManagedDoltEnv()
	cfgEnv["GC_AGENT"] = "worker"
	original := maps.Clone(cfgEnv)

	cfg := runtime.Config{
		Command:      "agent",
		WorkDir:      "/w",
		Env:          cfgEnv,
		PreStart:     []string{"bd status"},
		SessionSetup: []string{"bd ready"},
	}
	p := NewProvider(Endpoint{User: "u", Host: "box"}, WithDoltPort("13307"))
	p.conn.run = f
	if err := p.Start(context.Background(), "s", cfg); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !maps.Equal(cfgEnv, original) {
		t.Fatalf("Start mutated caller cfg.Env: got %v, want %v", cfgEnv, original)
	}

	script := stdinFor(f, isStagingScript)
	if script == "" {
		t.Fatal("expected staging script to be written for projected Dolt env")
	}

	// Staged env.sh exports the non-argv-safe Dolt keys for PreStart / SessionSetup.
	for _, want := range []string{
		"GC_DOLT_HOST=" + shellQuote([]string{"127.0.0.1"}),
		"BEADS_DOLT_SERVER_HOST=" + shellQuote([]string{"127.0.0.1"}),
		"BEADS_DOLT_SERVER_PORT=" + shellQuote([]string{"13307"}),
		"BEADS_DOLT_AUTO_START=" + shellQuote([]string{"0"}),
		"BEADS_DOLT_SHARED_SERVER=" + shellQuote([]string{"0"}),
		"BD_DOLT_SHARED_SERVER=" + shellQuote([]string{"false"}),
	} {
		if !strings.Contains(script, want) {
			t.Errorf("staging script missing env.sh entry %q\nscript:\n%s", want, script)
		}
	}

	// Staged session.tmux sets the full projected Dolt target on the tmux session.
	for _, want := range []string{
		tmuxQuote("GC_DOLT_HOST=127.0.0.1"),
		tmuxQuote("GC_DOLT_PORT=13307"),
		tmuxQuote("BEADS_DOLT_SERVER_HOST=127.0.0.1"),
		tmuxQuote("BEADS_DOLT_SERVER_PORT=13307"),
		tmuxQuote("BEADS_DOLT_AUTO_START=0"),
		tmuxQuote("BEADS_DOLT_SHARED_SERVER=0"),
		tmuxQuote("BD_DOLT_SHARED_SERVER=false"),
	} {
		if !strings.Contains(script, want) {
			t.Errorf("staging script missing session.tmux entry %q\nscript:\n%s", want, script)
		}
	}

	// Controller-only marker and local socket/legacy port must never reach the box.
	for _, forbidden := range []string{"GC_DOLT_MANAGED_LOCAL", "BEADS_DOLT_SERVER_SOCKET", "BEADS_DOLT_PORT="} {
		if strings.Contains(script, forbidden) {
			t.Errorf("staging script must not contain %q\nscript:\n%s", forbidden, script)
		}
	}

	// PreStart and SessionSetup preludes must export GC_DOLT_PORT=13307 and source env.sh.
	for _, cmd := range []string{"bd status", "bd ready"} {
		call := firstCall(f, func(argv []string) bool {
			return len(argv) == 3 && argv[0] == "sh" && argv[1] == "-c" && strings.HasSuffix(argv[2], cmd)
		})
		if call == nil {
			t.Fatalf("missing sh -c call for %q", cmd)
		}
		if !strings.Contains(call[2], "export GC_DOLT_PORT='13307'") {
			t.Errorf("%q prelude missing projected GC_DOLT_PORT:\n%s", cmd, call[2])
		}
		if !strings.Contains(call[2], ". '"+stagedDir+"/env.sh'") {
			t.Errorf("%q prelude missing staged env.sh source:\n%s", cmd, call[2])
		}
		if strings.Contains(call[2], "GC_DOLT_MANAGED_LOCAL") {
			t.Errorf("%q prelude leaked GC_DOLT_MANAGED_LOCAL:\n%s", cmd, call[2])
		}
	}
}

func TestProvider_StartFailsLoudlyWithWithheldDoltAndNoBoxPort(t *testing.T) {
	f := &fakeRunner{}
	cfg := runtime.Config{
		Command: "agent",
		WorkDir: "/w",
		Env:     runtimetest.WithheldManagedDoltEnv(),
	}
	err := providerWith(f).Start(context.Background(), "s", cfg)
	if err == nil {
		t.Fatal("Start succeeded without [session.ssh] dolt_port on a withheld Dolt target; want loud failure")
	}
	if !strings.Contains(err.Error(), "[session.ssh] dolt_port") {
		t.Errorf("Start error = %q, want mention of [session.ssh] dolt_port", err.Error())
	}
	if len(f.calls) != 0 {
		t.Errorf("Start issued %d remote calls after Dolt projection failure; want 0: %v", len(f.calls), f.calls)
	}
}

func TestProvider_WithDoltPortPassesThroughSeamBacked(t *testing.T) {
	created := false
	fExplicit := &fakeRunner{respond: answerStaging(func(argv []string) ([]byte, int, error) {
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
	pExplicit := NewProvider(Endpoint{User: "u", Host: "box"}, WithDoltPort("14407"))
	pExplicit.conn.run = fExplicit
	seam := newSeamBacked(pExplicit)
	if err := seam.Start(context.Background(), "s", runtime.Config{
		Command: "agent",
		Env:     runtimetest.WithheldManagedDoltEnv(),
	}); err != nil {
		t.Fatalf("seam Start: %v", err)
	}
	script := stdinFor(fExplicit, isStagingScript)
	if !strings.Contains(script, tmuxQuote("GC_DOLT_PORT=14407")) {
		t.Errorf("expected WithDoltPort(14407) to project GC_DOLT_PORT=14407\nscript:\n%s", script)
	}
}

func TestProvider_RelaunchProjectsWithheldDoltEnvAndFailsWithoutBoxPort(t *testing.T) {
	t.Run("fails loudly without box port", func(t *testing.T) {
		f := &fakeRunner{}
		err := providerWith(f).Relaunch(context.Background(), "s", runtime.Config{
			Command: "agent",
			Env:     runtimetest.WithheldManagedDoltEnv(),
		})
		if err == nil {
			t.Fatal("Relaunch succeeded without [session.ssh] dolt_port on a withheld Dolt target")
		}
		if !strings.Contains(err.Error(), "[session.ssh] dolt_port") {
			t.Errorf("Relaunch error = %q, want mention of [session.ssh] dolt_port", err.Error())
		}
		if len(f.calls) != 0 {
			t.Errorf("Relaunch issued %d remote calls after Dolt projection failure; want 0", len(f.calls))
		}
	})

	t.Run("projects box port into setup prelude", func(t *testing.T) {
		f := &fakeRunner{respond: answerStaging(func(argv []string) ([]byte, int, error) {
			if isTmux("list-panes")(argv) {
				return []byte("agent @0.%0\n"), 0, nil
			}
			return nil, 0, nil
		})}
		p := NewProvider(Endpoint{User: "u", Host: "box"}, WithDoltPort("13307"))
		p.conn.run = f
		err := p.Relaunch(context.Background(), "s", runtime.Config{
			Command:      "agent",
			WorkDir:      "/w",
			Env:          runtimetest.WithheldManagedDoltEnv(),
			SessionSetup: []string{"bd status"},
		})
		if err != nil {
			t.Fatalf("Relaunch: %v", err)
		}
		script := stdinFor(f, isStagingScript)
		for _, want := range []string{
			"GC_DOLT_HOST=" + shellQuote([]string{"127.0.0.1"}),
			"BEADS_DOLT_SERVER_HOST=" + shellQuote([]string{"127.0.0.1"}),
			"BEADS_DOLT_SERVER_PORT=" + shellQuote([]string{"13307"}),
			"BEADS_DOLT_AUTO_START=" + shellQuote([]string{"0"}),
		} {
			if !strings.Contains(script, want) {
				t.Errorf("relaunch staging script missing %q\nscript:\n%s", want, script)
			}
		}
		if strings.Contains(script, "GC_DOLT_MANAGED_LOCAL") {
			t.Errorf("relaunch staging script leaked GC_DOLT_MANAGED_LOCAL\nscript:\n%s", script)
		}
		call := firstCall(f, func(argv []string) bool {
			return len(argv) == 3 && argv[0] == "sh" && argv[1] == "-c" && strings.HasSuffix(argv[2], "bd status")
		})
		if call == nil {
			t.Fatal("missing SessionSetup call on Relaunch")
		}
		if !strings.Contains(call[2], "export GC_DOLT_PORT='13307'") {
			t.Errorf("Relaunch SessionSetup prelude missing projected GC_DOLT_PORT:\n%s", call[2])
		}
	})
}

// Every projected Dolt target is a forward to a server the box does not run:
// the box's gc must use it and never start its own (gs-lun: hill ants
// claimed against an empty box-local Dolt gc started from the checkout's
// managed_city config). The marker reaches the box only with a target.
func TestProjectedSSHDoltEnv_MarksProjectedTargetForwarded(t *testing.T) {
	tests := []struct {
		name    string
		cfgEnv  map[string]string
		boxPort string
		want    bool
	}{
		{"withheld managed-local", runtimetest.WithheldManagedDoltEnv(), "33399", true},
		{"controller loopback", map[string]string{"GC_DOLT_HOST": "127.0.0.1", "GC_DOLT_PORT": "40014"}, "33399", true},
		{"empty target with box port", map[string]string{"GC_AGENT": "worker"}, "33399", true},
		{"explicit remote host", map[string]string{"GC_DOLT_HOST": "dolt.example.com", "GC_DOLT_PORT": "3307"}, "", true},
		{"no target, no box port", map[string]string{"GC_AGENT": "worker", forwardedDoltEnv: "1"}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectSessionEnv(tc.cfgEnv, tc.boxPort)
			if err != nil {
				t.Fatalf("projectSessionEnv: %v", err)
			}
			v, ok := got[forwardedDoltEnv]
			if tc.want && v != "1" {
				t.Fatalf("%s = %q (present %v), want \"1\"; env %v", forwardedDoltEnv, v, ok, got)
			}
			if !tc.want && ok {
				t.Fatalf("%s = %q reached a box with no Dolt target", forwardedDoltEnv, v)
			}
		})
	}
}

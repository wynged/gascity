//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/connect"
	"github.com/gastownhall/gascity/internal/runtime"
)

// readWorkerKeyFile decodes the key file the way tokenrender.LoadKey does.
func readWorkerKeyFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading worker key: %v", err)
	}
	key, err := base64.RawURLEncoding.DecodeString(string(bytes.TrimRight(bytes.TrimSpace(data), "=")))
	if err != nil {
		t.Fatalf("decoding worker key: %v", err)
	}
	return key
}

func TestNewWorkerBearerMinter_CreatesKeyAndMintsVerifiableBearer(t *testing.T) {
	t.Setenv(remoteStageControllerEnv, "")
	cityPath := t.TempDir()
	mint := newWorkerBearerMinter("hy", cityPath)

	token, err := mint("gs-abc", 3)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	path := workerBearerKeyPath(cityPath)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("key not created at %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key mode = %04o, want 0600", perm)
	}
	want, err := connect.MintBearer(readWorkerKeyFile(t, path), "hy", "gs-abc", 3)
	if err != nil {
		t.Fatalf("MintBearer: %v", err)
	}
	if token != want {
		t.Fatalf("minted bearer does not verify against the key at %s", path)
	}

	// The key is created once and reused: the same incarnation mints the
	// same bearer, a new generation a different one.
	again, err := mint("gs-abc", 3)
	if err != nil || again != token {
		t.Fatalf("second mint = (%v), want the same bearer", err)
	}
	next, err := mint("gs-abc", 4)
	if err != nil || next == token {
		t.Fatalf("mint for generation 4 = (%v), want a different bearer", err)
	}
}

func TestNewWorkerBearerMinter_RefusesOnRemoteStage(t *testing.T) {
	t.Setenv(remoteStageControllerEnv, "/home/op/city_hy")
	t.Setenv(remoteStageCityEnv, "hy")
	cityPath := t.TempDir()
	_, err := newWorkerBearerMinter("hy", cityPath)("gs-abc", 1)
	if err == nil || !strings.Contains(err.Error(), "remote stage") {
		t.Fatalf("mint on a remote stage = %v, want a refusal", err)
	}
	if _, statErr := os.Stat(workerBearerKeyPath(cityPath)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a remote stage created a worker key (stat err %v)", statErr)
	}
}

func TestNewWorkerBearerMinter_RefusesAnUnreadableKey(t *testing.T) {
	t.Setenv(remoteStageControllerEnv, "")
	cityPath := t.TempDir()
	path := workerBearerKeyPath(cityPath)
	if err := os.MkdirAll(strings.TrimSuffix(path, "/key"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newWorkerBearerMinter("hy", cityPath)("gs-abc", 1); err == nil {
		t.Fatal("mint with a malformed key succeeded; want a loud failure")
	}
}

func TestNewSessionProviderForCityByName_HybridSSHWiresWorkerAPIPort(t *testing.T) {
	t.Setenv("GC_HYBRID_REMOTE_MATCH", "")
	t.Setenv(remoteStageControllerEnv, "")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	sc := config.SessionConfig{
		RemoteMatch:    "--remote-",
		RemoteProvider: "ssh:agent@box.example",
		SSH:            config.SSHSessionConfig{APIPort: 18373},
	}

	t.Run("mints the bearer before contacting the box", func(t *testing.T) {
		cityPath := t.TempDir()
		sp, err := newSessionProviderForCityByName(nil, "hybrid", sc, "hy", cityPath)
		if err != nil {
			t.Fatalf("newSessionProviderForCityByName(hybrid+ssh): %v", err)
		}
		err = sp.Start(canceled, "rig--remote-1", runtime.Config{
			Command: "agent",
			Env:     map[string]string{"GC_SESSION_ID": "gs-abc", runtime.RuntimeEpochEnv: "2"},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Start error = %v, want context.Canceled after the worker env was projected", err)
		}
		if _, err := os.Stat(workerBearerKeyPath(cityPath)); err != nil {
			t.Fatalf("Start did not mint under the city key: %v", err)
		}
	})

	t.Run("fails loudly without the session identity", func(t *testing.T) {
		sp, err := newSessionProviderForCityByName(nil, "hybrid", sc, "hy", t.TempDir())
		if err != nil {
			t.Fatalf("newSessionProviderForCityByName(hybrid+ssh): %v", err)
		}
		err = sp.Start(canceled, "rig--remote-1", runtime.Config{Command: "agent"})
		if err == nil || !strings.Contains(err.Error(), "GC_SESSION_ID") {
			t.Fatalf("Start error = %v, want a GC_SESSION_ID failure", err)
		}
	})

	t.Run("no api_port mints nothing", func(t *testing.T) {
		cityPath := t.TempDir()
		plain := sc
		plain.SSH = config.SSHSessionConfig{}
		sp, err := newSessionProviderForCityByName(nil, "hybrid", plain, "hy", cityPath)
		if err != nil {
			t.Fatalf("newSessionProviderForCityByName(hybrid+ssh): %v", err)
		}
		_ = sp.Start(canceled, "rig--remote-1", runtime.Config{Command: "agent"})
		if _, err := os.Stat(workerBearerKeyPath(cityPath)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a city without api_port got a worker key (stat err %v)", err)
		}
	})
}

func TestSSHWorkerAPIPortChanged(t *testing.T) {
	city := func(remote string, port int) *config.City {
		return &config.City{Session: config.SessionConfig{
			RemoteProvider: remote,
			SSH:            config.SSHSessionConfig{APIPort: port},
		}}
	}
	for _, tc := range []struct {
		name           string
		oldCfg, newCfg *config.City
		provider       string
		want           bool
	}{
		{name: "nil configs", provider: "ssh:agent@box.example"},
		{name: "same port under ssh", oldCfg: city("", 18373), newCfg: city("", 18373), provider: "ssh:agent@box.example"},
		{name: "unset to set under ssh", oldCfg: city("", 0), newCfg: city("", 18373), provider: "ssh:agent@box.example", want: true},
		{name: "port changed under hybrid+ssh", oldCfg: city("ssh:agent@box.example", 18373), newCfg: city("ssh:agent@box.example", 18374), provider: "hybrid", want: true},
		{name: "port changed under hybrid+default k8s", oldCfg: city("", 18373), newCfg: city("", 18374), provider: "hybrid"},
		{name: "port changed under tmux", oldCfg: city("", 0), newCfg: city("", 18373), provider: "tmux"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sshWorkerAPIPortChanged(tc.oldCfg, tc.newCfg, tc.provider); got != tc.want {
				t.Errorf("sshWorkerAPIPortChanged = %v, want %v", got, tc.want)
			}
		})
	}
	oldCfg, newCfg := city("", 0), city("", 18373)
	if !sessionProviderRebuildNeeded(oldCfg, newCfg, "ssh:agent@box.example", "ssh:agent@box.example") {
		t.Error("sessionProviderRebuildNeeded = false for a [session.ssh] api_port change under ssh:, want true")
	}
	if got := providerSwapSummaryFor(oldCfg, newCfg, "ssh:agent@box.example", "ssh:agent@box.example", false); !strings.Contains(got, "worker API port changed") {
		t.Errorf("providerSwapSummaryFor = %q, want it to name the worker API port", got)
	}
}

//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/connect/workerbearer"
	"github.com/gastownhall/gascity/internal/runtime"
)

func TestNewWorkerBearerMinter_MintsABearerTheWorkerListenerAccepts(t *testing.T) {
	t.Setenv(remoteStageControllerEnv, "")
	cityPath := t.TempDir()
	token, err := newWorkerBearerMinter("hy", cityPath)("gs-abc", 3)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	id, gen, err := workerbearer.Verify(cityPath, "hy", token)
	if err != nil || id != "gs-abc" || gen != 3 {
		t.Fatalf("workerbearer.Verify = %q, %d, %v; want gs-abc, 3, nil", id, gen, err)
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
	if _, statErr := os.Stat(workerbearer.KeyPath(cityPath)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a remote stage created a worker key (stat err %v)", statErr)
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
		if _, err := os.Stat(workerbearer.KeyPath(cityPath)); err != nil {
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
		if _, err := os.Stat(workerbearer.KeyPath(cityPath)); !errors.Is(err, os.ErrNotExist) {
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

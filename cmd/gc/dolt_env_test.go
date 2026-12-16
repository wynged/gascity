package main

import (
	"testing"

	"github.com/gastownhall/gascity/internal/beads/contract"
)

func TestGCDoltSkipHonorsForwardedTarget(t *testing.T) {
	t.Setenv("GC_DOLT", "")
	t.Setenv(contract.ForwardedDoltEnv, "")
	if gcDoltSkip() {
		t.Fatal("gcDoltSkip() = true with neither GC_DOLT=skip nor a forwarded target")
	}
	t.Setenv(contract.ForwardedDoltEnv, "1")
	if !gcDoltSkip() {
		t.Fatal("gcDoltSkip() = false under a forwarded target; a remote box must never start Dolt")
	}
	t.Setenv(contract.ForwardedDoltEnv, "")
	t.Setenv("GC_DOLT", "skip")
	if !gcDoltSkip() {
		t.Fatal("gcDoltSkip() = false with GC_DOLT=skip")
	}
}

// With no canonical config on the box, the ambient env is the last resort,
// and a forwarded loopback endpoint (an ssh reverse tunnel) is still the
// target, not a hint to look for a box-local managed server.
func TestExternalDoltEnvOverrideTargetAcceptsForwardedLoopback(t *testing.T) {
	t.Setenv("BEADS_DOLT_SERVER_SOCKET", "")
	t.Setenv("GC_DOLT_HOST", "127.0.0.1")
	t.Setenv("GC_DOLT_PORT", "33399")
	t.Setenv(contract.ForwardedDoltEnv, "")
	if target, ok := externalDoltEnvOverrideTarget(); ok {
		t.Fatalf("externalDoltEnvOverrideTarget() = %+v without the marker; a loopback host is managed-local", target)
	}
	t.Setenv(contract.ForwardedDoltEnv, "1")
	target, ok := externalDoltEnvOverrideTarget()
	if !ok || !target.External || target.Host != "127.0.0.1" || target.Port != "33399" {
		t.Fatalf("externalDoltEnvOverrideTarget() = %+v, %v; want external 127.0.0.1:33399", target, ok)
	}
}

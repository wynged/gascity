package contract

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/fsys"
)

// A remote session's box carries the city's checkout, so its .beads says
// managed_city, but the Dolt server is the controller's, reached through the
// forward the runtime projected into GC_DOLT_HOST/GC_DOLT_PORT. The box has no
// runtime state of its own, and must never read one it made itself.
func TestResolveDoltConnectionTargetForwardedManagedCity(t *testing.T) {
	t.Setenv(ForwardedDoltEnv, "1")
	t.Setenv("GC_DOLT_HOST", "127.0.0.1")
	t.Setenv("GC_DOLT_PORT", "33399")
	fs := fsys.OSFS{}
	city := t.TempDir()
	writeCanonicalConfig(t, fs, city, ConfigState{
		IssuePrefix:    "gc",
		EndpointOrigin: EndpointOriginManagedCity,
		EndpointStatus: EndpointStatusVerified,
	})
	writeCanonicalMetadata(t, fs, city, "hq")

	target, err := ResolveDoltConnectionTarget(fs, city, city)
	if err != nil {
		t.Fatalf("ResolveDoltConnectionTarget() error = %v", err)
	}
	if !target.External || target.Host != "127.0.0.1" || target.Port != "33399" || target.Database != "hq" {
		t.Fatalf("target = %+v, want external 127.0.0.1:33399 db hq", target)
	}
}

func TestResolveDoltConnectionTargetForwardedIgnoresBoxRuntimeState(t *testing.T) {
	fs := fsys.OSFS{}
	city := t.TempDir()
	writeCanonicalConfig(t, fs, city, ConfigState{
		IssuePrefix:    "gc",
		EndpointOrigin: EndpointOriginManagedCity,
		EndpointStatus: EndpointStatusVerified,
	})
	writeCanonicalMetadata(t, fs, city, "hq")
	boxPort := writeReachableRuntimeState(t, fs, city)
	t.Setenv(ForwardedDoltEnv, "1")
	t.Setenv("GC_DOLT_HOST", "127.0.0.1")
	t.Setenv("GC_DOLT_PORT", "33399")

	target, err := ResolveDoltConnectionTarget(fs, city, city)
	if err != nil {
		t.Fatalf("ResolveDoltConnectionTarget() error = %v", err)
	}
	if target.Port != "33399" || target.Port == boxPort {
		t.Fatalf("target = %+v, want the forwarded port, not the box's own runtime port %s", target, boxPort)
	}
}

func TestResolveDoltConnectionTargetForwardedInheritedRig(t *testing.T) {
	t.Setenv(ForwardedDoltEnv, "1")
	t.Setenv("GC_DOLT_HOST", "127.0.0.1")
	t.Setenv("GC_DOLT_PORT", "33399")
	fs := fsys.OSFS{}
	city := t.TempDir()
	rig := filepath.Join(t.TempDir(), "frontend")
	writeCanonicalConfig(t, fs, city, ConfigState{
		IssuePrefix:    "gc",
		EndpointOrigin: EndpointOriginManagedCity,
		EndpointStatus: EndpointStatusVerified,
	})
	writeCanonicalConfig(t, fs, rig, ConfigState{
		IssuePrefix:    "fe",
		EndpointOrigin: EndpointOriginInheritedCity,
		EndpointStatus: EndpointStatusVerified,
	})
	writeCanonicalMetadata(t, fs, rig, "fe")

	target, err := ResolveDoltConnectionTarget(fs, city, rig)
	if err != nil {
		t.Fatalf("ResolveDoltConnectionTarget() error = %v", err)
	}
	if !target.External || target.Host != "127.0.0.1" || target.Port != "33399" || target.Database != "fe" {
		t.Fatalf("target = %+v, want external 127.0.0.1:33399 db fe", target)
	}
}

// A marker without an endpoint is a broken projection: fail loudly rather
// than fall back to a box-local managed server (split brain).
func TestResolveDoltConnectionTargetForwardedRequiresEndpoint(t *testing.T) {
	t.Setenv(ForwardedDoltEnv, "1")
	t.Setenv("GC_DOLT_HOST", "127.0.0.1")
	t.Setenv("GC_DOLT_PORT", "")
	fs := fsys.OSFS{}
	city := t.TempDir()
	writeCanonicalConfig(t, fs, city, ConfigState{
		IssuePrefix:    "gc",
		EndpointOrigin: EndpointOriginManagedCity,
		EndpointStatus: EndpointStatusVerified,
	})
	writeReachableRuntimeState(t, fs, city)

	_, err := ResolveDoltConnectionTarget(fs, city, city)
	if err == nil || !strings.Contains(err.Error(), ForwardedDoltEnv) {
		t.Fatalf("ResolveDoltConnectionTarget() error = %v, want one naming %s", err, ForwardedDoltEnv)
	}
}

func TestDoltForwarded(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{{"1", true}, {" 1 ", true}, {"", false}, {"0", false}, {"true", false}} {
		t.Setenv(ForwardedDoltEnv, tc.value)
		if got := DoltForwarded(); got != tc.want {
			t.Errorf("DoltForwarded() with %q = %v, want %v", tc.value, got, tc.want)
		}
	}
}

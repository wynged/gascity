package ssh

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// sshBoxDoltHost is the box-side host that a reverse tunnel listens on.
const sshBoxDoltHost = "127.0.0.1"

// Option configures a [Provider].
type Option func(*Provider)

// WithDoltPort sets the box-side loopback TCP port (from [session.ssh]
// dolt_port) that a reverse tunnel forwards to the controller's managed-local
// Dolt server.
func WithDoltPort(port string) Option {
	return func(p *Provider) {
		p.doltPort = port
	}
}

// boxDoltPort returns the configured box-side Dolt tunnel port, trimmed.
func (p *Provider) boxDoltPort() string {
	return strings.TrimSpace(p.doltPort)
}

// projectSessionEnv adapts cfgEnv for execution on the remote box without
// mutating cfgEnv: the Dolt target, the remote-stage marker and, with a
// worker API port, the worker-API transport (see [Provider.boxSessionEnv]).
// It names the box in [boxEnv] so gc inside the session acts on it locally.
func (p *Provider) projectSessionEnv(cfgEnv map[string]string) (map[string]string, error) {
	env, err := projectSessionEnv(cfgEnv, p.boxDoltPort())
	if err != nil {
		return nil, err
	}
	boxOnly, err := p.boxSessionEnv(cfgEnv)
	if err != nil {
		return nil, err
	}
	for k, v := range boxOnly {
		env[k] = v
	}
	env[boxEnv] = p.conn.ep.boxID()
	return env, nil
}

// doltEnvReplacedKeys lists the controller-side Dolt target keys that the ssh
// adapter either rewrites into a box-visible target or strips so stale
// controller-local values (the managed-local marker, a controller socket path,
// or legacy port aliases) never reach the remote box. Auth credentials
// (GC_DOLT_USER, GC_DOLT_PASSWORD, BEADS_DOLT_*) and shared-server pins
// (BEADS_DOLT_SHARED_SERVER, BD_DOLT_SHARED_SERVER) pass through unchanged.
var doltEnvReplacedKeys = map[string]bool{
	forwardedDoltEnv:           true,
	"GC_DOLT_HOST":             true,
	"GC_DOLT_PORT":             true,
	"GC_DOLT_MANAGED_LOCAL":    true,
	"BEADS_DOLT_SERVER_HOST":   true,
	"BEADS_DOLT_SERVER_PORT":   true,
	"BEADS_DOLT_SERVER_SOCKET": true,
	"BEADS_DOLT_PORT":          true,
}

// forwardedDoltEnv marks a box session's Dolt target as a forward to a server
// the box does not run, so gc on the box uses GC_DOLT_HOST/GC_DOLT_PORT for
// every scope and never starts a managed Dolt from the checkout's managed_city
// config. Keep in step with internal/beads/contract.ForwardedDoltEnv.
const forwardedDoltEnv = "GC_DOLT_FORWARDED"

// controllerLocalDoltHost reports whether host addresses the controller's own
// machine (empty, localhost, any loopback IP, or an unspecified address,
// including bracketed IPv6 literals) — matching contract.DoltHostIsLocal.
func controllerLocalDoltHost(host string) bool {
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "" || host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.IsLoopback() || addr.IsUnspecified()
}

// projectedSSHDoltEnv adapts the controller's Dolt env projection to a
// box-visible Dolt target, mirroring internal/runtime/k8s projectedPodDoltEnv.
//
// A managed-local city withholds GC_DOLT_HOST/PORT from the session env
// (marking it with GC_DOLT_MANAGED_LOCAL=1) so host-local bd follows the
// scope's .beads/dolt-server.port mirror across managed Dolt restarts
// (gastownhall/gascity#1656). On a remote ssh box there is no live mirror, so
// bd would either fail or auto-start its own empty Dolt server (silent split
// brain). Any controller-local or withheld target (including a controller-local
// unix socket) is therefore rewritten to 127.0.0.1:<boxPort>, with
// BEADS_DOLT_SERVER_HOST/PORT mirrors and BEADS_DOLT_AUTO_START=0. Without a
// valid boxPort configured, projection fails loudly rather than letting bd
// auto-start a local Dolt server on the box.
//
// A session env that names no target at all (no host, port, socket or
// marker) is also what a managed city's sessions get when the controller
// resolved no port to withhold: local bd then reads the scope's .beads
// config. On the box that config cannot reach the controller's Dolt, and
// box-side gc would start its own managed server. So when a box port is
// configured, an empty target is projected to the tunnel like a withheld one;
// without a box port it projects nothing (a scope with no Dolt).
//
// Explicit non-local GC_DOLT_HOST values pass through unchanged (still setting
// BEADS_DOLT_SERVER_HOST/PORT mirrors and BEADS_DOLT_AUTO_START=0) and do not
// require boxPort. Every projected target also sets GC_DOLT_FORWARDED=1
// ([forwardedDoltEnv]): the box's own gc reads the checkout's managed_city
// config, and without the marker it resolves its own runtime state and starts
// an empty managed Dolt beside the tunnel. An empty host, port, and socket without
// GC_DOLT_MANAGED_LOCAL=1 means no Dolt target and projects nothing.
func projectedSSHDoltEnv(cfgEnv map[string]string, boxPort string) (map[string]string, error) {
	host := strings.TrimSpace(cfgEnv["GC_DOLT_HOST"])
	port := strings.TrimSpace(cfgEnv["GC_DOLT_PORT"])
	socket := strings.TrimSpace(cfgEnv["BEADS_DOLT_SERVER_SOCKET"])
	managedLocal := strings.TrimSpace(cfgEnv["GC_DOLT_MANAGED_LOCAL"]) == "1"
	boxPort = strings.TrimSpace(boxPort)

	switch {
	case host == "" && port == "" && socket == "" && !managedLocal && boxPort == "":
		return map[string]string{}, nil
	case host != "" && port == "":
		return nil, fmt.Errorf("requires both GC_DOLT_HOST and GC_DOLT_PORT when GC_DOLT_HOST is set")
	case controllerLocalDoltHost(host):
		if boxPort == "" {
			return nil, fmt.Errorf("controller-local or withheld Dolt target requires [session.ssh] dolt_port (the box-side tunnel port)")
		}
		portNum, err := parsePort(boxPort)
		if err != nil {
			return nil, fmt.Errorf("invalid [session.ssh] dolt_port: %w", err)
		}
		host = sshBoxDoltHost
		port = strconv.Itoa(portNum)
	}

	return map[string]string{
		"GC_DOLT_HOST":           host,
		"GC_DOLT_PORT":           port,
		"BEADS_DOLT_SERVER_HOST": host,
		"BEADS_DOLT_SERVER_PORT": port,
		"BEADS_DOLT_AUTO_START":  "0",
		forwardedDoltEnv:         "1",
	}, nil
}

// projectSessionEnv returns a fresh session env map with Dolt target keys
// adapted for the remote box. It never mutates cfgEnv.
func projectSessionEnv(cfgEnv map[string]string, boxPort string) (map[string]string, error) {
	projectedDolt, err := projectedSSHDoltEnv(cfgEnv, boxPort)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(cfgEnv)+len(projectedDolt))
	for k, v := range cfgEnv {
		if doltEnvReplacedKeys[k] {
			continue
		}
		out[k] = v
	}
	for k, v := range projectedDolt {
		out[k] = v
	}
	return out, nil
}

package ssh

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gastownhall/gascity/internal/runtime"
)

// The worker-API environment a box session gets when [session.ssh] api_port
// is set. gc on the box reaches the supervisor's worker-only listener through
// an operator-run reverse tunnel (`ssh -N -R 127.0.0.1:<api_port>:127.0.0.1:
// <worker listener port>`) and authenticates every call with the session's
// bearer. GC_WORKER_TOKEN is a credential: it is not in runtime's argv-safe
// list, so Start stages it in the box's private env file and redacts it from
// diagnostics like any other secret.
const (
	workerAPIEnv   = "GC_WORKER_API"
	workerCityEnv  = "GC_WORKER_CITY"
	workerTokenEnv = "GC_WORKER_TOKEN"
)

// The remote-stage environment cmd/gc's remote_stage.go honors from process
// start: it marks every gc on the box started from a session's environment as
// a remote stage of the controller's city, so a split city's box never opens
// an infrastructure store of its own. Keep the names in step with cmd/gc
// (remoteStageControllerEnv, remoteStageCityEnv) and internal/runtime/k8s.
const (
	remoteStageControllerEnv = "GC_REMOTE_STAGE_CONTROLLER"
	remoteStageCityEnv       = "GC_REMOTE_STAGE_CITY"
)

// sshBoxWorkerAPIHost is the box-side host the worker-API reverse tunnel
// listens on.
const sshBoxWorkerAPIHost = "127.0.0.1"

// WorkerBearerMinter mints the worker-API bearer for one session incarnation:
// the session's id and the generation of its row. It runs on the controller
// host, in the process that starts the session.
type WorkerBearerMinter func(sessionID string, generation int) (string, error)

// WithWorkerAPIPort sets the box-side loopback TCP port (from [session.ssh]
// api_port) that a reverse tunnel forwards to the supervisor's worker-only
// listener. With it set, every session Start and Relaunch projects
// GC_WORKER_API, GC_WORKER_CITY and a freshly minted GC_WORKER_TOKEN, and
// fails when the bearer cannot be minted.
func WithWorkerAPIPort(port string) Option {
	return func(p *Provider) {
		p.workerAPIPort = port
	}
}

// WithWorkerBearerMinter sets the function that mints GC_WORKER_TOKEN. It is
// required when [WithWorkerAPIPort] is set.
func WithWorkerBearerMinter(m WorkerBearerMinter) Option {
	return func(p *Provider) {
		p.mintWorkerBearer = m
	}
}

// WithControllerCity names the controller's city: its name (GC_WORKER_CITY,
// GC_REMOTE_STAGE_CITY) and its directory on the controller host
// (GC_REMOTE_STAGE_CONTROLLER).
func WithControllerCity(name, path string) Option {
	return func(p *Provider) {
		p.cityName = name
		p.cityPath = path
	}
}

// boxSessionEnv returns the box-only entries a session's environment gets on
// top of the Dolt projection: the remote-stage marker and, with a worker API
// port, the worker-API transport. cfgEnv is the controller-assembled session
// env; it is read, never mutated. Errors never echo env values.
func (p *Provider) boxSessionEnv(cfgEnv map[string]string) (map[string]string, error) {
	out := p.remoteStageSessionEnv(cfgEnv)
	worker, err := p.workerSessionEnv(cfgEnv)
	if err != nil {
		return nil, err
	}
	for k, v := range worker {
		out[k] = v
	}
	return out, nil
}

// remoteStageSessionEnv marks the box session a remote stage of the
// controller's city whenever that city is known, as the k8s provider marks
// its pods (remoteStageEnv): from [WithControllerCity], else from the
// session env's own city anchors. On an unsplit city the marker changes
// nothing; on a split one it turns the box's infrastructure commands into
// loud refusals (or, with the worker API, into calls to the controller)
// instead of genesis of an empty box-local store.
func (p *Provider) remoteStageSessionEnv(cfgEnv map[string]string) map[string]string {
	out := map[string]string{}
	ctrlCity := strings.TrimSpace(p.cityPath)
	if ctrlCity == "" {
		for _, k := range []string{"GC_CITY_PATH", "GC_CITY", "GC_CITY_ROOT"} {
			if v := strings.TrimSpace(cfgEnv[k]); v != "" {
				ctrlCity = v
				break
			}
		}
	}
	if ctrlCity == "" {
		return out
	}
	name := strings.TrimSpace(p.cityName)
	if name == "" {
		name = filepath.Base(ctrlCity)
	}
	out[remoteStageControllerEnv] = ctrlCity
	out[remoteStageCityEnv] = name
	return out
}

// workerSessionEnv returns the worker-API entries for one session, or none
// without a worker API port. The bearer is minted for the session id and
// generation cmd/gc put in the env from the session row (GC_SESSION_ID,
// GC_RUNTIME_EPOCH), so a token dies with its incarnation. Any missing piece
// fails: a box that was told to use the worker API never starts without it.
func (p *Provider) workerSessionEnv(cfgEnv map[string]string) (map[string]string, error) {
	port := strings.TrimSpace(p.workerAPIPort)
	if port == "" {
		return nil, nil
	}
	portNum, err := parsePort(port)
	if err != nil {
		return nil, fmt.Errorf("invalid [session.ssh] api_port: %w", err)
	}
	city := strings.TrimSpace(p.cityName)
	if city == "" {
		return nil, errors.New("[session.ssh] api_port is set but the provider has no city name to mint the worker bearer for")
	}
	if p.mintWorkerBearer == nil {
		return nil, errors.New("[session.ssh] api_port is set but the provider has no worker bearer minter")
	}
	sessionID := strings.TrimSpace(cfgEnv["GC_SESSION_ID"])
	if sessionID == "" {
		return nil, errors.New("[session.ssh] api_port is set but the session env carries no GC_SESSION_ID to mint the worker bearer for")
	}
	rawGen := strings.TrimSpace(cfgEnv[runtime.RuntimeEpochEnv])
	generation, err := strconv.Atoi(rawGen)
	if rawGen == "" || err != nil || generation < 1 {
		return nil, fmt.Errorf("[session.ssh] api_port is set but the session env carries no valid %s (the row generation) to mint the worker bearer for", runtime.RuntimeEpochEnv)
	}
	token, err := p.mintWorkerBearer(sessionID, generation)
	if err != nil {
		return nil, fmt.Errorf("minting the worker bearer for session %s: %w", sessionID, err)
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("minting the worker bearer for session %s: minter returned an empty worker bearer", sessionID)
	}
	return map[string]string{
		workerAPIEnv:   "http://" + sshBoxWorkerAPIHost + ":" + strconv.Itoa(portNum),
		workerCityEnv:  city,
		workerTokenEnv: token,
	}, nil
}

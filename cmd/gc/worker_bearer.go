package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gastownhall/gascity/internal/connect"
	sessionssh "github.com/gastownhall/gascity/internal/runtime/ssh"
)

// workerBearerKeyPath is where a city's worker-API bearer key K lives:
// <city>/.gc/connect/key, a 0600 file in a 0700 directory
// (tokenrender.LoadKey's rules). The supervisor's worker-only listener
// verifies bearers against the same key, so this is the single place to
// change if the key moves; nothing else names the path.
func workerBearerKeyPath(cityPath string) string {
	return filepath.Join(cityPath, ".gc", "connect", "key")
}

// newWorkerBearerMinter returns the minter an ssh session provider uses for
// GC_WORKER_TOKEN when [session.ssh] api_port is set: connect.MintBearer
// under the city's key (workerBearerKey, created on first need) for the
// city, the session id and its row generation.
//
// Only the controller host mints. A gc running on a remote stage (a box
// session, marked by GC_REMOTE_STAGE_CONTROLLER) refuses: its city directory
// is a copy, and a key created there would mint bearers the controller
// rejects.
func newWorkerBearerMinter(cityName, cityPath string) sessionssh.WorkerBearerMinter {
	return func(sessionID string, generation int) (string, error) {
		if stage, ok := remoteStageFromEnv(); ok {
			return "", fmt.Errorf("worker bearers are minted on the controller host, and this process is a remote stage of city %s (%s)", stage.ControllerCity, stage.ControllerPath)
		}
		if strings.TrimSpace(cityPath) == "" {
			return "", errors.New("no city directory to load the worker bearer key from")
		}
		key, err := workerBearerKey(cityPath)
		if err != nil {
			return "", err
		}
		return connect.MintBearer(key, cityName, sessionID, generation)
	}
}

package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gastownhall/gascity/internal/connect/workerbearer"
	sessionssh "github.com/gastownhall/gascity/internal/runtime/ssh"
)

// newWorkerBearerMinter returns the minter an ssh session provider uses for
// GC_WORKER_TOKEN when [session.ssh] api_port is set: workerbearer.Mint
// under the city's connect key (created on first need) for the city, the
// session id and its row generation.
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
		return workerbearer.Mint(cityPath, cityName, sessionID, generation)
	}
}

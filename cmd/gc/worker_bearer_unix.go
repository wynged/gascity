//go:build unix

package main

import (
	"errors"
	"os"
	"sync"

	"github.com/gastownhall/gascity/internal/connect/tokenrender"
)

// workerBearerKeyMu serializes this process's load-or-create of a city's
// worker bearer key, so two session starts racing on a city with no key yet
// do not read a key file the other is still writing.
var workerBearerKeyMu sync.Mutex

// workerBearerKey loads the city's worker bearer key from workerBearerKeyPath,
// creating it when none exists yet. Another process that created it first
// (tokenrender.CreateKey's exclusive create answers os.ErrExist) is read
// back. Errors never echo the key.
func workerBearerKey(cityPath string) ([]byte, error) {
	workerBearerKeyMu.Lock()
	defer workerBearerKeyMu.Unlock()
	path := workerBearerKeyPath(cityPath)
	key, err := tokenrender.LoadKey(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	key, err = tokenrender.CreateKey(path)
	if errors.Is(err, os.ErrExist) {
		return tokenrender.LoadKey(path)
	}
	return key, err
}

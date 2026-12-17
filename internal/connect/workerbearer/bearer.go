package workerbearer

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/gastownhall/gascity/internal/citylayout"
	"github.com/gastownhall/gascity/internal/connect"
)

// ErrUnauthorized is Verify's refusal of a bearer that does not authenticate:
// malformed, minted with another key or for another city, or presented while
// the city has no key. Its wrapping message never carries the bearer.
var ErrUnauthorized = errors.New("worker bearer rejected")

// KeyPath is the city's connect key file: <cityPath>/.gc/connect/key.
func KeyPath(cityPath string) string {
	return citylayout.RuntimePath(cityPath, "connect", "key")
}

// Mint returns the worker bearer for one incarnation of a session row of the
// city at cityPath named cityName: connect.MintBearer over the city's key,
// which it creates when the city has none. The generation is the row's
// generation, at least 1. The bearer is a credential: the caller stages it
// as secret environment, never on a command line.
func Mint(cityPath, cityName, sessionID string, generation int) (string, error) {
	key, err := loadOrCreateKey(KeyPath(cityPath))
	if err != nil {
		return "", fmt.Errorf("minting worker bearer for session %q: %w", sessionID, err)
	}
	return connect.MintBearer(key, cityName, sessionID, generation)
}

// Verify authenticates bearer for the city at cityPath named cityName and
// returns the session id and generation it was minted for. It re-mints the
// bearer from its own fields under the city's key and compares in constant
// time. A bearer that does not parse, does not match, or meets a city with no
// key is ErrUnauthorized; a key that cannot be read is another error (the
// caller cannot tell the bearer bad from the key unreadable). Verify proves
// only who minted the bearer: whether its session row is open and still at
// that generation is the caller's check.
func Verify(cityPath, cityName, bearer string) (sessionID string, generation int, err error) {
	bearer = strings.TrimSpace(bearer)
	id, gen, ok := connect.ParseBearer(bearer)
	if !ok {
		return "", 0, fmt.Errorf("%w: not a worker bearer", ErrUnauthorized)
	}
	key, err := loadKey(KeyPath(cityPath))
	if errors.Is(err, os.ErrNotExist) {
		return "", 0, fmt.Errorf("%w: the city has no connect key", ErrUnauthorized)
	}
	if err != nil {
		return "", 0, err
	}
	want, err := connect.MintBearer(key, cityName, id, gen)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	if subtle.ConstantTimeCompare([]byte(want), []byte(bearer)) != 1 {
		return "", 0, fmt.Errorf("%w: MAC mismatch", ErrUnauthorized)
	}
	return id, gen, nil
}

// createMu serializes this process's key creation, so no minter reads a key
// file another one has created but not yet written. The controllers of every
// city a supervisor runs share the process; creation is exclusive on disk
// (O_EXCL) besides, so a second process loses the create and loads the key.
var createMu sync.Mutex

// loadOrCreateKey loads the key at path, creating it when it does not exist.
// Two creators racing both end with the one key the winner wrote.
func loadOrCreateKey(path string) ([]byte, error) {
	createMu.Lock()
	defer createMu.Unlock()
	key, err := loadKey(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	key, err = createKey(path)
	if errors.Is(err, os.ErrExist) {
		return loadKey(path)
	}
	return key, err
}

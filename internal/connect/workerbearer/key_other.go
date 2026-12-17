//go:build !unix

package workerbearer

import "errors"

// errNoKeyStore: the connect key file rules (DES-CN D7) are unix-only.
var errNoKeyStore = errors.New("worker bearer keys need a unix host")

func loadKey(string) ([]byte, error)   { return nil, errNoKeyStore }
func createKey(string) ([]byte, error) { return nil, errNoKeyStore }

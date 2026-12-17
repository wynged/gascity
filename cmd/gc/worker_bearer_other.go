//go:build !unix

package main

import "errors"

// workerBearerKey is unsupported off unix: the connect key file rules
// (tokenrender) are unix-only.
func workerBearerKey(string) ([]byte, error) {
	return nil, errors.New("the worker bearer key is supported only on unix hosts")
}

//go:build unix

package workerbearer

import "github.com/gastownhall/gascity/internal/connect/tokenrender"

func loadKey(path string) ([]byte, error)   { return tokenrender.LoadKey(path) }
func createKey(path string) ([]byte, error) { return tokenrender.CreateKey(path) }

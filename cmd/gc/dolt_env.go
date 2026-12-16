package main

import (
	"os"
	"strings"

	"github.com/gastownhall/gascity/internal/beads/contract"
)

// gcDoltSkip reports whether this process must leave the Dolt server
// lifecycle alone: GC_DOLT=skip, or a forwarded target
// (contract.ForwardedDoltEnv), where the server runs on another machine and
// starting one here would split the store.
func gcDoltSkip() bool {
	return strings.TrimSpace(os.Getenv("GC_DOLT")) == "skip" || contract.DoltForwarded()
}

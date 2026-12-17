// Package workerbearer is the per-session credential of the supervisor's
// worker listener: the bearer a box session presents on every
// /v0/city/{cityName}/worker/* call, and the city key it is MACed with.
//
// The bearer is connect.MintBearer(K, city, session id, generation): it names
// one incarnation of one session row, so it dies when the row's generation
// moves (a restart or re-mint) and a stale pane cannot act. K is the city's
// connect key (DES-CN D7) at KeyPath, <city>/.gc/connect/key, created by the
// controller on first need (Mint) and only read by the verifier (Verify).
//
// The controller mints (Mint) when it builds a box session's start
// environment from the session row; the API verifies (Verify) before every
// worker handler. Neither logs or prints a key or a bearer.
package workerbearer

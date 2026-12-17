package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gastownhall/gascity/internal/api"
	"github.com/gastownhall/gascity/internal/events"
	"github.com/gastownhall/gascity/internal/mail"
	"github.com/gastownhall/gascity/internal/runtime"
	"github.com/gastownhall/gascity/internal/session"
)

// The session-scoped commands a box session runs over the worker API
// (worker_transport.go). Each shares its local path's output code, so a
// script reading gc's output reads the same lines and exit codes from a box.

// workerMailSender is gc mail send's provider over the worker API: the
// controller sends as the bearer's session and resolves the recipient.
type workerMailSender struct{ bw *boxWorker }

// Send sends through POST .../worker/mail. from is the session's own
// identity (cmdMailSendOverWorker checked it); the server binds the sender to
// the bearer's session whatever it is.
func (s workerMailSender) Send(_, to, subject, body string) (mail.Message, error) {
	return s.bw.client.SendMail(context.Background(), to, subject, body)
}

func (workerMailSender) resolvesRecipient() {}

// cmdMailSendOverWorker is gc mail send on a box session: the send goes to
// the controller as the session, and doMailSendJSON prints the result as the
// local path does. The controller records mail.sent. Only what the worker
// route serves is accepted: --all (which lists every live session) is
// refused, as is a --from naming anyone but the session itself. --notify's
// nudge is not served, and is reported as a failed nudge after the send, as
// the local path reports one. --dedup sends without dedup and says so, as for
// a provider without it.
func cmdMailSendOverWorker(bw *boxWorker, args []string, notify, all bool, from, to, subject, message, dedupKey string, jsonOut bool, stdout, stderr io.Writer) int {
	if all {
		fmt.Fprintln(stderr, "gc mail send: --all is not served from a box session: it lists every live session, and the worker API acts on this session only; run it on the controller host") //nolint:errcheck // best-effort stderr
		return 1
	}
	if strings.TrimSpace(from) != "" {
		self, err := bw.Self()
		if err != nil {
			fmt.Fprintf(stderr, "gc mail send: %v\n", err) //nolint:errcheck // best-effort stderr
			return 1
		}
		if !namesWorkerSelf(self, from) {
			fmt.Fprintf(stderr, "gc mail send: --from %q does not match this session's own identity: from a box session the worker API sends as session %s only\n", from, self.SessionID) //nolint:errcheck // best-effort stderr
			return 1
		}
	}
	args, ok := mailSendArgs(args, false, to, subject, message, stderr)
	if !ok {
		return 1
	}
	var nf nudgeFunc
	if notify {
		nf = func(string, string) (string, error) {
			return "", errors.New("--notify is not served over the worker API; the recipient sees the message at its next mail check")
		}
	}
	return doMailSendJSON(workerMailSender{bw: bw}, events.Discard, nil, "", args, nf, dedupKey, jsonOut, stdout, stderr)
}

// runtimeDrainAckOverWorker is gc runtime drain-ack on a box session: the
// session's own ack, run by the controller (POST .../worker/drain-ack) and
// fenced to GC_INSTANCE_TOKEN. Acking another session is refused: the
// bearer acts on this session only. Output and exit codes are the local
// path's (writeDrainAckResult; drainAckRefused for a refusal).
func runtimeDrainAckOverWorker(bw *boxWorker, args []string, jsonOutput, operator bool, stdout, stderr io.Writer) int {
	const verb = "gc runtime drain-ack"
	if operator {
		fmt.Fprintf(stderr, "%s: --operator acks another session, which a box session cannot do: the worker API acts on this session only; run it on the controller host\n", verb) //nolint:errcheck // best-effort stderr
		return 1
	}
	display := defaultSessionDisplayIdentity()
	sessionName := currentSessionNameFromEnv()
	if len(args) > 0 || jsonOutput || sessionName == "" {
		self, err := bw.Self()
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", verb, err) //nolint:errcheck // best-effort stderr
			return 1
		}
		if len(args) > 0 && !namesWorkerSelf(self, args[0]) {
			fmt.Fprintf(stderr, "%s: %q is not this session: from a box session the worker API acks session %s only; ack another session on the controller host\n", verb, args[0], self.SessionID) //nolint:errcheck // best-effort stderr
			return 1
		}
		if len(args) > 0 {
			display = args[0]
		}
		if sessionName == "" {
			sessionName = self.SessionName
		}
		if display == "" {
			display = sessionName
		}
	}
	token := strings.TrimSpace(os.Getenv(runtime.InstanceTokenEnv))
	if token == "" {
		fmt.Fprintf(stderr, "%s: %s is not set, so the ack cannot be bound to this session's incarnation; nothing acknowledged\n", verb, runtime.InstanceTokenEnv) //nolint:errcheck // best-effort stderr
		return drainAckRefused
	}
	res, err := bw.client.DrainAck(context.Background(), token)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", verb, err) //nolint:errcheck // best-effort stderr
		if api.IsWorkerError(err, api.WorkerRefused) {
			return drainAckRefused
		}
		return 1
	}
	writeWorkerWarnings(res.Warnings, stderr)
	return writeDrainAckResult(jsonOutput, sessionName, display, res.Message, stdout, stderr)
}

// runtimeRequestRestartOverWorker is gc runtime request-restart on a box
// session: the restart request is recorded by the controller (POST
// .../worker/request-restart), fenced to GC_INSTANCE_TOKEN, and the line it
// prints is the one the local path prints (restartRequestedLine, run by the
// controller). --key is refused: its op lives in the controller's op
// journal, which the worker API does not serve.
func runtimeRequestRestartOverWorker(bw *boxWorker, key string, stdout, stderr io.Writer) int {
	const verb = "gc runtime request-restart"
	if strings.TrimSpace(key) != "" {
		fmt.Fprintf(stderr, "%s: --key records a restart op in the controller's op journal, which a box session cannot reach over the worker API; nothing requested. Run it without --key, or on the controller host\n", verb) //nolint:errcheck // best-effort stderr
		return 1
	}
	token := strings.TrimSpace(os.Getenv(runtime.InstanceTokenEnv))
	if token == "" {
		fmt.Fprintf(stderr, "%s: %s\n", verb, rowFirstRestart{display: defaultSessionDisplayIdentity()}.notRecorded(session.ErrRestartRequestUnfenced)) //nolint:errcheck // best-effort stderr
		return 1
	}
	res, err := bw.client.RequestRestart(context.Background(), token)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", verb, err) //nolint:errcheck // best-effort stderr
		return 1
	}
	writeWorkerWarnings(res.Warnings, stderr)
	fmt.Fprintln(stdout, res.Message) //nolint:errcheck // best-effort stdout
	return 0
}

// writeWorkerWarnings prints the warnings a worker operation reported, each
// as the controller's run of the command wrote it.
func writeWorkerWarnings(warnings []string, stderr io.Writer) {
	for _, w := range warnings {
		fmt.Fprintln(stderr, w) //nolint:errcheck // best-effort stderr
	}
}

// currentSessionNameFromEnv is the runtime session name the session's
// environment carries, as currentSessionRuntimeTarget reads it.
func currentSessionNameFromEnv() string {
	if name := strings.TrimSpace(os.Getenv("GC_TMUX_SESSION")); name != "" {
		return name
	}
	return strings.TrimSpace(os.Getenv("GC_SESSION_NAME"))
}

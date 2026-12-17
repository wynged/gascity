package ssh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gastownhall/gascity/internal/runtime"
	"github.com/gastownhall/gascity/internal/runtime/proctable"
)

// This file is the ssh provider's v2 surface (PAR-SSH): the fresh liveness
// read with the session's tmux object, the identity read, the exact-object
// kills and the attested listing. Each is one remote command over the
// connection, run on the box's tmux as the local tmux provider runs it on its
// own. The rule throughout: only the box's own answer proves a session gone.
// A box that cannot be reached, that refuses this client, or whose tmux fails
// in a way that does not prove the session gone is "could not tell", an
// error, never absent, dead, a corpse or a zombie.

// The ssh provider's v2 surface, checked at compile time.
var (
	_ runtime.FreshLivenessObserver = (*Provider)(nil)
	_ runtime.IdentityObserver      = (*Provider)(nil)
	_ runtime.SessionObjectKiller   = (*Provider)(nil)
	_ runtime.ListingAttestation    = (*Provider)(nil)
)

// absentMark is the line a box script prints when the box's tmux proved
// nothing is there ([tmuxAnswer]).
const absentMark = "--gc-absent--"

// panesMark separates an observation's object rows from its process probe.
const panesMark = "--gc-panes--"

// exitCouldNotTell is the exit a box script takes when tmux failed in a way
// that says nothing about the session ([tmuxAnswer]).
const exitCouldNotTell = 4

// printOut is the box-script line that prints what [tmuxAnswer] kept.
const printOut = "printf '%s\\n' \"$out\"\n"

// boxUnixSocketTable is the box's table of bound unix sockets (Linux's
// /proc/net/unix), read when tmux finds no server on its socket path. A
// variable so a test can stand in its own.
var boxUnixSocketTable = "/proc/net/unix"

// tmuxAnswer is a box-script fragment that runs `tmux <args>` and keeps what
// it printed in $out. When tmux fails, only its own words can prove nothing
// is there, which ends the script with [absentMark]: the server answered that
// it has no such session (or none at all). With noServerIsAbsent, so does a
// socket path no server listens on: tmux found the socket file missing ("error
// connecting to <path> (...)" for a path that does not exist) or refused ("no
// server running on <path>"), and, where the box lists its bound unix sockets
// (Linux), no process holds that path bound, which a live server whose socket
// file was removed would. Any other failure (another connect error, a missing
// tmux, a denied socket) ends the script with [exitCouldNotTell] and tmux's
// words.
func tmuxAnswer(args []string, noServerIsAbsent bool) string {
	var b strings.Builder
	b.WriteString("out=$(tmux " + shellQuote(args) + " 2>&1); rc=$?\n")
	b.WriteString("if [ \"$rc\" -ne 0 ]; then\n")
	b.WriteString("  sock=\n")
	b.WriteString("  case $out in\n")
	b.WriteString("  *\"can't find session\"*|*\"no such session\"*|*\"session not found\"*|*\"no current target\"*) echo " + absentMark + "; exit 0 ;;\n")
	if noServerIsAbsent {
		b.WriteString("  *\"no server running on \"*) sock=${out#*no server running on } ;;\n")
		b.WriteString("  *\"error connecting to \"*) sock=${out#*error connecting to }; sock=${sock% (*} ;;\n")
	}
	b.WriteString("  esac\n")
	if noServerIsAbsent {
		b.WriteString("  sock=$(printf '%s\\n' \"$sock\" | head -n 1)\n")
		b.WriteString("  case $out in *\"error connecting to \"*) if [ -e \"$sock\" ] || [ -L \"$sock\" ]; then sock=; fi ;; esac\n")
		b.WriteString("  if [ -n \"$sock\" ]; then\n")
		b.WriteString("    table=" + shellQuote([]string{boxUnixSocketTable}) + "\n")
		b.WriteString("    if [ -r \"$table\" ] && awk -v p=\" $sock\" 'length($0) >= length(p) && substr($0, length($0) - length(p) + 1) == p { f = 1 } END { exit !f }' \"$table\"; then :; else echo " + absentMark + "; exit 0; fi\n")
		b.WriteString("  fi\n")
	}
	b.WriteString("  printf '%s\\n' \"$out\"; exit " + fmt.Sprint(exitCouldNotTell) + "\n")
	b.WriteString("fi\n")
	return b.String()
}

// runTmuxAnswer runs a box script built on [tmuxAnswer] for name and returns
// its output, or absent when the box proved nothing is there. A transport
// failure is returned as the connection classed it
// (runtime.ErrRuntimeUnavailable, or a refusal); a script that could not tell
// wraps runtime.ErrRuntimeUnavailable with tmux's words.
func (p *Provider) runTmuxAnswer(ctx context.Context, name, script string) (out string, absent bool, err error) {
	raw, code, err := p.conn.Exec(ctx, name, []string{"sh", "-c", script})
	p.noteTransport(err)
	if err != nil {
		return "", false, err
	}
	text := strings.TrimRight(string(raw), "\n")
	if code != 0 {
		detail := strings.TrimSpace(text)
		if i := strings.IndexByte(detail, '\n'); i >= 0 {
			detail = detail[:i]
		}
		return "", false, fmt.Errorf("%w: the box's tmux could not tell (exit %d): %s", runtime.ErrRuntimeUnavailable, code, detail)
	}
	if first, _, _ := strings.Cut(text, "\n"); strings.TrimSpace(first) == absentMark {
		return "", true, nil
	}
	return text, false, nil
}

// observeRowFormat is one pane row of a fresh read: "<mark> <pid> <dead>
// <session id> <created>". The mark and pid lead, so the rows cut to their
// first two fields are [paneTreeRunsNames]'s pane rows. Spaces separate the
// fields, as in [agentPaneRowFormat], and none can contain one.
const observeRowFormat = runtime.TmuxAgentPaneMarkerFormat + " #{pane_pid} #{pane_dead} #{session_id} #{session_created}"

// observeScript is a fresh read's box script: the session's panes, and, with
// withProcesses, the process probe over their trees after [panesMark].
func observeScript(name string, withProcesses bool) string {
	s := tmuxAnswer([]string{"list-panes", "-s", "-t", paneTarget(name), "-F", observeRowFormat}, true) + printOut
	if !withProcesses {
		return s
	}
	return s + "echo " + panesMark + "\n" +
		"panes=$(printf '%s\\n' \"$out\" | awk '{print $1, $2}')\n" +
		paneProcessTablesScript()
}

// observedPane is one pane of a fresh read.
type observedPane struct {
	pid  string
	dead bool
}

// observation is a fresh read of a session the box holds: its tmux object,
// its panes, and the process probe's output ("" when not asked).
type observation struct {
	objectID, created string
	panes             []observedPane
	processes         string
}

// parseObservation reads observeScript's output for a session the box holds.
// Rows that are malformed, or that disagree on the session object, are an
// error: the read could not tell.
func parseObservation(out string) (observation, error) {
	rows, processes, _ := strings.Cut(out, panesMark+"\n")
	var o observation
	for _, line := range strings.Split(rows, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 5 || (f[2] != "0" && f[2] != "1") {
			return observation{}, fmt.Errorf("malformed pane row (%d fields)", len(f))
		}
		if err := runtime.ValidateTmuxSessionObject(f[3], f[4]); err != nil {
			return observation{}, err
		}
		if o.objectID == "" {
			o.objectID, o.created = f[3], f[4]
		} else if f[3] != o.objectID || f[4] != o.created {
			return observation{}, errors.New("pane rows name two session objects")
		}
		o.panes = append(o.panes, observedPane{pid: f[1], dead: f[2] == "1"})
	}
	if len(o.panes) == 0 {
		return observation{}, errors.New("a listed session with no panes")
	}
	o.processes = processes
	return o, nil
}

// ObserveLivenessSince implements [runtime.FreshLivenessObserver]. The ssh
// provider keeps no cache: every read is one remote command taken after the
// call began, so it is taken at or after since. It reports the session's tmux
// object (#{session_id}, #{session_created}) for an exact-object kill; a
// session whose panes are all dead is a corpse; one with exactly one pane,
// live, reports that pane's pid for a zombie kill. Given processNames, Alive
// is the agent's process found in the session's agent pane tree, as
// [Provider.ProcessAlive] judges it (a process table that cannot be read
// reads alive). The session is absent only when the box's tmux proves it
// ([tmuxAnswer]); a box that cannot be reached, that refuses this client, or
// whose answer cannot be read is an error and a zero Liveness.
func (p *Provider) ObserveLivenessSince(name string, processNames []string, _ time.Time) (runtime.Liveness, error) {
	if checkName(name) != nil {
		return runtime.Liveness{}, nil
	}
	names := proctable.ProcessNameSet(processNames)
	ctx, cancel := p.verbContext()
	defer cancel()
	out, absent, err := p.runTmuxAnswer(ctx, name, observeScript(name, len(names) > 0))
	if err != nil {
		return runtime.Liveness{}, fmt.Errorf("ssh observe %q: %w", name, err)
	}
	if absent {
		return runtime.Liveness{}, nil
	}
	o, err := parseObservation(out)
	if err != nil {
		return runtime.Liveness{}, fmt.Errorf("%w: ssh observe %q: %w", runtime.ErrRuntimeUnavailable, name, err)
	}
	live := runtime.Liveness{ObjectID: o.objectID, ObjectCreated: o.created}
	for _, pane := range o.panes {
		live.Running = live.Running || !pane.dead
	}
	if !live.Running {
		live.Corpse = true
		return live, nil
	}
	if len(o.panes) == 1 && runtime.ValidateTmuxPanePID(o.panes[0].pid) == nil {
		live.PanePID = o.panes[0].pid
	}
	live.Alive = len(names) == 0 || p.judgePaneTrees(o.processes, names)
	return live, nil
}

// identityKeys are the identity env keys [Provider.ObserveIdentity] reads.
var identityKeys = []string{"GC_SESSION_ID", "GC_RUNTIME_EPOCH", "GC_INSTANCE_TOKEN", "GT_PROCESS_NAMES"}

// IdentityObservable implements [runtime.IdentityObserver]: the session's
// tmux environment is readable in one remote command.
func (p *Provider) IdentityObservable() bool { return true }

// ObserveIdentity implements [runtime.IdentityObserver]: the identity keys
// of the session's tmux environment, which Start sets with the session
// (new-session -e), so a listed session already carries them. The box
// filters its environment to those keys, so no other value, secrets
// included, crosses the connection, and no error carries a value. A session
// the box's tmux proves absent is [runtime.ErrSessionNotFound]; a box that
// cannot be reached, that refuses this client, or whose tmux cannot tell is
// an error, never an empty identity.
func (p *Provider) ObserveIdentity(name string) (map[string]string, error) {
	if err := checkName(name); err != nil {
		return nil, fmt.Errorf("ssh observe identity: %w", err)
	}
	ctx, cancel := p.verbContext()
	defer cancel()
	script := tmuxAnswer([]string{"show-environment", "-t", sessionTarget(name)}, true) +
		"printf '%s\\n' \"$out\" | grep -E " + shellQuote([]string{"^(" + strings.Join(identityKeys, "|") + ")="}) + " || true\n"
	out, absent, err := p.runTmuxAnswer(ctx, name, script)
	if err != nil {
		return nil, fmt.Errorf("ssh observe identity %q: %w", name, err)
	}
	if absent {
		return nil, fmt.Errorf("%w: ssh session %q", runtime.ErrSessionNotFound, name)
	}
	identity := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok && value != "" {
			identity[key] = value
		}
	}
	return identity, nil
}

// KillCorpseObject implements [runtime.SessionObjectKiller] on the box's
// tmux: it kills objectID only while that session was created at created,
// is named name, has no client attached and has one window with one pane,
// which is dead, re-checked by tmux in the same command as the kill
// ([runtime.TmuxCorpseKillCondition]).
func (p *Provider) KillCorpseObject(name, objectID, created string) (runtime.SessionObjectKillResult, error) {
	if err := validateSessionObject(name, objectID, created); err != nil {
		return runtime.SessionObjectNotKilled, err
	}
	return p.killSessionObject(name, objectID, created, runtime.TmuxCorpseKillCondition(name, created), runtime.SessionObjectLive)
}

// KillZombieObject implements [runtime.SessionObjectKiller] on the box's
// tmux: it kills objectID only while that session was created at created,
// is named name, has no client attached and has one window with one live
// pane whose pid is panePID ([runtime.TmuxZombieKillCondition]).
func (p *Provider) KillZombieObject(name, objectID, created, panePID string) (runtime.SessionObjectKillResult, error) {
	if err := validateSessionObject(name, objectID, created); err != nil {
		return runtime.SessionObjectNotKilled, err
	}
	if err := runtime.ValidateTmuxPanePID(panePID); err != nil {
		return runtime.SessionObjectNotKilled, err
	}
	return p.killSessionObject(name, objectID, created, runtime.TmuxZombieKillCondition(name, created, panePID), runtime.SessionObjectChanged)
}

// validateSessionObject keeps every value a kill embeds in its command to a
// safe tmux name, a "$N" id and a decimal creation time.
func validateSessionObject(name, objectID, created string) error {
	if err := checkName(name); err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrInvalidSessionObject, err)
	}
	return runtime.ValidateTmuxSessionObject(objectID, created)
}

// killSessionObject runs the re-check and the kill as one tmux command on the
// box ([runtime.TmuxKillSessionObjectArgs]) and reads its output
// ([runtime.ParseTmuxKillSessionObject]). Only the server's answer that the
// id names no session reads as gone. A missing server is not that answer
// (the local provider's rule), and neither is a box that cannot be reached,
// that refuses this client, or whose tmux fails otherwise: each kills nothing
// and is an error.
func (p *Provider) killSessionObject(name, objectID, created, cond string, refused runtime.SessionObjectKillResult) (runtime.SessionObjectKillResult, error) {
	ctx, cancel := p.verbContext()
	defer cancel()
	out, absent, err := p.runTmuxAnswer(ctx, name, tmuxAnswer(runtime.TmuxKillSessionObjectArgs(objectID, cond), false)+printOut)
	switch {
	case err != nil:
		return runtime.SessionObjectNotKilled, fmt.Errorf("ssh kill session object %s (%s): %w", objectID, name, err)
	case absent:
		return runtime.SessionObjectGone, nil
	}
	res, err := runtime.ParseTmuxKillSessionObject(out, name, created, refused)
	if err != nil {
		return res, fmt.Errorf("ssh kill session object %s (%s): %w", objectID, name, err)
	}
	return res, nil
}

// ListRunningComplete implements [runtime.ListingAttestation]: an error-free
// [Provider.ListRunning] is the box's tmux listing every session it holds,
// or proving it holds none.
func (p *Provider) ListRunningComplete() bool { return true }

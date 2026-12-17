package runtime

import (
	"fmt"
	"regexp"
	"strings"
)

// This file is the tmux half of [SessionObjectKiller] that does not depend on
// where tmux runs: the one command that re-checks a session object and kills
// it, and how its output reads. The local tmux provider runs it on its own
// server; the ssh provider runs it on the box's.

var (
	tmuxSessionObjectIDRe = regexp.MustCompile(`^\$[0-9]+$`)
	tmuxDecimalRe         = regexp.MustCompile(`^[0-9]+$`)
)

// ValidateTmuxSessionObject keeps a tmux session object's id ("$3") and
// creation time (decimal unix seconds) to their charsets, so neither can
// change the command or the format a kill embeds them in. The error wraps
// [ErrInvalidSessionObject]. The session name is the caller's to check.
func ValidateTmuxSessionObject(objectID, created string) error {
	if !tmuxSessionObjectIDRe.MatchString(objectID) {
		return fmt.Errorf("%w: session object id %q must match %s", ErrInvalidSessionObject, objectID, tmuxSessionObjectIDRe)
	}
	if !tmuxDecimalRe.MatchString(created) {
		return fmt.Errorf("%w: session creation time %q must be decimal", ErrInvalidSessionObject, created)
	}
	return nil
}

// ValidateTmuxPanePID keeps a zombie kill's pane pid decimal. The error
// wraps [ErrInvalidSessionObject].
func ValidateTmuxPanePID(panePID string) error {
	if !tmuxDecimalRe.MatchString(panePID) {
		return fmt.Errorf("%w: pane pid %q must be decimal", ErrInvalidSessionObject, panePID)
	}
	return nil
}

// TmuxCorpseKillCondition is the tmux format a corpse kill re-checks: the
// session was created at created, is named name, has no client attached and
// has one window with one pane, which is dead. #{pane_dead} reads only the
// active pane, so a second pane, which may be live, refuses. The values must
// be validated first.
func TmuxCorpseKillCondition(name, created string) string {
	return fmt.Sprintf("#{&&:#{==:#{session_created},%s},#{&&:#{==:#{session_name},%s},#{&&:#{==:#{session_attached},0},#{&&:#{==:#{session_windows},1},#{&&:#{==:#{window_panes},1},#{pane_dead}}}}}}", created, name)
}

// TmuxZombieKillCondition is the tmux format a zombie kill re-checks: the
// session was created at created, is named name, has no client attached and
// has one window with one live pane whose pid is panePID. The values must be
// validated first.
func TmuxZombieKillCondition(name, created, panePID string) string {
	return fmt.Sprintf("#{&&:#{==:#{session_created},%s},#{&&:#{==:#{session_name},%s},#{&&:#{==:#{session_attached},0},#{&&:#{==:#{session_windows},1},#{&&:#{==:#{window_panes},1},#{&&:#{!=:#{pane_dead},1},#{==:#{pane_pid},%s}}}}}}}", created, name, panePID)
}

// TmuxKillSessionObjectArgs is the tmux argv (without the tmux binary and its
// socket flags) of `if-shell -F -t <id> <cond> 'kill-session -t <id>'
// <report>`: the re-check and the kill as one command. The kill branch prints
// nothing; the refusal branch prints the session's creation time and name
// ([ParseTmuxKillSessionObject]). The id is used verbatim and single-quoted,
// so tmux does not expand "$N" as a variable.
func TmuxKillSessionObjectArgs(objectID, cond string) []string {
	report := fmt.Sprintf("display-message -t '%s' -p 'refused #{session_created} #{session_name}'", objectID)
	return []string{"if-shell", "-F", "-t", objectID, cond, fmt.Sprintf("kill-session -t '%s'", objectID), report}
}

// ParseTmuxKillSessionObject reads the output of a [TmuxKillSessionObjectArgs]
// command tmux ran without error: nothing is a kill; a refusal reads as gone
// (another object holds the id), a rename, or refused. tmux 3.4 evaluates an
// id that names no session in an empty context: the condition, which requires
// a non-empty name, is false, and the report prints neither, which reads as
// gone. Any other output is an error.
func ParseTmuxKillSessionObject(out, name, created string, refused SessionObjectKillResult) (SessionObjectKillResult, error) {
	out = strings.TrimSpace(out)
	if out == "" {
		return SessionObjectKilled, nil
	}
	if fields := strings.SplitN(out, " ", 3); fields[0] == "refused" {
		switch {
		case len(fields) < 2 || fields[1] != created:
			return SessionObjectGone, nil
		case len(fields) == 3 && fields[2] == name:
			return refused, nil
		}
		return SessionObjectRenamed, nil
	}
	return SessionObjectNotKilled, fmt.Errorf("unexpected output %q", out)
}

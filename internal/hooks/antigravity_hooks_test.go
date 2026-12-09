package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestAntigravityHooksRunOncePerTurn runs each shipped Antigravity hook
// command under sh with a fake gc and checks when it reaches gc. Antigravity
// fires PreInvocation before every model call of a turn and numbers those
// calls from zero in the payload's invocationNum. Each call of the hooks spawns
// a gc that opens the city store, so the commands forward only the turn's
// first call (invocationNum 0), and a payload without invocationNum, to gc,
// with the payload intact on gc's stdin and gc's output as the hook's.
func TestAntigravityHooksRunOncePerTurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Antigravity hook commands are POSIX sh")
	}
	payload := func(invocation string) string {
		return `{"conversationId":"c-1","hookEventName":"PreInvocation",` + invocation + `"lastUserInput":"hi"}`
	}
	cases := []struct {
		name    string
		stdin   string
		wantRun bool
	}{
		{name: "first model call of a turn", stdin: payload(`"invocationNum":0,`), wantRun: true},
		{name: "second model call", stdin: payload(`"invocationNum":1,`), wantRun: false},
		{name: "twelfth model call", stdin: payload(`"invocationNum":12,`), wantRun: false},
		{name: "spaced later call", stdin: payload(`"invocationNum": 3,`), wantRun: false},
		{name: "spaced first call", stdin: payload(`"invocationNum": 0,`), wantRun: true},
		{name: "no invocationNum", stdin: payload(``), wantRun: true},
	}
	for label, command := range extractAntigravityOverlayCommands(t) {
		for _, tc := range cases {
			t.Run(label+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				record := filepath.Join(dir, "stdin")
				fakeGC := filepath.Join(dir, "gc")
				script := "#!/bin/sh\ncat > " + record + "\necho injected\n"
				if err := os.WriteFile(fakeGC, []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("sh", "-c", command)
				cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GC_BIN=" + fakeGC}
				cmd.Stdin = strings.NewReader(tc.stdin)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("hook command failed: %v\n%s", err, out)
				}
				got, err := os.ReadFile(record)
				ran := err == nil
				if ran != tc.wantRun {
					t.Fatalf("gc invoked = %v, want %v", ran, tc.wantRun)
				}
				if ran && strings.TrimSpace(string(got)) != tc.stdin {
					t.Errorf("gc stdin = %q, want the hook payload %q", got, tc.stdin)
				}
				wantOut := ""
				if tc.wantRun {
					wantOut = "injected\n"
				}
				if string(out) != wantOut {
					t.Errorf("hook output = %q, want gc's output %q", out, wantOut)
				}
			})
		}
	}
}

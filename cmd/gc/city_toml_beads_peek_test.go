package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeBeadsPeekCityTOML(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "city.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// agePeekedCityTOML sets path's modification time to age ago, past the window
// in which a just-written file's answer is not remembered.
func agePeekedCityTOML(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// countPeekDecodes runs fn and returns how many city.toml decodes it caused.
func countPeekDecodes(fn func()) int64 {
	before := cityTOMLBeadsPeekDecodes.Load()
	fn()
	return cityTOMLBeadsPeekDecodes.Load() - before
}

// TestCityTOMLBeadsPeekDecodesOncePerInvocation pins the peek's cost inside a
// one-shot command. peekBeadsProvider and peekBeadsBackend read one table of
// city.toml, but decoding TOML means decoding the whole file: about 15 ms for a
// production-sized city.toml, paid 10 times by one `gc bd show` on
// maintainer-city. Inside an invocation memo scope the file is decoded once.
func TestCityTOMLBeadsPeekDecodesOncePerInvocation(t *testing.T) {
	path := writeBeadsPeekCityTOML(t, t.TempDir(), "[workspace]\nname = \"demo\"\n\n[beads]\nprovider = \"bd\"\nbackend = \"doltlite\"\n")

	t.Run("inside a scope", func(t *testing.T) {
		end := beginInvocationConfigMemo()
		defer end()
		before := cityTOMLBeadsPeekDecodes.Load()
		for range 3 {
			if got := peekBeadsProvider(path); got != "bd" {
				t.Fatalf("peekBeadsProvider = %q, want bd", got)
			}
			if got := peekBeadsBackend(path); got != "doltlite" {
				t.Fatalf("peekBeadsBackend = %q, want doltlite", got)
			}
		}
		if got := cityTOMLBeadsPeekDecodes.Load() - before; got != 1 {
			t.Fatalf("city.toml decodes = %d, want 1 per scope", got)
		}
	})

	t.Run("outside a scope an unchanged file is decoded once", func(t *testing.T) {
		agePeekedCityTOML(t, path, time.Minute)
		before := cityTOMLBeadsPeekDecodes.Load()
		for range 3 {
			peekBeadsProvider(path)
			peekBeadsBackend(path)
		}
		if got := cityTOMLBeadsPeekDecodes.Load() - before; got != 1 {
			t.Fatalf("city.toml decodes = %d, want 1 for an unchanged file", got)
		}
	})

	t.Run("an unset field is still a decoded answer", func(t *testing.T) {
		unset := writeBeadsPeekCityTOML(t, t.TempDir(), "[beads]\nprovider = \"bd\"\n")
		end := beginInvocationConfigMemo()
		defer end()
		before := cityTOMLBeadsPeekDecodes.Load()
		for range 3 {
			if got := peekCityTOMLBeads(unset); got != (cityTOMLBeadsPeek{Provider: "bd"}) {
				t.Fatalf("peekCityTOMLBeads = %+v, want provider bd and no backend", got)
			}
		}
		if got := cityTOMLBeadsPeekDecodes.Load() - before; got != 1 {
			t.Fatalf("city.toml decodes = %d, want 1 per scope: an unset backend is an answer, not a failure", got)
		}
	})
}

// TestCityTOMLBeadsPeekDecodesEachFieldOnItsOwn pins that a [beads] field
// holding a non-string value is answered as unset without blanking the other
// field: a non-string provider must not hide backend = "doltlite", or
// beadsBackend falls back to dolt and the city is treated as managed Dolt. Such
// a partial answer is not remembered, so the next peek in the scope sees the
// file once it is fixed. Keys match the way the config loader matches them,
// case-insensitively.
func TestCityTOMLBeadsPeekDecodesEachFieldOnItsOwn(t *testing.T) {
	rewritten := cityTOMLBeadsPeek{Provider: "file", Backend: "dolt"}
	for _, tc := range []struct {
		name string
		body string
		want cityTOMLBeadsPeek
		// partial is set when a field could not be decoded, so the scope must
		// not remember the answer.
		partial bool
	}{
		{
			name:    "non-string provider",
			body:    "[beads]\nprovider = 1\nbackend = \"doltlite\"\n",
			want:    cityTOMLBeadsPeek{Backend: "doltlite"},
			partial: true,
		},
		{
			name:    "non-string backend",
			body:    "[beads]\nprovider = \"bd\"\nbackend = [\"doltlite\"]\n",
			want:    cityTOMLBeadsPeek{Provider: "bd"},
			partial: true,
		},
		{
			name: "keys in another case",
			body: "[Beads]\nProvider = \"file\"\nBACKEND = \"doltlite\"\n",
			want: cityTOMLBeadsPeek{Provider: "file", Backend: "doltlite"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeBeadsPeekCityTOML(t, dir, tc.body)
			check := func(t *testing.T) {
				t.Helper()
				if got := peekBeadsProvider(path); got != tc.want.Provider {
					t.Fatalf("peekBeadsProvider = %q, want %q", got, tc.want.Provider)
				}
				if got := peekBeadsBackend(path); got != tc.want.Backend {
					t.Fatalf("peekBeadsBackend = %q, want %q", got, tc.want.Backend)
				}
			}
			t.Run("outside a scope", check)
			t.Run("inside a scope", func(t *testing.T) {
				end := beginInvocationConfigMemo()
				defer end()
				check(t)
				writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"file\"\nbackend = \"dolt\"\n")
				want := tc.want
				if tc.partial {
					want = rewritten
				}
				if got := peekCityTOMLBeads(path); got != want {
					t.Fatalf("peek after the file was rewritten = %+v, want %+v: the scope remembers only an answer that decoded both fields", got, want)
				}
			})
		})
	}
}

// TestCityTOMLBeadsPeekDoesNotRememberAFailedRead pins that only a decoded
// answer is shared: a peek that could not read or parse the file is retried by
// the next caller, the same rule the composed-config memo keeps for errors.
func TestCityTOMLBeadsPeekDoesNotRememberAFailedRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "city.toml")
	end := beginInvocationConfigMemo()
	defer end()
	if got := peekBeadsProvider(path); got != "" {
		t.Fatalf("peekBeadsProvider(missing) = %q, want empty", got)
	}
	writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"file\"\n")
	if got := peekBeadsProvider(path); got != "file" {
		t.Fatalf("peekBeadsProvider after the file appeared = %q, want file", got)
	}
	other := filepath.Join(t.TempDir(), "city.toml")
	writeBeadsPeekCityTOML(t, filepath.Dir(other), "[beads\nprovider = broken")
	if got := peekBeadsProvider(other); got != "" {
		t.Fatalf("peekBeadsProvider(unparsable) = %q, want empty", got)
	}
	writeBeadsPeekCityTOML(t, filepath.Dir(other), "[beads]\nprovider = \"bd\"\n")
	if got := peekBeadsProvider(other); got != "bd" {
		t.Fatalf("peekBeadsProvider after the file was fixed = %q, want bd", got)
	}
}

// TestGcBdPassthroughDecodesCityTOMLOnce pins the passthrough end to end: a
// `gc bd show` decodes city.toml for its [beads] peeks once, however many
// guards and env builders ask.
func TestGcBdPassthroughDecodesCityTOMLOnce(t *testing.T) {
	newSingleExecTestCity(t)
	before := cityTOMLBeadsPeekDecodes.Load()
	var stdout, stderr bytes.Buffer
	if got := doBd([]string{"show", "demo-abc", "--json"}, &stdout, &stderr); got != 0 {
		t.Fatalf("doBd(show) = %d, want 0; stderr=%q", got, stderr.String())
	}
	if got := cityTOMLBeadsPeekDecodes.Load() - before; got != 1 {
		t.Fatalf("city.toml [beads] decodes = %d, want 1", got)
	}
}

// TestCityTOMLBeadsPeekStatMemo pins the peek's cost in a long-lived process.
// The supervisor's reconciler peeks city.toml per demand target per tick
// (buildDemandTargets -> controllerQueryRuntimeEnv -> scopeUsesProxiedDoltMode
// -> beadsBackend), outside any invocation scope, and decoding the whole file
// each time was 15% of its CPU. Outside a scope the peek is answered from a
// process-wide memo validated by os.Stat on every call, so an unchanged file is
// decoded once and an edit is still seen on the next peek.
func TestCityTOMLBeadsPeekStatMemo(t *testing.T) {
	t.Run("an unchanged file is decoded once", func(t *testing.T) {
		path := writeBeadsPeekCityTOML(t, t.TempDir(), "[beads]\nprovider = \"bd\"\nbackend = \"doltlite\"\n")
		agePeekedCityTOML(t, path, time.Minute)
		got := countPeekDecodes(func() {
			for range 50 {
				if p := peekCityTOMLBeads(path); p != (cityTOMLBeadsPeek{Provider: "bd", Backend: "doltlite"}) {
					t.Fatalf("peekCityTOMLBeads = %+v, want bd/doltlite", p)
				}
			}
		})
		if got != 1 {
			t.Fatalf("city.toml decodes for 50 peeks = %d, want 1", got)
		}
	})

	t.Run("an edit that changes the size is seen", func(t *testing.T) {
		dir := t.TempDir()
		path := writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"bd\"\n")
		agePeekedCityTOML(t, path, time.Minute)
		peekCityTOMLBeads(path)
		writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"file\"\n")
		agePeekedCityTOML(t, path, time.Minute)
		if got := countPeekDecodes(func() {
			if p := peekBeadsProvider(path); p != "file" {
				t.Fatalf("peekBeadsProvider after the edit = %q, want file", p)
			}
		}); got != 1 {
			t.Fatalf("decodes after the edit = %d, want 1", got)
		}
	})

	t.Run("a same-size edit with a new mtime is seen", func(t *testing.T) {
		dir := t.TempDir()
		path := writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"file\"\n")
		agePeekedCityTOML(t, path, 2*time.Minute)
		if p := peekBeadsProvider(path); p != "file" {
			t.Fatalf("peekBeadsProvider = %q, want file", p)
		}
		writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"exec\"\n")
		agePeekedCityTOML(t, path, time.Minute)
		if p := peekBeadsProvider(path); p != "exec" {
			t.Fatalf("peekBeadsProvider after a same-size edit = %q, want exec", p)
		}
	})

	t.Run("a file replaced at the same size and mtime is seen", func(t *testing.T) {
		dir := t.TempDir()
		path := writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"file\"\n")
		at := time.Now().Add(-time.Minute)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		if p := peekBeadsProvider(path); p != "file" {
			t.Fatalf("peekBeadsProvider = %q, want file", p)
		}
		next := filepath.Join(dir, "city.toml.next")
		if err := os.WriteFile(next, []byte("[beads]\nprovider = \"exec\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(next, at, at); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, path); err != nil {
			t.Fatal(err)
		}
		if p := peekBeadsProvider(path); p != "exec" {
			t.Fatalf("peekBeadsProvider after an atomic replace = %q, want exec", p)
		}
	})

	t.Run("a just-written file is not remembered", func(t *testing.T) {
		// File times are as coarse as the kernel clock tick, so a same-size
		// rewrite inside one tick keeps the stat; an answer is remembered only
		// once the file is older than that window.
		path := writeBeadsPeekCityTOML(t, t.TempDir(), "[beads]\nprovider = \"bd\"\n")
		if got := countPeekDecodes(func() {
			peekBeadsProvider(path)
			peekBeadsProvider(path)
		}); got != 2 {
			t.Fatalf("decodes for 2 peeks of a just-written file = %d, want 2", got)
		}
	})

	t.Run("a failed decode is retried", func(t *testing.T) {
		dir := t.TempDir()
		path := writeBeadsPeekCityTOML(t, dir, "[beads\nprovider = broken")
		agePeekedCityTOML(t, path, time.Minute)
		if got := countPeekDecodes(func() {
			for range 2 {
				if p := peekBeadsProvider(path); p != "" {
					t.Fatalf("peekBeadsProvider(unparsable) = %q, want empty", p)
				}
			}
		}); got != 2 {
			t.Fatalf("decodes for 2 peeks of an unparsable file = %d, want 2", got)
		}
		partial := writeBeadsPeekCityTOML(t, t.TempDir(), "[beads]\nprovider = 1\nbackend = \"doltlite\"\n")
		agePeekedCityTOML(t, partial, time.Minute)
		if got := countPeekDecodes(func() {
			for range 2 {
				if p := peekCityTOMLBeads(partial); p != (cityTOMLBeadsPeek{Backend: "doltlite"}) {
					t.Fatalf("peekCityTOMLBeads(partial) = %+v, want backend doltlite only", p)
				}
			}
		}); got != 2 {
			t.Fatalf("decodes for 2 peeks of a partial answer = %d, want 2", got)
		}
	})

	t.Run("a removed file answers empty", func(t *testing.T) {
		path := writeBeadsPeekCityTOML(t, t.TempDir(), "[beads]\nprovider = \"bd\"\n")
		agePeekedCityTOML(t, path, time.Minute)
		if p := peekBeadsProvider(path); p != "bd" {
			t.Fatalf("peekBeadsProvider = %q, want bd", p)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if p := peekCityTOMLBeads(path); p != (cityTOMLBeadsPeek{}) {
			t.Fatalf("peekCityTOMLBeads(removed) = %+v, want empty", p)
		}
	})

	t.Run("concurrent peeks and edits", func(t *testing.T) {
		dir := t.TempDir()
		path := writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"bd\"\n")
		agePeekedCityTOML(t, path, time.Minute)
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					switch p := peekBeadsProvider(path); p {
					case "bd", "file", "":
					default:
						t.Errorf("goroutine %d: peekBeadsProvider = %q", i, p)
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 10 {
				body := fmt.Sprintf("[beads]\nprovider = %q\n", []string{"bd", "file"}[j%2])
				tmp := filepath.Join(dir, fmt.Sprintf("city.toml.%d", j))
				if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
					t.Error(err)
					return
				}
				if err := os.Rename(tmp, path); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		wg.Wait()
		writeBeadsPeekCityTOML(t, dir, "[beads]\nprovider = \"file\"\n")
		if p := peekBeadsProvider(path); p != "file" {
			t.Fatalf("peekBeadsProvider after the edits = %q, want file", p)
		}
	})
}

// TestScopeUsesProxiedDoltModeDecodesCityTOMLOnce is the supervisor's shape:
// the reconciler asks scopeUsesProxiedDoltMode for every demand target on
// every tick. With city.toml unchanged, those asks decode it once.
func TestScopeUsesProxiedDoltModeDecodesCityTOMLOnce(t *testing.T) {
	t.Setenv("GC_BEADS_BACKEND", "")
	cityPath := t.TempDir()
	path := writeBeadsPeekCityTOML(t, cityPath, "[workspace]\nname = \"demo\"\n\n[beads]\nprovider = \"bd\"\nbackend = \"doltlite\"\n")
	agePeekedCityTOML(t, path, time.Minute)
	const ticks = 200
	got := countPeekDecodes(func() {
		for range ticks {
			if scopeUsesProxiedDoltMode(cityPath, cityPath) {
				t.Fatal("scopeUsesProxiedDoltMode = true for a doltlite city")
			}
		}
	})
	t.Logf("city.toml decodes for %d scopeUsesProxiedDoltMode calls: %d", ticks, got)
	if got != 1 {
		t.Fatalf("city.toml decodes for %d scopeUsesProxiedDoltMode calls = %d, want 1", ticks, got)
	}
}

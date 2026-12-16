package main

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/shellquote"
)

func TestPromptDelivery(t *testing.T) {
	const prompt = "do the work"
	quoted := shellquote.Quote(prompt)

	tests := []struct {
		name    string
		promp   string
		isACP   bool
		rp      *config.ResolvedProvider
		nudge   string
		runtime string
		want    promptDeliveryResult
	}{
		{
			name:  "empty prompt delivers nothing",
			promp: "",
			nudge: "wake",
			want:  promptDeliveryResult{Nudge: "wake"},
		},
		{
			name:  "acp prepends to nudge",
			promp: prompt,
			isACP: true,
			nudge: "wake",
			want: promptDeliveryResult{
				Nudge:         prependStartupPromptToNudge(prompt, "wake"),
				Delivered:     true,
				EffectiveMode: "acp",
			},
		},
		{
			name:  "prompt-mode none prepends to nudge",
			promp: prompt,
			rp:    &config.ResolvedProvider{PromptMode: "none"},
			nudge: "",
			want: promptDeliveryResult{
				Nudge:          prependStartupPromptToNudge(prompt, ""),
				Delivered:      true,
				ConfiguredMode: "none",
				EffectiveMode:  "none",
			},
		},
		{
			name:  "default arg mode uses quoted suffix",
			promp: prompt,
			rp:    &config.ResolvedProvider{PromptMode: "arg"},
			nudge: "wake",
			want: promptDeliveryResult{
				PromptSuffix:   quoted,
				Nudge:          "wake",
				Delivered:      true,
				ConfiguredMode: "arg",
				EffectiveMode:  "argv",
				RawBytes:       len(prompt),
				ArgvBytes:      len(quoted),
			},
		},
		{
			name:  "nil provider defaults to quoted suffix",
			promp: prompt,
			rp:    nil,
			want: promptDeliveryResult{
				PromptSuffix:  quoted,
				Delivered:     true,
				EffectiveMode: "argv",
				RawBytes:      len(prompt),
				ArgvBytes:     len(quoted),
			},
		},
		{
			name:  "flag mode with flag sets both suffix and flag",
			promp: prompt,
			rp:    &config.ResolvedProvider{PromptMode: "flag", PromptFlag: "--prompt"},
			want: promptDeliveryResult{
				PromptSuffix:   quoted,
				PromptFlag:     "--prompt",
				Delivered:      true,
				ConfiguredMode: "flag",
				EffectiveMode:  "flag",
				RawBytes:       len(prompt),
				ArgvBytes:      len(quoted),
			},
		},
		{
			name:  "flag mode without flag is not delivered",
			promp: prompt,
			rp:    &config.ResolvedProvider{PromptMode: "flag"},
			want: promptDeliveryResult{
				PromptSuffix:   quoted,
				Delivered:      false,
				ConfiguredMode: "flag",
				EffectiveMode:  "flag",
				RawBytes:       len(prompt),
				ArgvBytes:      len(quoted),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := promptDelivery(tt.promp, tt.isACP, tt.rp, tt.nudge, tt.runtime, hybridRoutingContext{}, nil)
			if err != nil {
				t.Fatalf("promptDelivery() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("promptDelivery() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestPromptDeliveryPackDeclaredRuntime pins ga-s5y62b.3: a pack-declared
// (exec-backed RPP) runtime has no argv slot for PromptSuffix/PromptFlag (its
// start wire carries only Nudge), so a normal-sized prompt must be delivered
// through the nudge no matter which prompt mode the agent resolved to. Before
// the fix, config.ResolveProvider's unconditional PromptMode="arg" default
// sent the prompt down the argv branch and the runtime silently dropped it.
func TestPromptDeliveryPackDeclaredRuntime(t *testing.T) {
	const prompt = "do the work"
	packRuntimes := map[string]config.DiscoveredRuntime{
		"acme-runtime": {Name: "acme-runtime"},
	}

	modes := []struct {
		name string
		rp   *config.ResolvedProvider
	}{
		{"nil provider", nil},
		{"empty prompt mode", &config.ResolvedProvider{}},
		{"arg prompt mode", &config.ResolvedProvider{PromptMode: "arg"}},
		{"flag prompt mode with flag", &config.ResolvedProvider{PromptMode: "flag", PromptFlag: "--prompt"}},
		{"flag prompt mode without flag", &config.ResolvedProvider{PromptMode: "flag"}},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			got, err := promptDelivery(prompt, false, m.rp, "wake", "acme-runtime", hybridRoutingContext{}, packRuntimes)
			if err != nil {
				t.Fatalf("promptDelivery() unexpected error: %v", err)
			}
			if got.PromptSuffix != "" || got.PromptFlag != "" {
				t.Errorf("promptDelivery() PromptSuffix=%q PromptFlag=%q, want both empty: an RPP runtime cannot receive argv prompt bytes", got.PromptSuffix, got.PromptFlag)
			}
			if !got.Delivered {
				t.Errorf("promptDelivery() Delivered = false, want true: the prompt must ride the nudge")
			}
			if want := prependStartupPromptToNudge(prompt, "wake"); got.Nudge != want {
				t.Errorf("promptDelivery() Nudge = %q, want %q", got.Nudge, want)
			}
			if got.OversizedFallback {
				t.Errorf("promptDelivery() OversizedFallback = true, want false: the prompt is under the size threshold")
			}
			if got.EffectiveMode != "nudge" {
				t.Errorf("promptDelivery() EffectiveMode = %q, want %q", got.EffectiveMode, "nudge")
			}
		})
	}

	t.Run("opted-in nudge-fallback runtime also nudges a normal prompt", func(t *testing.T) {
		optedIn := map[string]config.DiscoveredRuntime{
			"acme-runtime": {Name: "acme-runtime", PromptDelivery: "nudge-fallback"},
		}
		got, err := promptDelivery(prompt, false, &config.ResolvedProvider{PromptMode: "arg"}, "wake", "acme-runtime", hybridRoutingContext{}, optedIn)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		if got.PromptSuffix != "" || !got.Delivered || got.Nudge != prependStartupPromptToNudge(prompt, "wake") {
			t.Errorf("promptDelivery() = %+v, want nudge delivery with no PromptSuffix", promptDeliveryResultLens(got))
		}
	})

	t.Run("builtin runtime name absent from packRuntimes keeps argv delivery", func(t *testing.T) {
		got, err := promptDelivery(prompt, false, &config.ResolvedProvider{PromptMode: "arg"}, "wake", "tmux", hybridRoutingContext{}, packRuntimes)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		if got.PromptSuffix != shellquote.Quote(prompt) || got.EffectiveMode != "argv" {
			t.Errorf("promptDelivery() = %+v, want unchanged argv delivery for builtin tmux", promptDeliveryResultLens(got))
		}
	})

	t.Run("oversized prompt on non-opted-in pack runtime still hard-fails", func(t *testing.T) {
		big := repeatToBytes("a", maxPromptSuffixRawBytes)
		_, err := promptDelivery(big, false, &config.ResolvedProvider{PromptMode: "arg"}, "wake", "acme-runtime", hybridRoutingContext{}, packRuntimes)
		if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
			t.Errorf("promptDelivery() error = %v, want errors.Is(err, errOversizedPromptUnsupportedRuntime)", err)
		}
	})

	t.Run("hybrid with pack remote routes small prompt per session", func(t *testing.T) {
		t.Run("remote-matched session nudges instead of dropping PromptSuffix", func(t *testing.T) {
			for _, m := range modes {
				t.Run(m.name, func(t *testing.T) {
					got, err := promptDelivery(prompt, false, m.rp, "wake", "hybrid", hybridRoutingContext{
						SessionName:    "city--remote-worker-1",
						RemoteProvider: "acme-runtime",
						RemoteMatch:    "--remote-",
					}, packRuntimes)
					if err != nil {
						t.Fatalf("promptDelivery(hybrid+pack remote) unexpected error: %v", err)
					}
					if got.PromptSuffix != "" || got.PromptFlag != "" {
						t.Errorf("hybrid+pack remote carried argv bytes: PromptSuffix=%q PromptFlag=%q", got.PromptSuffix, got.PromptFlag)
					}
					if !got.Delivered || got.OversizedFallback || got.EffectiveMode != "nudge" {
						t.Errorf("hybrid+pack remote = %+v, want Delivered=true OversizedFallback=false EffectiveMode=nudge", promptDeliveryResultLens(got))
					}
					if want := prependStartupPromptToNudge(prompt, "wake"); got.Nudge != want {
						t.Errorf("hybrid+pack remote Nudge = %q, want %q", got.Nudge, want)
					}
				})
			}
		})

		t.Run("local-unmatched session keeps argv delivery on tmux", func(t *testing.T) {
			got, err := promptDelivery(prompt, false, &config.ResolvedProvider{PromptMode: "arg"}, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--local-worker-1",
				RemoteProvider: "acme-runtime",
				RemoteMatch:    "--remote-",
			}, packRuntimes)
			if err != nil {
				t.Fatalf("promptDelivery(hybrid+pack local) unexpected error: %v", err)
			}
			if got.PromptSuffix != shellquote.Quote(prompt) || got.Nudge != "wake" || !got.Delivered || got.EffectiveMode != "argv" {
				t.Errorf("hybrid+pack local = %+v, want argv delivery on local tmux", promptDeliveryResultLens(got))
			}
		})

		t.Run("empty remote_match routes every session to local tmux", func(t *testing.T) {
			got, err := promptDelivery(prompt, false, &config.ResolvedProvider{PromptMode: "arg"}, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--remote-worker-1",
				RemoteProvider: "acme-runtime",
			}, packRuntimes)
			if err != nil {
				t.Fatalf("promptDelivery(hybrid empty match) unexpected error: %v", err)
			}
			if got.PromptSuffix != shellquote.Quote(prompt) || got.EffectiveMode != "argv" {
				t.Errorf("hybrid empty match = %+v, want local tmux argv delivery", promptDeliveryResultLens(got))
			}
		})
	})
}

// --- Oversized-prompt argv-safety guard (gastownhall/gascity ga-q8wgom.1.1) ---
//
// promptDelivery must never place a prompt into an OS exec() argv when that
// argv would risk MAX_ARG_STRLEN/E2BIG. The guard triggers when EITHER the
// raw prompt bytes reach maxPromptSuffixRawBytes OR the shellquote.Quote-encoded
// bytes reach maxPromptSuffixQuotedBytes (quoting can inflate size well past the
// raw length). Only arg/flag delivery (the `default:` branch, which is the only
// branch that ever populates PromptSuffix) is affected: ACP and prompt_mode=none
// already route through the nudge unconditionally and must stay untouched
// regardless of prompt size.

// repeatToBytes returns a string built by repeating unit until it reaches
// exactly n bytes, so callers can construct precise byte-length fixtures
// without hand-counting.
func repeatToBytes(unit string, n int) string {
	if len(unit) == 0 || n <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(n)
	for b.Len() < n {
		remaining := n - b.Len()
		if remaining >= len(unit) {
			b.WriteString(unit)
		} else {
			b.WriteString(unit[:remaining])
		}
	}
	return b.String()
}

func TestPromptDeliveryOversized(t *testing.T) {
	arg := &config.ResolvedProvider{PromptMode: "arg"}

	t.Run("K8s none mode routes the prompt through nudge", func(t *testing.T) {
		prompt := "K8s none-mode startup prompt"
		got, err := promptDelivery(prompt, false, &config.ResolvedProvider{PromptMode: "none"}, "wake", "k8s", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for K8s none mode: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Fatalf("K8s none mode carried argv prompt: suffix len=%d flag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.Delivered || got.Nudge != prependStartupPromptToNudge(prompt, "wake") {
			t.Fatalf("K8s none mode = %+v, want startup prompt delivered through nudge", promptDeliveryResultLens(got))
		}
	})

	t.Run("just under both thresholds preserves existing argv behavior", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes-1)
		quoted := shellquote.Quote(prompt)
		if len(quoted) >= maxPromptSuffixQuotedBytes {
			t.Fatalf("fixture invalid: quoted len %d already at/above quoted threshold %d", len(quoted), maxPromptSuffixQuotedBytes)
		}
		got, err := promptDelivery(prompt, false, arg, "wake", "tmux", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		want := promptDeliveryResult{
			PromptSuffix:   quoted,
			Nudge:          "wake",
			Delivered:      true,
			ConfiguredMode: "arg",
			EffectiveMode:  "argv",
			RawBytes:       len(prompt),
			ArgvBytes:      len(quoted),
		}
		if got != want {
			t.Errorf("promptDelivery() = %+v, want %+v", got, want)
		}
	})

	t.Run("raw bytes at threshold triggers guard even though quoted alone would not", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		if len(prompt) < maxPromptSuffixRawBytes {
			t.Fatalf("fixture invalid: raw len %d below raw threshold %d", len(prompt), maxPromptSuffixRawBytes)
		}
		got, err := promptDelivery(prompt, false, arg, "wake", "tmux", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Errorf("promptDelivery() must not place an oversized prompt in argv, got PromptSuffix len=%d PromptFlag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.Delivered || !got.OversizedFallback {
			t.Errorf("promptDelivery() = %+v, want Delivered=true OversizedFallback=true", got)
		}
		wantNudge := prependStartupPromptToNudge(prompt, "wake")
		if got.Nudge != wantNudge {
			t.Errorf("promptDelivery().Nudge = (len %d), want prepended nudge (len %d)", len(got.Nudge), len(wantNudge))
		}
	})

	t.Run("quoted bytes at threshold triggers guard even though raw alone would not", func(t *testing.T) {
		// Every embedded single-quote inflates 1 raw byte into 4 quoted bytes
		// ('\''), so a prompt of single-quote characters crosses the quoted
		// threshold at roughly a quarter of the byte count needed to cross the
		// raw threshold directly.
		prompt := repeatToBytes("'", maxPromptSuffixRawBytes/2)
		quoted := shellquote.Quote(prompt)
		if len(prompt) >= maxPromptSuffixRawBytes {
			t.Fatalf("fixture invalid: raw len %d already at/above raw threshold %d", len(prompt), maxPromptSuffixRawBytes)
		}
		if len(quoted) < maxPromptSuffixQuotedBytes {
			t.Fatalf("fixture invalid: quoted len %d below quoted threshold %d", len(quoted), maxPromptSuffixQuotedBytes)
		}
		got, err := promptDelivery(prompt, false, arg, "wake", "tmux", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Errorf("promptDelivery() must not place an oversized (quoted) prompt in argv, got PromptSuffix len=%d PromptFlag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.Delivered || !got.OversizedFallback {
			t.Errorf("promptDelivery() = %+v, want Delivered=true OversizedFallback=true", got)
		}
	})

	t.Run("multi-byte UTF-8 is counted in bytes, not runes", func(t *testing.T) {
		// U+1F389 PARTY POPPER is 4 bytes in UTF-8. 25001 repeats is only
		// 25001 runes but 100004 bytes -- over the raw byte threshold. A
		// rune-counting implementation would wrongly treat this as small.
		prompt := strings.Repeat("\U0001F389", 25001)
		if len(prompt) < maxPromptSuffixRawBytes {
			t.Fatalf("fixture invalid: expected >= %d raw bytes from UTF-8 repeats, got %d", maxPromptSuffixRawBytes, len(prompt))
		}
		got, err := promptDelivery(prompt, false, arg, "wake", "tmux", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		if got.PromptSuffix != "" {
			t.Errorf("promptDelivery() must treat a 100KB+ UTF-8 prompt as oversized by byte length, got PromptSuffix len=%d", len(got.PromptSuffix))
		}
		if !got.OversizedFallback {
			t.Errorf("promptDelivery() OversizedFallback = false, want true for a byte-oversized UTF-8 prompt")
		}
	})

	t.Run("flag mode is also guarded", func(t *testing.T) {
		flag := &config.ResolvedProvider{PromptMode: "flag", PromptFlag: "--prompt"}
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		got, err := promptDelivery(prompt, false, flag, "wake", "tmux", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Errorf("promptDelivery() must not place an oversized flag-mode prompt in argv, got PromptSuffix len=%d PromptFlag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.OversizedFallback {
			t.Errorf("promptDelivery() OversizedFallback = false, want true for oversized flag mode")
		}
	})

	t.Run("ACP is unaffected by size", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes*2)
		got, err := promptDelivery(prompt, true, arg, "wake", "subprocess", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for ACP: %v", err)
		}
		want := promptDeliveryResult{
			Nudge:          prependStartupPromptToNudge(prompt, "wake"),
			Delivered:      true,
			ConfiguredMode: "arg",
			EffectiveMode:  "acp",
		}
		if got != want {
			t.Errorf("promptDelivery() ACP oversized = %+v, want %+v (byte lengths only)", promptDeliveryResultLens(got), promptDeliveryResultLens(want))
		}
		if got.OversizedFallback {
			t.Errorf("promptDelivery() OversizedFallback = true for ACP, want false: ACP was never argv-bound so this isn't a size-triggered fallback")
		}
	})

	t.Run("prompt_mode none is unaffected by size", func(t *testing.T) {
		none := &config.ResolvedProvider{PromptMode: "none"}
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes*2)
		got, err := promptDelivery(prompt, false, none, "wake", "subprocess", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for prompt_mode=none: %v", err)
		}
		if got.OversizedFallback {
			t.Errorf("promptDelivery() OversizedFallback = true for prompt_mode=none, want false")
		}
		if !got.Delivered {
			t.Errorf("promptDelivery() Delivered = false for prompt_mode=none oversized, want true")
		}
	})

	t.Run("argv-safe runtime (t3bridge) is unaffected by size", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes*2)
		quoted := shellquote.Quote(prompt)
		got, err := promptDelivery(prompt, false, arg, "wake", "t3bridge", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for t3bridge: %v", err)
		}
		want := promptDeliveryResult{
			PromptSuffix:   quoted,
			Nudge:          "wake",
			Delivered:      true,
			ConfiguredMode: "arg",
			EffectiveMode:  "argv",
			RawBytes:       len(prompt),
			ArgvBytes:      len(quoted),
		}
		if got != want {
			t.Errorf("promptDelivery() t3bridge oversized: PromptSuffix len=%d Delivered=%v OversizedFallback=%v, want PromptSuffix len=%d Delivered=true OversizedFallback=false",
				len(got.PromptSuffix), got.Delivered, got.OversizedFallback, len(want.PromptSuffix))
		}
	})

	t.Run("nudge-fallback runtime (tmux) routes through nudge with no argv bytes", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		got, err := promptDelivery(prompt, false, arg, "wake", "tmux", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for tmux: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Errorf("promptDelivery() tmux oversized must carry zero argv bytes, got PromptSuffix len=%d PromptFlag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.Delivered || !got.OversizedFallback {
			t.Errorf("promptDelivery() tmux oversized = %+v, want Delivered=true OversizedFallback=true", got)
		}
	})

	t.Run("K8s arg and flag modes route oversized prompts through nudge", func(t *testing.T) {
		prompt := repeatToBytes("k", maxPromptSuffixRawBytes)
		for _, tc := range []struct {
			name string
			rp   *config.ResolvedProvider
		}{
			{name: "arg", rp: &config.ResolvedProvider{PromptMode: "arg"}},
			{name: "flag", rp: &config.ResolvedProvider{PromptMode: "flag", PromptFlag: "--prompt"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := promptDelivery(prompt, false, tc.rp, "wake", "k8s", hybridRoutingContext{}, nil)
				if err != nil {
					t.Fatalf("promptDelivery() unexpected error for K8s %s mode: %v", tc.name, err)
				}
				if got.PromptSuffix != "" || got.PromptFlag != "" {
					t.Fatalf("K8s %s fallback carried argv prompt: suffix len=%d flag=%q", tc.name, len(got.PromptSuffix), got.PromptFlag)
				}
				if !got.Delivered || !got.OversizedFallback || got.Nudge != prependStartupPromptToNudge(prompt, "wake") {
					t.Fatalf("K8s %s fallback = %+v, want delivered nudge fallback", tc.name, promptDeliveryResultLens(got))
				}
			})
		}
	})

	t.Run("empty runtime name (stock default) routes through nudge, not hard-fail", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		got, err := promptDelivery(prompt, false, arg, "wake", "", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for the stock default (empty) runtime name: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Errorf("promptDelivery() default-runtime oversized must carry zero argv bytes, got PromptSuffix len=%d PromptFlag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.Delivered || !got.OversizedFallback {
			t.Errorf("promptDelivery() default-runtime oversized = %+v, want Delivered=true OversizedFallback=true", promptDeliveryResultLens(got))
		}
	})

	t.Run("legacy t3bridge exec spelling stays argv-safe", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		quoted := shellquote.Quote(prompt)
		got, err := promptDelivery(prompt, false, arg, "wake", "exec:/usr/lib/gc/gc-session-t3", hybridRoutingContext{}, nil)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for the legacy t3bridge exec spelling: %v", err)
		}
		if got.PromptSuffix != quoted {
			t.Errorf("promptDelivery() legacy t3bridge exec spelling PromptSuffix len=%d, want len=%d", len(got.PromptSuffix), len(quoted))
		}
		if got.OversizedFallback {
			t.Errorf("promptDelivery() OversizedFallback = true for the legacy t3bridge exec spelling, want false: it is the same argv-safe native runtime as %q", "t3bridge")
		}
	})

	t.Run("pack-declared nudge-fallback runtime routes through nudge with no argv bytes", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		packRuntimes := map[string]config.DiscoveredRuntime{
			"acme-runtime": {Name: "acme-runtime", PromptDelivery: "nudge-fallback"},
		}
		got, err := promptDelivery(prompt, false, arg, "wake", "acme-runtime", hybridRoutingContext{}, packRuntimes)
		if err != nil {
			t.Fatalf("promptDelivery() unexpected error for a pack-declared nudge-fallback runtime: %v", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" {
			t.Errorf("promptDelivery() pack-declared nudge-fallback oversized must carry zero argv bytes, got PromptSuffix len=%d PromptFlag=%q", len(got.PromptSuffix), got.PromptFlag)
		}
		if !got.Delivered || !got.OversizedFallback {
			t.Errorf("promptDelivery() pack-declared nudge-fallback oversized = %+v, want Delivered=true OversizedFallback=true", promptDeliveryResultLens(got))
		}
	})

	t.Run("pack-declared runtime without prompt_delivery still hard-fails", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		packRuntimes := map[string]config.DiscoveredRuntime{
			"acme-runtime": {Name: "acme-runtime"},
		}
		_, err := promptDelivery(prompt, false, arg, "wake", "acme-runtime", hybridRoutingContext{}, packRuntimes)
		if err == nil {
			t.Fatalf("promptDelivery() error = nil, want a hard-fail error for a pack runtime with no prompt_delivery declared")
		}
		if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
			t.Errorf("promptDelivery() error = %v, want errors.Is(err, errOversizedPromptUnsupportedRuntime)", err)
		}
	})

	t.Run("hybrid oversized follows remote leg", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)

		t.Run("session-agnostic default k8s keeps nudge-fallback", func(t *testing.T) {
			got, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{}, nil)
			if err != nil {
				t.Fatalf("promptDelivery(hybrid default) unexpected error: %v", err)
			}
			if got.PromptSuffix != "" || got.PromptFlag != "" {
				t.Errorf("hybrid default oversized carried argv bytes: suffix len=%d flag=%q", len(got.PromptSuffix), got.PromptFlag)
			}
			if !got.Delivered || !got.OversizedFallback || got.Nudge != prependStartupPromptToNudge(prompt, "wake") {
				t.Errorf("hybrid default oversized = %+v, want delivered nudge fallback", promptDeliveryResultLens(got))
			}
		})

		t.Run("session-agnostic ssh remote hard-fails", func(t *testing.T) {
			got, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{RemoteProvider: "ssh:worker-host"}, nil)
			if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
				t.Fatalf("promptDelivery(hybrid+ssh) error = %v, want errors.Is(errOversizedPromptUnsupportedRuntime)", err)
			}
			if got.PromptSuffix != "" || got.PromptFlag != "" || got.Delivered {
				t.Errorf("hybrid+ssh hard-fail must leave PromptSuffix/PromptFlag/Delivered empty, got %+v", promptDeliveryResultLens(got))
			}
		})

		t.Run("session-agnostic pack remote without prompt_delivery hard-fails", func(t *testing.T) {
			packRuntimes := map[string]config.DiscoveredRuntime{
				"remotepack": {Name: "remotepack"},
			}
			_, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{RemoteProvider: "remotepack"}, packRuntimes)
			if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
				t.Fatalf("promptDelivery(hybrid+unopted pack) error = %v, want errors.Is(errOversizedPromptUnsupportedRuntime)", err)
			}
		})

		t.Run("session-agnostic pack remote with nudge-fallback routes through nudge", func(t *testing.T) {
			packRuntimes := map[string]config.DiscoveredRuntime{
				"remotepack": {Name: "remotepack", PromptDelivery: config.PromptDeliveryNudgeFallback},
			}
			got, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{RemoteProvider: "remotepack"}, packRuntimes)
			if err != nil {
				t.Fatalf("promptDelivery(hybrid+opted-in pack) unexpected error: %v", err)
			}
			if got.PromptSuffix != "" || !got.Delivered || !got.OversizedFallback {
				t.Errorf("hybrid+opted-in pack oversized = %+v, want delivered nudge fallback", promptDeliveryResultLens(got))
			}
		})

		t.Run("per-session ssh remote hard-fails remote match and falls back locally", func(t *testing.T) {
			_, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--remote-worker-1",
				RemoteProvider: "ssh:worker-host",
				RemoteMatch:    "--remote-",
			}, nil)
			if !errors.Is(err, errOversizedPromptUnsupportedRuntime) || !strings.Contains(err.Error(), "ssh:worker-host") {
				t.Fatalf("remote-matched hybrid+ssh error = %v, want hard-fail naming ssh:worker-host", err)
			}
			got, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--local-worker-1",
				RemoteProvider: "ssh:worker-host",
				RemoteMatch:    "--remote-",
			}, nil)
			if err != nil {
				t.Fatalf("local-unmatched hybrid+ssh unexpected error: %v", err)
			}
			if got.PromptSuffix != "" || !got.Delivered || !got.OversizedFallback {
				t.Errorf("local-unmatched hybrid+ssh = %+v, want tmux nudge fallback", promptDeliveryResultLens(got))
			}
		})

		t.Run("per-session unopted pack remote hard-fails remote match and falls back locally", func(t *testing.T) {
			packRuntimes := map[string]config.DiscoveredRuntime{
				"remotepack": {Name: "remotepack"},
			}
			_, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--remote-worker-1",
				RemoteProvider: "remotepack",
				RemoteMatch:    "--remote-",
			}, packRuntimes)
			if !errors.Is(err, errOversizedPromptUnsupportedRuntime) || !strings.Contains(err.Error(), "remotepack") {
				t.Fatalf("remote-matched hybrid+unopted pack error = %v, want hard-fail naming remotepack", err)
			}
			got, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--local-worker-1",
				RemoteProvider: "remotepack",
				RemoteMatch:    "--remote-",
			}, packRuntimes)
			if err != nil {
				t.Fatalf("local-unmatched hybrid+unopted pack unexpected error: %v", err)
			}
			if got.PromptSuffix != "" || !got.Delivered || !got.OversizedFallback {
				t.Errorf("local-unmatched hybrid+unopted pack = %+v, want tmux nudge fallback", promptDeliveryResultLens(got))
			}
		})

		t.Run("per-session t3bridge remote stays argv-safe while local falls back", func(t *testing.T) {
			remoteGot, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--t3-worker-1",
				RemoteProvider: "t3bridge",
				RemoteMatch:    "--t3-",
			}, nil)
			if err != nil {
				t.Fatalf("remote-matched hybrid+t3bridge unexpected error: %v", err)
			}
			if remoteGot.PromptSuffix != shellquote.Quote(prompt) || remoteGot.OversizedFallback {
				t.Errorf("remote-matched hybrid+t3bridge = %+v, want argv-safe delivery", promptDeliveryResultLens(remoteGot))
			}
			localGot, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--local-worker-1",
				RemoteProvider: "t3bridge",
				RemoteMatch:    "--t3-",
			}, nil)
			if err != nil {
				t.Fatalf("local-unmatched hybrid+t3bridge unexpected error: %v", err)
			}
			if localGot.PromptSuffix != "" || !localGot.OversizedFallback {
				t.Errorf("local-unmatched hybrid+t3bridge = %+v, want tmux nudge fallback", promptDeliveryResultLens(localGot))
			}
		})

		t.Run("per-session self-recursion hard-fails", func(t *testing.T) {
			_, err := promptDelivery(prompt, false, arg, "wake", "hybrid", hybridRoutingContext{
				SessionName:    "city--remote-worker-1",
				RemoteProvider: "hybrid",
				RemoteMatch:    "--remote-",
			}, nil)
			if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
				t.Fatalf("remote-matched hybrid+hybrid error = %v, want hard-fail", err)
			}
		})
	})

	t.Run("unsupported runtime (subprocess) hard-fails before Start", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		got, err := promptDelivery(prompt, false, arg, "wake", "subprocess", hybridRoutingContext{}, nil)
		if err == nil {
			t.Fatalf("promptDelivery() error = nil, want a hard-fail error for subprocess with an oversized prompt")
		}
		if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
			t.Errorf("promptDelivery() error = %v, want errors.Is(err, errOversizedPromptUnsupportedRuntime)", err)
		}
		if got.PromptSuffix != "" || got.PromptFlag != "" || got.Delivered {
			t.Errorf("promptDelivery() hard-fail must leave PromptSuffix/PromptFlag/Delivered empty, got %+v", got)
		}
	})

	t.Run("unknown/unclassified runtime name defaults to hard-fail, not silent argv passthrough", func(t *testing.T) {
		prompt := repeatToBytes("a", maxPromptSuffixRawBytes)
		_, err := promptDelivery(prompt, false, arg, "wake", "some-future-custom-runtime", hybridRoutingContext{}, nil)
		if err == nil {
			t.Fatalf("promptDelivery() error = nil, want a hard-fail error for an unclassified runtime with an oversized prompt")
		}
		if !errors.Is(err, errOversizedPromptUnsupportedRuntime) {
			t.Errorf("promptDelivery() error = %v, want errors.Is(err, errOversizedPromptUnsupportedRuntime)", err)
		}
	})

	t.Run("hard-fail error is actionable but never contains prompt content", func(t *testing.T) {
		const marker = "TESTMARKERMUSTNOTLEAK"
		prompt := marker + repeatToBytes("a", maxPromptSuffixRawBytes)
		quoted := shellquote.Quote(prompt)
		_, err := promptDelivery(prompt, false, arg, "wake", "subprocess", hybridRoutingContext{}, nil)
		if err == nil {
			t.Fatalf("promptDelivery() error = nil, want hard-fail error")
		}
		msg := err.Error()
		if strings.Contains(msg, marker) {
			t.Errorf("promptDelivery() error leaks prompt content: %q", msg)
		}
		for _, want := range []string{"subprocess", "100000", "128000"} {
			if !strings.Contains(msg, want) {
				t.Errorf("promptDelivery() error %q missing expected actionable detail %q", msg, want)
			}
		}
		_ = quoted // byte counts, not content, belong in the message
	})
}

func TestPromptDeliverySupportFor(t *testing.T) {
	tests := []struct {
		name         string
		runtime      string
		hybridRemote string
		runtimes     map[string]config.DiscoveredRuntime
		want         promptDeliverySupport
	}{
		{name: "tmux", runtime: "tmux", want: promptDeliverySupportNudgeFallback},
		{name: "t3bridge", runtime: "t3bridge", want: promptDeliverySupportArgvSafe},
		{name: "legacy t3bridge exec", runtime: "exec:/usr/lib/gc/gc-session-t3", want: promptDeliverySupportArgvSafe},
		{name: "subprocess", runtime: "subprocess", want: promptDeliverySupportUnsupported},
		{name: "empty default", runtime: "", want: promptDeliverySupportNudgeFallback},
		{name: "trimmed tmux", runtime: " tmux", want: promptDeliverySupportNudgeFallback},
		{name: "herdr", runtime: "herdr", want: promptDeliverySupportNudgeFallback},
		{name: "k8s", runtime: "k8s", want: promptDeliverySupportNudgeFallback},
		{name: "exec script", runtime: "exec:./run.sh", want: promptDeliverySupportUnsupported},
		{name: "ssh", runtime: "ssh:host", want: promptDeliverySupportUnsupported},
		{name: "hybrid default (k8s)", runtime: "hybrid", want: promptDeliverySupportNudgeFallback},
		{name: "hybrid explicit k8s", runtime: "hybrid", hybridRemote: "k8s", want: promptDeliverySupportNudgeFallback},
		{name: "hybrid herdr", runtime: "hybrid", hybridRemote: "herdr", want: promptDeliverySupportNudgeFallback},
		{name: "hybrid t3bridge stays nudge-fallback", runtime: "hybrid", hybridRemote: "t3bridge", want: promptDeliverySupportNudgeFallback},
		{name: "hybrid legacy t3bridge stays nudge-fallback", runtime: "hybrid", hybridRemote: "exec:/usr/lib/gc/gc-session-t3", want: promptDeliverySupportNudgeFallback},
		{name: "hybrid ssh", runtime: "hybrid", hybridRemote: "ssh:worker-host", want: promptDeliverySupportUnsupported},
		{name: "hybrid exec script", runtime: "hybrid", hybridRemote: "exec:./run.sh", want: promptDeliverySupportUnsupported},
		{name: "hybrid self-recursion", runtime: "hybrid", hybridRemote: "hybrid", want: promptDeliverySupportUnsupported},
		{
			name:         "hybrid pack nudge-fallback",
			runtime:      "hybrid",
			hybridRemote: "acme-runtime",
			runtimes:     map[string]config.DiscoveredRuntime{"acme-runtime": {Name: "acme-runtime", PromptDelivery: "nudge-fallback"}},
			want:         promptDeliverySupportNudgeFallback,
		},
		{
			name:         "hybrid pack unset",
			runtime:      "hybrid",
			hybridRemote: "acme-runtime",
			runtimes:     map[string]config.DiscoveredRuntime{"acme-runtime": {Name: "acme-runtime"}},
			want:         promptDeliverySupportUnsupported,
		},
		{name: "auto", runtime: "auto", want: promptDeliverySupportUnsupported},
		{name: "unknown", runtime: "totally-unknown-custom-runtime", want: promptDeliverySupportUnsupported},
		{
			name:     "pack nudge-fallback",
			runtime:  "acme-runtime",
			runtimes: map[string]config.DiscoveredRuntime{"acme-runtime": {Name: "acme-runtime", PromptDelivery: "nudge-fallback"}},
			want:     promptDeliverySupportNudgeFallback,
		},
		{
			name:     "trimmed pack nudge-fallback",
			runtime:  " acme-runtime",
			runtimes: map[string]config.DiscoveredRuntime{"acme-runtime": {Name: "acme-runtime", PromptDelivery: "nudge-fallback"}},
			want:     promptDeliverySupportNudgeFallback,
		},
		{
			name:     "pack unset",
			runtime:  "acme-runtime-unset",
			runtimes: map[string]config.DiscoveredRuntime{"acme-runtime-unset": {Name: "acme-runtime-unset"}},
			want:     promptDeliverySupportUnsupported,
		},
		{
			name:     "pack missing",
			runtime:  "acme-runtime-missing",
			runtimes: map[string]config.DiscoveredRuntime{"other-runtime": {Name: "other-runtime", PromptDelivery: "nudge-fallback"}},
			want:     promptDeliverySupportUnsupported,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := promptDeliverySupportFor(tt.runtime, tt.hybridRemote, tt.runtimes); got != tt.want {
				t.Errorf("promptDeliverySupportFor(%q, %q) = %v, want %v", tt.runtime, tt.hybridRemote, got, tt.want)
			}
		})
	}
	// The zero value must be the safe (hard-fail) classification: a future
	// bug that leaves this unset must fail loud, never silently allow an
	// oversized prompt into argv.
	var zero promptDeliverySupport
	if zero != promptDeliverySupportUnsupported {
		t.Errorf("promptDeliverySupport zero value = %v, want promptDeliverySupportUnsupported (fail-safe default)", zero)
	}
}

// promptDeliveryResultLens renders a promptDeliveryResult with its string
// fields replaced by byte lengths, for diagnostics that must not print
// prompt content (which can be 100KB+) into test failure output.
func promptDeliveryResultLens(r promptDeliveryResult) string {
	return strings.Join([]string{
		"PromptSuffixLen=" + strconv.Itoa(len(r.PromptSuffix)),
		"PromptFlag=" + r.PromptFlag,
		"NudgeLen=" + strconv.Itoa(len(r.Nudge)),
		"Delivered=" + strconv.FormatBool(r.Delivered),
		"OversizedFallback=" + strconv.FormatBool(r.OversizedFallback),
	}, " ")
}

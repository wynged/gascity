//go:build unix

package workerbearer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gastownhall/gascity/internal/connect"
)

func TestKeyPathIsUnderTheCityRuntimeDir(t *testing.T) {
	if got, want := KeyPath("/city"), filepath.Join("/city", ".gc", "connect", "key"); got != want {
		t.Fatalf("KeyPath = %q, want %q", got, want)
	}
}

func TestMintCreatesTheKeyAndVerifyAcceptsItsBearer(t *testing.T) {
	city := t.TempDir()
	bearer, err := Mint(city, "alpha", "gs-1", 4)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	info, err := os.Stat(KeyPath(city))
	if err != nil {
		t.Fatalf("key not created: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", perm)
	}
	id, gen, err := Verify(city, "alpha", bearer)
	if err != nil || id != "gs-1" || gen != 4 {
		t.Fatalf("Verify = %q, %d, %v; want gs-1, 4, nil", id, gen, err)
	}
	again, err := Mint(city, "alpha", "gs-1", 4)
	if err != nil || again != bearer {
		t.Fatalf("second Mint = %q, %v; want the same bearer under the existing key", again, err)
	}
}

func TestVerifyRejectsForgedOrForeignBearers(t *testing.T) {
	city := t.TempDir()
	bearer, err := Mint(city, "alpha", "gs-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	otherCity := t.TempDir()
	foreign, err := Mint(otherCity, "alpha", "gs-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	// The same id and generation under another key, a bearer for another
	// city name, an edited generation, and junk.
	bumped := strings.Replace(bearer, ".4.", ".5.", 1)
	for name, tok := range map[string]string{
		"foreign key":      foreign,
		"edited gen":       bumped,
		"junk":             "Bearer nonsense",
		"empty":            "",
		"sentinel prefix":  connect.SentinelPrefix + strings.TrimPrefix(bearer, connect.BearerPrefix),
		"truncated mac":    bearer[:len(bearer)-1],
		"other city's mac": mustMint(t, city, "beta", "gs-1", 4),
	} {
		if _, _, err := Verify(city, "alpha", tok); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: Verify error = %v, want ErrUnauthorized", name, err)
		}
	}
}

func TestVerifyWithoutAKeyIsUnauthorized(t *testing.T) {
	city := t.TempDir()
	minted := mustMint(t, t.TempDir(), "alpha", "gs-1", 1)
	if _, _, err := Verify(city, "alpha", minted); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Verify with no key = %v, want ErrUnauthorized", err)
	}
	if _, err := os.Stat(KeyPath(city)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Verify created a key (stat err %v); only Mint creates one", err)
	}
}

func TestVerifyRefusesAnExposedKeyAsAnError(t *testing.T) {
	city := t.TempDir()
	bearer := mustMint(t, city, "alpha", "gs-1", 1)
	if err := os.Chmod(KeyPath(city), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Verify(city, "alpha", bearer)
	if err == nil || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Verify over a 0644 key = %v, want a key error that is not ErrUnauthorized", err)
	}
	if strings.Contains(err.Error(), bearer) {
		t.Fatal("the error carried the bearer")
	}
}

func TestConcurrentMintsShareOneKey(t *testing.T) {
	city := t.TempDir()
	const n = 8
	out := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out[i], errs[i] = Mint(city, "alpha", "gs-1", 2)
		}(i)
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("Mint %d: %v", i, errs[i])
		}
		if out[i] != out[0] {
			t.Fatalf("Mint %d minted under another key", i)
		}
	}
}

func mustMint(t *testing.T, cityPath, cityName, id string, gen int) string {
	t.Helper()
	b, err := Mint(cityPath, cityName, id, gen)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

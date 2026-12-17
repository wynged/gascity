package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/api"
)

// emptyCityResolver resolves no city.
type emptyCityResolver struct{}

func (emptyCityResolver) ListCities() []api.CityInfo { return nil }
func (emptyCityResolver) CityState(string) api.State { return nil }

func TestSupervisorWorkerListenerServesOnlyWorkerRoutes(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	mux := api.NewSupervisorMux(emptyCityResolver{}, nil, false, "test", "", time.Now())
	var stdout, stderr bytes.Buffer
	srv := startSupervisorWorkerListener(mux, addr, &stdout, &stderr)
	if srv == nil {
		t.Fatalf("listener did not start: %s", stderr.String())
	}
	t.Cleanup(func() { _ = srv.Close() })
	if !strings.Contains(stdout.String(), "worker API listening on http://"+addr) {
		t.Fatalf("stdout = %q", stdout.String())
	}
	for _, path := range []string{"/health", "/v0/cities", "/openapi.json"} {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "worker listener serves only") {
			t.Fatalf("GET %s on the worker listener = %d %s, want its 404", path, resp.StatusCode, body)
		}
	}
	// A worker route reaches the API, which knows no such city.
	resp, err := http.Get("http://" + addr + "/v0/city/nowhere/worker/self")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("worker route of an unknown city = %d, want 404", resp.StatusCode)
	}
}

func TestSupervisorWorkerListenerThatCannotBindWarnsAndSkips(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	mux := api.NewSupervisorMux(emptyCityResolver{}, nil, false, "test", "", time.Now())
	var stdout, stderr bytes.Buffer
	if srv := startSupervisorWorkerListener(mux, held.Addr().String(), &stdout, &stderr); srv != nil {
		_ = srv.Close()
		t.Fatal("a listener on a held port started")
	}
	if !strings.Contains(stderr.String(), "WARNING: worker listener") || !strings.Contains(stderr.String(), "worker_port") {
		t.Fatalf("stderr = %q, want the worker listener warning naming worker_port", stderr.String())
	}
}

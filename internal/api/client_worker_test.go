package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/api/genclient"
)

func TestWorkerClientNamesEachFailure(t *testing.T) {
	problem := func(status int, detail string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			title, code := "x", int64(status)
			_ = json.NewEncoder(w).Encode(genclient.ErrorModel{Title: &title, Status: &code, Detail: &detail})
		}
	}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		kind    WorkerErrorKind
		want    string
	}{
		{name: "401", handler: problem(http.StatusUnauthorized, "unauthorized: session gc-1 is closed"), kind: WorkerUnauthorized, want: "rejected this session's bearer"},
		{name: "409", handler: problem(http.StatusConflict, "refused: nope"), kind: WorkerRefused, want: "refused: nope"},
		{name: "404", handler: problem(http.StatusNotFound, "not here"), kind: WorkerNotServed, want: "worker_port"},
		{name: "500", handler: problem(http.StatusInternalServerError, "boom"), kind: WorkerFailed, want: "answered 500: boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := NewWorkerClient(srv.URL, "ctl", "gcb1.gc-1.1.mac").Self(context.Background())
			if !IsWorkerError(err, tc.kind) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Self = %v, want kind %d naming %q", err, tc.kind, tc.want)
			}
			if strings.Contains(err.Error(), "gcb1.gc-1.1.mac") {
				t.Fatal("the error carried the bearer")
			}
		})
	}
	if _, err := NewWorkerClient("http://127.0.0.1:1", "ctl", "").Self(context.Background()); !IsWorkerError(err, WorkerUnauthorized) || !strings.Contains(err.Error(), "GC_WORKER_TOKEN") {
		t.Fatalf("no bearer = %v", err)
	}
	if _, err := NewWorkerClient("http://127.0.0.1:1", "", "tok").Self(context.Background()); err == nil || !strings.Contains(err.Error(), "GC_WORKER_CITY") {
		t.Fatalf("no city = %v", err)
	}
}

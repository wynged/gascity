package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/beads"
)

// metadataListBody mirrors the bead-list response fields these tests inspect.
type metadataListBody struct {
	Items      []beads.Bead `json:"items"`
	Total      int          `json:"total"`
	NextCursor string       `json:"next_cursor"`
}

// getBeadList requests GET /beads with the given raw query and returns the
// status code and, on 200, the decoded body.
func getBeadList(t *testing.T, state *fakeState, rawQuery string) (int, metadataListBody, string) {
	t.Helper()
	h := newTestCityHandler(t, state)
	req := httptest.NewRequest("GET", cityURL(state, "/beads")+"?"+rawQuery, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body metadataListBody
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v (body=%q)", err, rec.Body.String())
		}
	}
	return rec.Code, body, rec.Body.String()
}

func sortedIDs(rows []beads.Bead) []string {
	ids := beadIDsOf(rows)
	slices.Sort(ids)
	return ids
}

func mustCreate(t *testing.T, s beads.Store, b beads.Bead) beads.Bead {
	t.Helper()
	created, err := s.Create(b)
	if err != nil {
		t.Fatalf("Create(%q): %v", b.Title, err)
	}
	return created
}

// TestBeadListMetadataEqualsFilter: metadata=key=value keeps exactly the beads
// whose metadata holds that value, across rigs, and repeated pairs must all hold.
func TestBeadListMetadataEqualsFilter(t *testing.T) {
	state := newFakeState(t)
	rig1 := state.stores["myrig"]
	rig2 := beads.NewMemStore()
	rig2.IDPrefix = "r2"
	state.stores["rig2"] = rig2

	routed1 := mustCreate(t, rig1, beads.Bead{Title: "routed 1", Metadata: map[string]string{"gc.routed_to": "core/worker", "gc.run_target": "core/worker"}})
	routed2 := mustCreate(t, rig2, beads.Bead{Title: "routed 2", Metadata: map[string]string{"gc.routed_to": "core/worker"}})
	mustCreate(t, rig1, beads.Bead{Title: "other route", Metadata: map[string]string{"gc.routed_to": "core/reviewer"}})
	mustCreate(t, rig2, beads.Bead{Title: "unrouted"})

	code, body, raw := getBeadList(t, state, "metadata="+url.QueryEscape("gc.routed_to=core/worker"))
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, raw)
	}
	want := sortedIDs([]beads.Bead{routed1, routed2})
	if got := sortedIDs(body.Items); !slices.Equal(got, want) {
		t.Errorf("items = %v, want %v", got, want)
	}
	if body.Total != 2 {
		t.Errorf("Total = %d, want 2", body.Total)
	}

	q := url.Values{"metadata": {"gc.routed_to=core/worker", "gc.run_target=core/worker"}}
	code, body, raw = getBeadList(t, state, q.Encode())
	if code != http.StatusOK {
		t.Fatalf("two pairs: status = %d, want 200 (body=%s)", code, raw)
	}
	if got := beadIDsOf(body.Items); !slices.Equal(got, []string{routed1.ID}) {
		t.Errorf("two pairs: items = %v, want [%s]", got, routed1.ID)
	}
}

// TestBeadListHasMetadataKeyFilter: has_metadata_key keeps beads carrying the
// key with a non-empty value; an absent key, an empty value and a blank value
// all fail it, as a bare `gc ready --metadata-field key` does.
func TestBeadListHasMetadataKeyFilter(t *testing.T) {
	state := newFakeState(t)
	store := state.stores["myrig"]
	routed := mustCreate(t, store, beads.Bead{Title: "routed", Metadata: map[string]string{"gc.routed_to": "core/worker", "gc.run_target": "x"}})
	other := mustCreate(t, store, beads.Bead{Title: "routed elsewhere", Metadata: map[string]string{"gc.routed_to": "core/reviewer"}})
	mustCreate(t, store, beads.Bead{Title: "empty", Metadata: map[string]string{"gc.routed_to": ""}})
	mustCreate(t, store, beads.Bead{Title: "blank", Metadata: map[string]string{"gc.routed_to": "  "}})
	mustCreate(t, store, beads.Bead{Title: "absent"})

	code, body, raw := getBeadList(t, state, "has_metadata_key=gc.routed_to")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, raw)
	}
	want := sortedIDs([]beads.Bead{routed, other})
	if got := sortedIDs(body.Items); !slices.Equal(got, want) {
		t.Errorf("items = %v, want %v", got, want)
	}
	if body.Total != 2 {
		t.Errorf("Total = %d, want 2", body.Total)
	}

	// Repeated keys must all be present; combined with metadata=, both hold.
	q := url.Values{"has_metadata_key": {"gc.routed_to", "gc.run_target"}}
	if _, body, _ = getBeadList(t, state, q.Encode()); !slices.Equal(beadIDsOf(body.Items), []string{routed.ID}) {
		t.Errorf("two keys: items = %v, want [%s]", beadIDsOf(body.Items), routed.ID)
	}
	q = url.Values{"has_metadata_key": {"gc.routed_to"}, "metadata": {"gc.routed_to=core/reviewer"}}
	if _, body, _ = getBeadList(t, state, q.Encode()); !slices.Equal(beadIDsOf(body.Items), []string{other.ID}) {
		t.Errorf("key and pair: items = %v, want [%s]", beadIDsOf(body.Items), other.ID)
	}
}

// TestBeadListMetadataFilterRejectsMalformed: a malformed filter is a 400, not
// a filter silently dropped into a whole-city list.
func TestBeadListMetadataFilterRejectsMalformed(t *testing.T) {
	state := newFakeState(t)
	mustCreate(t, state.stores["myrig"], beads.Bead{Title: "any", Metadata: map[string]string{"k": "v"}})
	for _, q := range []url.Values{
		{"metadata": {"k"}},
		{"metadata": {"=v"}},
		{"metadata": {"k="}},
		{"metadata": {"k=a", "k=b"}},
		{"has_metadata_key": {""}},
		{"has_metadata_key": {"", "k"}},
		{"metadata": {"", "k=v"}},
		{"has_metadata_key": {"  "}},
	} {
		code, _, raw := getBeadList(t, state, q.Encode())
		if code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (body=%s)", q.Encode(), code, raw)
		}
	}
	// The same pair given twice is one predicate, not a conflict.
	q := url.Values{"metadata": {"k=v", "k=v"}}
	if code, body, raw := getBeadList(t, state, q.Encode()); code != http.StatusOK || len(body.Items) != 1 {
		t.Errorf("repeated pair: status = %d, items = %d, want 200 and 1 (body=%s)", code, len(body.Items), raw)
	}
}

// TestBeadListMetadataFiltersServedFromCache: an open read with either filter
// is answered by a warm CachingStore without a backing List, which is what lets
// demand checks read the supervisor instead of the database.
func TestBeadListMetadataFiltersServedFromCache(t *testing.T) {
	state := newFakeState(t)
	backing := &listCountingStore{Store: beads.NewMemStore()}
	routed := mustCreate(t, backing, beads.Bead{Title: "routed", Metadata: map[string]string{"gc.routed_to": "core/worker"}})
	mustCreate(t, backing, beads.Bead{Title: "unrouted"})
	cache := beads.NewCachingStoreForTest(backing, nil)
	if err := cache.Prime(context.Background()); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	state.stores["myrig"] = cache
	before := backing.listCalls

	for _, q := range []url.Values{
		{"metadata": {"gc.routed_to=core/worker"}},
		{"has_metadata_key": {"gc.routed_to"}},
	} {
		code, body, raw := getBeadList(t, state, q.Encode())
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (body=%s)", q.Encode(), code, raw)
		}
		if got := beadIDsOf(body.Items); !slices.Equal(got, []string{routed.ID}) {
			t.Errorf("%s: items = %v, want [%s]", q.Encode(), got, routed.ID)
		}
	}
	if n := backing.listCalls - before; n != 0 {
		t.Errorf("backing List calls = %d, want 0 (served from the cache)", n)
	}
}

// seedRoutedStore seeds total open beads, every third one routed to the worker.
func seedRoutedStore(total int) (*beads.MemStore, []string) {
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	seed := make([]beads.Bead, 0, total)
	var routed []string
	for i := 0; i < total; i++ {
		b := beads.Bead{
			ID:        fmt.Sprintf("gc-%03d", i),
			Type:      "task",
			Status:    "open",
			Title:     fmt.Sprintf("bead %d", i),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if i%3 == 0 {
			b.Metadata = map[string]string{"gc.routed_to": "core/worker"}
			routed = append(routed, b.ID)
		}
		seed = append(seed, b)
	}
	slices.Sort(routed)
	return beads.NewMemStoreFrom(total, seed, nil), routed
}

// walkBeadList follows next_cursor from the first page to the last and returns
// every served id and the first page's Total.
func walkBeadList(t *testing.T, state *fakeState, q url.Values) ([]string, int) {
	t.Helper()
	var ids []string
	total := -1
	for page := 0; page < 50; page++ {
		code, body, raw := getBeadList(t, state, q.Encode())
		if code != http.StatusOK {
			t.Fatalf("page %d: status = %d, want 200 (body=%s)", page, code, raw)
		}
		if total < 0 {
			total = body.Total
		}
		ids = append(ids, beadIDsOf(body.Items)...)
		if body.NextCursor == "" {
			slices.Sort(ids)
			return ids, total
		}
		q.Set("cursor", body.NextCursor)
	}
	t.Fatalf("cursor walk did not end")
	return nil, 0
}

// TestBeadListAllTrueHasMetadataKeyTakesFullScan: has_metadata_key is applied
// to returned rows, which a store's Count and native LIMIT never see, so an
// all=true read carrying it must not bound the page by Count: Total and the
// cursor walk are the filtered set's.
func TestBeadListAllTrueHasMetadataKeyTakesFullScan(t *testing.T) {
	mem, routed := seedRoutedStore(30)
	store := &countingListStore{Store: mem}
	state := newFakeState(t)
	state.stores["myrig"] = store

	ids, total := walkBeadList(t, state, url.Values{"all": {"true"}, "limit": {"4"}, "has_metadata_key": {"gc.routed_to"}})
	if total != len(routed) {
		t.Errorf("Total = %d, want %d", total, len(routed))
	}
	if !slices.Equal(ids, routed) {
		t.Errorf("walk = %v, want %v", ids, routed)
	}
	if store.countCalled {
		t.Errorf("Count was called; a has_metadata_key read must not be bounded by Count")
	}
}

// TestBeadListAllTrueMetadataEqualsStaysBounded: metadata=key=value is a
// ListQuery selector the Count sees too, so an all=true read keeps the bounded
// path and its Total is the filtered count.
func TestBeadListAllTrueMetadataEqualsStaysBounded(t *testing.T) {
	mem, routed := seedRoutedStore(30)
	store := &countingListStore{Store: mem}
	state := newFakeState(t)
	state.stores["myrig"] = store

	ids, total := walkBeadList(t, state, url.Values{"all": {"true"}, "limit": {"4"}, "metadata": {"gc.routed_to=core/worker"}})
	if total != len(routed) {
		t.Errorf("Total = %d, want %d (the Count must carry the metadata filter)", total, len(routed))
	}
	if !slices.Equal(ids, routed) {
		t.Errorf("walk = %v, want %v", ids, routed)
	}
	if !store.countCalled {
		t.Errorf("Count was not called; bounding did not engage")
	}
}

// TestBeadListStillValidatesBlockingParams: BeadListInput's own Resolve must
// keep the embedded BlockingParam's index and wait checks, which Huma no longer
// finds on its own once the outer type has a resolver.
func TestBeadListStillValidatesBlockingParams(t *testing.T) {
	state := newFakeState(t)
	for _, q := range []string{"index=nope", "wait=-1s", "wait=garbage"} {
		if code, _, raw := getBeadList(t, state, q); code < 400 || code >= 500 {
			t.Errorf("%s: status = %d, want a 4xx refusal (body=%s)", q, code, raw)
		}
	}
}

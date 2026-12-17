package session

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gastownhall/gascity/internal/beads"
)

func TestReadIncarnationReportsTheRowsGenerationAndToken(t *testing.T) {
	store := seedSessionStore(t,
		sessionBeadFixture("s-1", "open", map[string]string{"template": "worker", "generation": "7", "instance_token": "tok-7", "session_name": "s-1-run"}),
		sessionBeadFixture("s-closed", "closed", map[string]string{"generation": "2", "instance_token": "tok-2"}),
		sessionBeadFixture("s-none", "open", map[string]string{}),
		sessionBeadFixture("s-junk", "open", map[string]string{"generation": "07", "instance_token": "  "}),
		sessionBeadFixture("s-signed", "open", map[string]string{"generation": "+4"}),
	)
	front := NewStore(store)

	rec, info, err := front.ReadIncarnation("s-1")
	if err != nil {
		t.Fatalf("ReadIncarnation(s-1): %v", err)
	}
	if rec.ID != "s-1" || rec.Generation != 7 || rec.Closed {
		t.Fatalf("record = %+v, want id s-1, generation 7, open", rec)
	}
	if info.Template != "worker" || info.SessionNameMetadata != "s-1-run" {
		t.Fatalf("info = %+v, want the row's projection", info)
	}
	if !rec.TokenMatches("tok-7") || rec.TokenMatches("tok-8") || rec.TokenMatches("") {
		t.Fatal("TokenMatches must accept only the row's own token")
	}

	closed, _, err := front.ReadIncarnation("s-closed")
	if err != nil || !closed.Closed || closed.Generation != 2 {
		t.Fatalf("closed record = %+v, %v; want closed at generation 2", closed, err)
	}

	none, _, err := front.ReadIncarnation("s-none")
	if err != nil || none.Generation != 0 || none.TokenMatches("") {
		t.Fatalf("row with no incarnation = %+v, %v; want generation 0 and no token match", none, err)
	}
	junk, _, err := front.ReadIncarnation("s-junk")
	if err != nil || junk.Generation != 0 || junk.TokenMatches("") || junk.TokenMatches("  ") {
		t.Fatalf("row with a non-canonical generation and a blank token = %+v, %v; want generation 0 and no token match", junk, err)
	}

	if signed, _, err := front.ReadIncarnation("s-signed"); err != nil || signed.Generation != 0 {
		t.Fatalf("signed generation = %+v, %v; want generation 0", signed, err)
	}

	if _, _, err := front.ReadIncarnation("s-missing"); !errors.Is(err, beads.ErrNotFound) {
		t.Fatalf("missing row error = %v, want beads.ErrNotFound", err)
	}
}

func TestRecordedIncarnationNeverFormatsTheToken(t *testing.T) {
	store := seedSessionStore(t, sessionBeadFixture("s-1", "open", map[string]string{"generation": "3", "instance_token": "secret-token"}))
	rec, _, err := NewStore(store).ReadIncarnation("s-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(verb, rec); strings.Contains(got, "secret-token") {
			t.Fatalf("%s of the record printed the token: %q", verb, got)
		}
	}
}

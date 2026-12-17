package session

import (
	"crypto/subtle"
	"fmt"
	"strconv"
	"strings"
)

// RecordedIncarnation is the incarnation a session row records, as one read
// of the row saw it: its generation and instance token. The token is a
// capability: it is never exposed, only compared (TokenMatches), and the
// record never formats it.
type RecordedIncarnation struct {
	ID string
	// Generation is the row's generation, 0 when it records none or one that
	// is not a canonical positive decimal.
	Generation int64
	// Closed reports that the row is closed.
	Closed bool
	token  string
}

// TokenMatches reports, in constant time, whether token is the row's
// instance token. A row that records no token matches nothing, an empty
// token included.
func (r RecordedIncarnation) TokenMatches(token string) bool {
	token = strings.TrimSpace(token)
	if r.token == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(r.token), []byte(token)) == 1
}

// String shows the row, its generation and whether it is closed, never the
// token.
func (r RecordedIncarnation) String() string {
	return fmt.Sprintf("recorded-incarnation(%s gen=%d closed=%t)", r.ID, r.Generation, r.Closed)
}

// Format prints String under every verb, so no verb reaches the token
// through the struct's fields.
func (r RecordedIncarnation) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// ReadIncarnation reads session id once and returns the incarnation its row
// records together with its Info. It shares Get's validation and error
// contract: a present non-session bead is ErrSessionNotFound and an absent
// id the wrapped store not-found error. A closed row is returned, Closed
// set; deciding what a closed row may do is the caller's.
func (s *Store) ReadIncarnation(id string) (RecordedIncarnation, Info, error) {
	b, err := s.validatedBead(id)
	if err != nil {
		return RecordedIncarnation{}, Info{}, err
	}
	rec := RecordedIncarnation{
		ID:     b.ID,
		Closed: b.Status == "closed",
		token:  strings.TrimSpace(b.Metadata["instance_token"]),
	}
	if gen := strings.TrimSpace(b.Metadata["generation"]); canonicalPositiveDecimal(gen) {
		if n, err := strconv.ParseInt(gen, 10, 64); err == nil {
			rec.Generation = n
		}
	}
	return rec, infoFromPersistedBead(b), nil
}

// canonicalPositiveDecimal reports whether s is a positive decimal with no
// sign and no leading zero, the form a minted generation is written in.
func canonicalPositiveDecimal(s string) bool {
	if s == "" || s[0] == '0' {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

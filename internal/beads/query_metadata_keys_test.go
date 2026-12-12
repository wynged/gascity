package beads

import "testing"

func TestHasMetadataKeys(t *testing.T) {
	b := Bead{Metadata: map[string]string{"set": "v", "empty": "", "blank": " \t"}}
	cases := []struct {
		keys []string
		want bool
	}{
		{nil, true},
		{[]string{"set"}, true},
		{[]string{"set", "set"}, true},
		{[]string{"empty"}, false},
		{[]string{"blank"}, false},
		{[]string{"absent"}, false},
		{[]string{"set", "absent"}, false},
	}
	for _, c := range cases {
		if got := HasMetadataKeys(b, c.keys); got != c.want {
			t.Errorf("HasMetadataKeys(%v) = %v, want %v", c.keys, got, c.want)
		}
	}
	if HasMetadataKeys(Bead{}, []string{"set"}) {
		t.Errorf("HasMetadataKeys on nil metadata = true, want false")
	}
}

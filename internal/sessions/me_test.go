package sessions

import "testing"

func TestIdentityMatches(t *testing.T) {
	id := Identity{Username: "anna", Groups: []string{"reviewers", "system:authenticated"}}
	cases := []struct {
		for_ []string
		want bool
	}{
		{nil, true},
		{[]string{"anna"}, true},
		{[]string{"bob", "group:reviewers"}, true},
		{[]string{"bob", "group:admins"}, false},
		{[]string{"reviewers"}, false}, // a bare name is a user, not a group
	}
	for _, c := range cases {
		if got := id.Matches(c.for_); got != c.want {
			t.Errorf("Matches(%v) = %v, want %v", c.for_, got, c.want)
		}
	}
}

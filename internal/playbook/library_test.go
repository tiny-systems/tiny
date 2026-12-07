package playbook

import (
	"strings"
	"testing"
)

func TestLibraryTeamOverrideAndBroken(t *testing.T) {
	ours := strings.Replace(strings.Replace(base, "name: t", "name: review-panel", 1), "title: T", "title: Ours", 1)
	extra := strings.Replace(base, "name: t", "name: extra", 1)
	got := Library(map[string]string{"review-panel": ours, "broken": "name: [", "extra": extra})
	byName := map[string]Entry{}
	for _, e := range got {
		byName[e.Name] = e
	}
	if e := byName["review-panel"]; !e.Team || e.Playbook == nil || e.Playbook.Title != "Ours" {
		t.Errorf("review-panel = %+v", e)
	}
	if e := byName["broken"]; e.Err == nil || !e.Team {
		t.Errorf("broken = %+v", e)
	}
	for _, n := range []string{"extra", "dispute", "council"} {
		if e, ok := byName[n]; !ok || e.Err != nil {
			t.Errorf("%s missing or broken: %+v", n, e)
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Name > got[i].Name {
			t.Error("not sorted")
		}
	}
	if _, _, err := Find(map[string]string{"broken": "name: ["}, "broken"); err == nil {
		t.Error("Find returned a broken playbook")
	}
}

func TestFindUnknown(t *testing.T) {
	_, _, err := Find(nil, "nope")
	if err == nil || !strings.Contains(err.Error(), "review-panel") {
		t.Errorf("err = %v", err)
	}
}

func TestLibraryAllValid(t *testing.T) {
	for _, e := range Library(nil) {
		if e.Err != nil {
			t.Errorf("%s: %v", e.Name, e.Err)
		}
	}
}

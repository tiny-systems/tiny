package fleet

import (
	"encoding/json"
	"testing"
)

// The shape tiny-notify writes (images/agent) reads back as a Plan.
func TestPlanShape(t *testing.T) {
	raw := `{"agent":"claude","at":"2026-12-01T12:00:00Z","windows":[` +
		`{"minutes":300,"used":37.4,"resetsAt":"2026-12-01T14:00:00Z"},{"minutes":10080,"used":12}]}`
	var p Plan
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	if p.Agent != "claude" || len(p.Windows) != 2 || p.Windows[0].Used != 37.4 || p.Windows[0].ResetsAt.Hour() != 14 ||
		!p.Windows[1].ResetsAt.IsZero() {
		t.Fatalf("plan = %+v", p)
	}
}

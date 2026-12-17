package workload

// A headless session runs its task as one turn of claude -p, which a
// monthly API credit pays for where an interactive session is refused.

import "testing"

func TestHeadlessSessionTellsTheEntrypoint(t *testing.T) {
	s := testSession("u1")
	s.Spec.Headless = true
	if v, _ := envValue(agentOf(t, podFor(t, s)).Env, "TINY_HEADLESS"); v != "true" {
		t.Fatalf("TINY_HEADLESS = %q, want true", v)
	}
	plain := testSession("u2")
	if v, _ := envValue(agentOf(t, podFor(t, plain)).Env, "TINY_HEADLESS"); v == "true" {
		t.Fatalf("an interactive session got TINY_HEADLESS = %q", v)
	}
}

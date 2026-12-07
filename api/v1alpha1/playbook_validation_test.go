package v1alpha1

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func crdClient(t *testing.T) client.Client {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; run via make test")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestPlaybookAPIValidation runs the real CRDs: the schema is what keeps a
// run, a verdict or an addressed question inside its limits whoever writes it.
func TestPlaybookAPIValidation(t *testing.T) {
	c := crdClient(t)
	ctx := context.Background()

	run := func(name string, minutes int32, seats int) error {
		r := &PlaybookRun{Name: "review-panel", Input: "o/r#1", StartedAt: metav1.Now(), MaxMinutes: minutes, Quorum: 1}
		for i := 0; i < seats; i++ {
			r.Seats = append(r.Seats, RunSeat{Name: fmt.Sprintf("s-%d", i), Role: "reviewer", Agent: "claude", Weight: 1})
		}
		return c.Create(ctx, &Session{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: SessionSpec{Playbook: r}})
	}
	t.Run("PlaybookRun", func(t *testing.T) {
		if err := run("zero-minutes", 0, 1); err == nil {
			t.Error("maxMinutes 0 accepted")
		}
		if err := run("thirteen-seats", 60, 13); err == nil {
			t.Error("13 seats accepted")
		}
		if err := run("ok-run", 60, 5); err != nil {
			t.Errorf("valid run rejected: %v", err)
		}
	})

	t.Run("Verdict", func(t *testing.T) {
		se := &Session{ObjectMeta: metav1.ObjectMeta{Name: "seat", Namespace: "default"}}
		if err := c.Create(ctx, se); err != nil {
			t.Fatal(err)
		}
		set := func(v *Verdict) error {
			cur := &Session{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(se), cur); err != nil {
				return err
			}
			cur.Status.Verdict = v
			return c.Status().Update(ctx, cur)
		}
		if err := set(&Verdict{Decision: "approve", Confidence: 101, At: metav1.Now()}); err == nil {
			t.Error("confidence 101 accepted")
		}
		many := make([]Finding, 31)
		for i := range many {
			many[i] = Finding{File: "a.go", Line: 1, Problem: "x"}
		}
		if err := set(&Verdict{Decision: "approve", Confidence: 50, Findings: many, At: metav1.Now()}); err == nil {
			t.Error("31 findings accepted")
		}
		if err := set(&Verdict{Decision: "approve", Confidence: 80, Findings: many[:2], At: metav1.Now()}); err != nil {
			t.Errorf("valid verdict rejected: %v", err)
		}
	})

	t.Run("QuestionFor", func(t *testing.T) {
		q := func(name string, f ...string) error {
			return c.Create(ctx, &Question{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				Spec: QuestionSpec{Text: "vote?", For: f, Action: &QuestionAction{Type: ActionRunPlaybook}}})
		}
		if err := q("ok-for", "group:reviewers", "anna@example.com"); err != nil {
			t.Errorf("valid for rejected: %v", err)
		}
		if err := q("bad-for", "a b"); err == nil {
			t.Error(`for "a b" accepted`)
		}
	})
}

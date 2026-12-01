package sessions

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
)

func TestSchedules(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "s"}}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(se).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}
	ctx := t.Context()

	for _, bad := range []agentsv1.Schedule{
		{Text: "x"},
		{Text: "x", At: "09:00", EveryMinutes: 60},
		{Text: "x", EveryMinutes: 5},
		{Text: "x", At: "9am"},
		{Text: "x", At: "09:00", Days: []int{7}},
		{Text: "x", At: "09:00", TZ: "Mars/Olympus"},
		{At: "09:00"},
	} {
		if _, err := s.AddSchedule(ctx, "s", bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	a, err := s.AddSchedule(ctx, "s", agentsv1.Schedule{Text: "standup notes", At: "09:00", Days: []int{1, 2, 3, 4, 5}, TZ: "Europe/Kyiv"})
	if err != nil || a.ID == "" {
		t.Fatalf("add: %+v %v", a, err)
	}
	b, _ := s.AddSchedule(ctx, "s", agentsv1.Schedule{Text: "check CI", EveryMinutes: 60})
	if err := s.PauseSchedule(ctx, "s", a.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveSchedule(ctx, "s", b.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := s.Schedules(ctx, "s")
	if len(list) != 1 || list[0].ID != a.ID || !list[0].Paused {
		t.Fatalf("list = %+v", list)
	}
	if err := s.RemoveSchedule(ctx, "s", "nope"); err == nil {
		t.Fatal("removed a missing schedule")
	}
}

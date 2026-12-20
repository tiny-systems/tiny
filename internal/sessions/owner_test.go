package sessions

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
)

const admin = "system:admin"

// ownerStore is a greenhouse whose switchboard holds data, acting as id.
func ownerStore(t *testing.T, id string, data map[string]string, objs ...client.Object) (*Store, client.Client) {
	t.Helper()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: settings.Name}, Data: data}
	s, c := channelStore(t, nil, append([]client.Object{cm}, objs...)...)
	s.SetIdentity(Identity{Username: id})
	return s, c
}

func settingsData(t *testing.T, c client.Client) map[string]string {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: settings.Name}, cm); err != nil {
		t.Fatal(err)
	}
	return cm.Data
}

func TestEnsureOwnerRecordsCaller(t *testing.T) {
	s, c := ownerStore(t, admin, map[string]string{"egress": "true", "agentImage": "x"})
	got, err := s.EnsureOwner(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got != admin {
		t.Fatalf("owner = %q, want %q", got, admin)
	}
	d := settingsData(t, c)
	if d[settings.KeyOwner] != admin || d["egress"] != "true" || d["agentImage"] != "x" {
		t.Fatalf("switchboard = %v", d)
	}
	set, err := settings.Load(t.Context(), c, "agents")
	if err != nil || set.Owner != admin {
		t.Fatalf("settings.Load owner = %q, %v", set.Owner, err)
	}
	if o, err := s.GreenhouseOwner(t.Context()); err != nil || o != admin {
		t.Fatalf("GreenhouseOwner = %q, %v", o, err)
	}
}

// With no switchboard there is nothing to record into: EnsureOwner says
// so instead of creating one that would read as the fence switched off.
func TestEnsureOwnerNeedsSwitchboard(t *testing.T) {
	s, _ := channelStore(t, nil)
	s.SetIdentity(Identity{Username: admin})
	if o, err := s.GreenhouseOwner(t.Context()); err != nil || o != "" {
		t.Fatalf("unrecorded GreenhouseOwner = %q, %v", o, err)
	}
	if _, err := s.EnsureOwner(t.Context()); err == nil || !strings.Contains(err.Error(), "tiny init") {
		t.Fatalf("err = %v, want one naming tiny init", err)
	}
}

func TestEnsureOwnerKeepsExisting(t *testing.T) {
	s, c := ownerStore(t, admin, map[string]string{settings.KeyOwner: maksym})
	got, err := s.EnsureOwner(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got != maksym || settingsData(t, c)[settings.KeyOwner] != maksym {
		t.Fatalf("owner = %q, switchboard %v; want %q kept", got, settingsData(t, c), maksym)
	}
}

func TestEnsureOwnerAssignsUnowned(t *testing.T) {
	hers := ownedSession("hers", yuliya, "x")
	loose := session("loose", "Running", time.Hour, time.Now())
	loose.Namespace = "agents"
	s, c := ownerStore(t, admin, nil, hers, &loose)
	if _, err := s.EnsureOwner(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"hers": yuliya, "loose": admin} {
		se := &agentsv1.Session{}
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: name}, se); err != nil {
			t.Fatal(err)
		}
		if se.Spec.Owner != want {
			t.Errorf("%s owner = %q, want %q", name, se.Spec.Owner, want)
		}
	}
}

func TestEnsureOwnerAddressesOldCards(t *testing.T) {
	sa := session("s-a", "Running", time.Hour, time.Now())
	sa.Namespace = "agents"
	card := func(name, answer string, for_ []string) *agentsv1.Question {
		q := question(name, "s-a", "go on?", answer, time.Minute, time.Now())
		q.Namespace = "agents"
		q.Spec.For = for_
		return &q
	}
	open := card("open", "", nil)
	answered := card("answered", "yes", nil)
	addressed := card("addressed", "", []string{"group:reviewers"})
	orphan := question("orphan", "gone", "?", "", time.Minute, time.Now())
	orphan.Namespace = "agents"
	s, c := ownerStore(t, admin, nil, &sa, open, answered, addressed, &orphan)
	if _, err := s.EnsureOwner(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"open": {admin}, "answered": nil, "addressed": {"group:reviewers"}, "orphan": nil,
	} {
		q := &agentsv1.Question{}
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: name}, q); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(q.Spec.For, want) {
			t.Errorf("%s for = %v, want %v", name, q.Spec.For, want)
		}
	}
}

func TestEnsureOwnerRefusesMember(t *testing.T) {
	loose := session("loose", "Running", time.Hour, time.Now())
	loose.Namespace = "agents"
	s, c := ownerStore(t, roles.MemberUsername("agents", yuliya), map[string]string{"egress": "true"}, &loose)
	_, err := s.EnsureOwner(t.Context())
	if err == nil || !strings.Contains(err.Error(), "only the greenhouse's owner can update it") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := settingsData(t, c)[settings.KeyOwner]; ok {
		t.Fatal("a member was recorded as owner")
	}
	se := &agentsv1.Session{}
	_ = c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "loose"}, se)
	if se.Spec.Owner != "" {
		t.Fatalf("a member's update gave away a helper: owner %q", se.Spec.Owner)
	}
}

func TestCreateOwnerRules(t *testing.T) {
	member := roles.MemberUsername("agents", yuliya)
	for caller, want := range map[string]string{
		member:                                 member,
		"system:serviceaccount:bp:tiny-runner": maksym,
		admin:                                  admin,
	} {
		// Federation keeps the model sign-in out of the helper, so a
		// member may start one.
		s, _ := ownerStore(t, caller, map[string]string{settings.KeyOwner: maksym,
			settings.KeyFederationRule: "r", settings.KeyFederationOrganization: "o"})
		se, err := s.Create(t.Context(), CreateOpts{Name: "h", Task: "t"})
		if err != nil {
			t.Fatal(err)
		}
		if se.Spec.Owner != want {
			t.Errorf("created by %s: owner = %q, want %q", caller, se.Spec.Owner, want)
		}
	}
	// An explicit owner still wins.
	s, _ := ownerStore(t, admin, map[string]string{settings.KeyOwner: maksym})
	se, err := s.Create(t.Context(), CreateOpts{Name: "h", Task: "t", Owner: yuliya})
	if err != nil || se.Spec.Owner != yuliya {
		t.Fatalf("explicit owner = %q, %v", se.Spec.Owner, err)
	}
}

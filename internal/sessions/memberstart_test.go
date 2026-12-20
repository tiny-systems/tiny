package sessions

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

var memberY = roles.MemberUsername("agents", "y")

func asMember(s *Store) {
	s.SetIdentity(Identity{Username: memberY})
}

func proxyService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "tiny-egress"},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.77"},
	}
}

func TestShellPodConfined(t *testing.T) {
	se := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "h", UID: "u"},
		Spec:       agentsv1.SessionSpec{RuntimeClassName: "gvisor"},
	}
	s, c := modelAuthStore(t, se)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _ = s.EnsureShellPod(ctx, "h") // never Running on a fake client

	pod := &corev1.Pod{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "h-shell"}, pod); err != nil {
		t.Fatal(err)
	}
	spec := pod.Spec
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Error("shell pod mounts a service account token")
	}
	if spec.SecurityContext == nil || spec.SecurityContext.SeccompProfile == nil ||
		spec.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("seccomp %+v", spec.SecurityContext)
	}
	if spec.RuntimeClassName == nil || *spec.RuntimeClassName != "gvisor" {
		t.Errorf("runtime class %v", spec.RuntimeClassName)
	}
	sc := spec.Containers[0].SecurityContext
	if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
		sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) ||
		sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		t.Errorf("container security %+v", sc)
	}
}

func TestMemberStartNeedsGateway(t *testing.T) {
	fed := settings.Federation{RuleID: "r", OrganizationID: "o"}
	for _, tc := range []struct {
		name  string
		cfg   settings.Settings
		agent string
		want  error
	}{
		{"claude, nothing", settings.Settings{}, "", ErrNeedsGateway},
		{"claude, gateway", settings.Settings{ModelGateway: settings.GatewayOAuth, EgressProxy: true}, workload.AgentClaude, nil},
		{"claude, gateway with the proxy off", settings.Settings{ModelGateway: settings.GatewayOAuth}, workload.AgentClaude, ErrNeedsGateway},
		{"claude, federation", settings.Settings{Federation: fed}, "", nil},
		{"claude, gemini gateway only", settings.Settings{GeminiGateway: true, EgressProxy: true}, "", ErrNeedsGateway},
		{"gemini, nothing", settings.Settings{ModelGateway: settings.GatewayOAuth, EgressProxy: true}, workload.AgentGemini, ErrNeedsGateway},
		{"gemini, gateway", settings.Settings{GeminiGateway: true, EgressProxy: true}, workload.AgentGemini, nil},
		{"gemini, gateway with the proxy off", settings.Settings{GeminiGateway: true}, workload.AgentGemini, ErrNeedsGateway},
		{"codex", settings.Settings{ModelGateway: settings.GatewayOAuth, GeminiGateway: true}, workload.AgentCodex, ErrCodexOwnerOnly},
		{"command", settings.Settings{}, commandAgent, nil},
	} {
		if got := memberCanStart(tc.cfg, tc.agent); !errors.Is(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	s, c := modelAuthStore(t, switchboard(map[string]string{}))
	asMember(s)
	if _, err := s.Create(t.Context(), CreateOpts{Name: "m", Task: "x"}); !errors.Is(err, ErrNeedsGateway) {
		t.Fatalf("err = %v", err)
	}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "m"}, &agentsv1.Session{}); err == nil {
		t.Fatal("a refused create left a helper behind")
	}
}

func TestMemberCreateRefusesOwnerOnlyFields(t *testing.T) {
	for name, o := range map[string]CreateOpts{
		"user":       {User: 1000},
		"unconfined": {Unconfined: true},
		"runtime":    {RuntimeClass: workload.NoRuntimeClass},
	} {
		s, c := modelAuthStore(t, switchboard(map[string]string{"egressProxy": trueWord,
			settings.KeyModelGateway: settings.GatewayOAuth, "runtimeClass": "gvisor"}), proxyService())
		asMember(s)
		o.Name, o.Task = "m", "x"
		if _, err := s.Create(t.Context(), o); !errors.Is(err, ErrOwnerOnly) {
			t.Errorf("%s: err = %v", name, err)
		}
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "m"}, &agentsv1.Session{}); err == nil {
			t.Errorf("%s: a refused create left a helper behind", name)
		}
	}
}

func TestMemberCreateWritesNoSettings(t *testing.T) {
	// Federation lets a member start Claude, and the allow-list lacks its
	// host: AllowHosts would add it for the owner; for her it is refused.
	s2, c2 := modelAuthStore(t,
		switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord,
			settings.KeyFederationRule: "r", settings.KeyFederationOrganization: "o"}),
		proxyService(), allowList("github.com\n"))
	asMember(s2)
	before2 := &corev1.ConfigMap{}
	if err := c2.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "tiny-egress-allow"}, before2); err != nil {
		t.Fatal(err)
	}
	_, err := s2.Create(t.Context(), CreateOpts{Name: "m", Task: "x", AllowHosts: true})
	var missing *MissingHostsError
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v, want *MissingHostsError", err)
	}
	after := &corev1.ConfigMap{}
	if err := c2.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "tiny-egress-allow"}, after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before2.Data, after.Data) || before2.ResourceVersion != after.ResourceVersion {
		t.Errorf("allow-list changed: %v -> %v", before2.Data, after.Data)
	}
}

func TestMemberWakesOpenHelperReplicasOnly(t *testing.T) {
	zero := int32(0)
	se := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "o"},
		Spec:       agentsv1.SessionSpec{Owner: "system:admin"},
		Status:     agentsv1.SessionStatus{Asleep: true},
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "o-agent"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &zero,
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:  agentContainer,
				Image: "ghcr.io/tiny-systems/agent:0.0.1",
				// Made before the proxy: an owner's wake would point it there.
				Env: []corev1.EnvVar{{Name: "HTTPS_PROXY", Value: ""}},
			}}}},
		},
	}
	s, c := modelAuthStore(t, switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord}), proxyService(), se, dep)
	asMember(s)
	if _, err := s.Wake(t.Context(), "o"); err != nil {
		t.Fatal(err)
	}
	got := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "o-agent"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Replicas == nil || *got.Spec.Replicas != 1 {
		t.Fatalf("replicas %v", got.Spec.Replicas)
	}
	if !reflect.DeepEqual(got.Spec.Template, dep.Spec.Template) {
		t.Errorf("template changed:\n%+v\n%+v", got.Spec.Template, dep.Spec.Template)
	}

	// The owner's own wake still moves it onto the proxy, so the check
	// above is not passing by accident.
	s, c = modelAuthStore(t, switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord}), proxyService(), se.DeepCopy(), dep.DeepCopy())
	s.SetIdentity(Identity{Username: "system:admin"})
	if _, err := s.Wake(t.Context(), "o"); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "o-agent"}, got); err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(got.Spec.Template, dep.Spec.Template) {
		t.Error("the owner's wake left the template on no proxy")
	}
}

// TestMemberHelpersCarryHerName: a member's helpers are named after her,
// whether she names them or not, and a name already hers isn't doubled.
func TestMemberHelpersCarryHerName(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"mine", "m-y--mine"},
		{"m-y--mine", "m-y--mine"},
		{"", "m-y--"},
	} {
		s, _ := modelAuthStore(t,
			switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord,
				settings.KeyFederationRule: "r", settings.KeyFederationOrganization: "o"}),
			proxyService(), allowList("api.anthropic.com\n"))
		asMember(s)
		se, err := s.Create(t.Context(), CreateOpts{Name: tc.name, Task: "x"})
		if err != nil {
			t.Fatalf("%q: %v", tc.name, err)
		}
		got := se.Name
		if tc.name == "" {
			got = se.GenerateName
		}
		if got != tc.want {
			t.Errorf("named %q: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestMemberHelperNamesStayPlain: what follows her name is a plain name,
// never another member's prefix nor one ending in -agent.
func TestMemberHelperNamesStayPlain(t *testing.T) {
	for _, bad := range []string{"m-ann--x", "m-y--m-ann--x", "x--y", "x-agent", "m-y--x-agent", "m-y--"} {
		if _, _, err := helperName(bad, memberY, true); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if name, _, err := helperName("x-agents", memberY, true); err != nil || name != "m-y--x-agents" {
		t.Errorf("x-agents: %q, %v", name, err)
	}
	// The owner names helpers as she likes; the greenhouse keeps m-…-- off.
	if name, _, err := helperName("x--y", "system:admin", false); err != nil || name != "x--y" {
		t.Errorf("owner's x--y: %q, %v", name, err)
	}
}

package fleet

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
	tinyruntime "github.com/tiny-systems/tiny/pkg/runtime"
)

// Health is what can quietly break a fleet, read in one pass.
type Health struct {
	// Nodes is one entry per node: pressure conditions and free disk.
	Nodes []NodeHealth `json:"nodes"`
	// RuntimeMissing lists Session fields this module knows that the
	// cluster's CRD lacks: the runtime is older than this code, and new
	// fields would be dropped. Empty means up to date.
	RuntimeMissing []string `json:"runtimeMissing,omitempty"`
	// RuntimeVersion is the tiny release that last installed the runtime
	// here, "" when unknown or installed before releases were recorded.
	RuntimeVersion string `json:"runtimeVersion,omitempty"`
	// RuntimeLatest is the release this program would install, "" for a
	// development build.
	RuntimeLatest string `json:"runtimeLatest,omitempty"`
	// RuntimeOutdated says this program carries a newer runtime than the
	// one installed: policies or roles changed even if no field did.
	RuntimeOutdated bool `json:"runtimeOutdated,omitempty"`
	// SignIn is how Claude sessions sign in: "stored", "gateway",
	// "federation", or "none" when nothing is configured.
	SignIn string `json:"signIn"`
	// Codex reports whether a Codex credential is stored.
	Codex bool `json:"codex"`
	// Gemini reports whether a Gemini credential is stored.
	Gemini bool `json:"gemini"`
	// Sandbox is the runtime class new sessions run under (tiny sandbox),
	// "" when they run on the node's default runtime.
	Sandbox string `json:"sandbox,omitempty"`
	// SandboxAvailable reports whether the cluster has a gvisor
	// RuntimeClass, so the sandbox can be switched on.
	SandboxAvailable bool `json:"sandboxAvailable"`
}

// How Claude sessions sign in, as Health.SignIn reports it.
const (
	SignInStored     = "stored"
	SignInGateway    = "gateway"
	SignInFederation = "federation"
	SignInNone       = "none"
)

// NodeHealth is one node's state.
type NodeHealth struct {
	Name           string  `json:"name"`
	Ready          bool    `json:"ready"`
	DiskPressure   bool    `json:"diskPressure"`
	MemoryPressure bool    `json:"memoryPressure"`
	DiskFreeGB     float64 `json:"diskFreeGB"`  // -1 when unknown
	DiskTotalGB    float64 `json:"diskTotalGB"` // -1 when unknown
}

// Health reads nodes, the runtime's version and the sign-in setup. Node
// disk comes from the kubelet's stats; without the rights to read them
// the numbers are -1 and only the pressure conditions are reported.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	nodes := &corev1.NodeList{}
	if err := c.Kube.Client.List(ctx, nodes); err == nil {
		for _, n := range nodes.Items {
			nh := nodeHealth(n)
			if sum, ok := c.nodeSummary(ctx, n.Name); ok {
				nh.DiskFreeGB, nh.DiskTotalGB = sum.disk()
			}
			h.Nodes = append(h.Nodes, nh)
		}
	}
	h.RuntimeMissing = runtimeinstall.MissingFields(ctx, c.Kube)
	h.RuntimeLatest = runtimeinstall.Version()
	if st, ok := runtimeinstall.ReadStamp(ctx, c.Kube); ok {
		h.RuntimeVersion = st.Version
		h.RuntimeOutdated = runtimeinstall.Outdated(st)
	}

	cfg, err := settings.Load(ctx, c.Kube.Client, c.Kube.Namespace)
	if err != nil {
		return h, err
	}
	env := &corev1.Secret{}
	envErr := c.Kube.Client.Get(ctx, client.ObjectKey{Namespace: c.Kube.Namespace, Name: workload.AgentEnvSecret}, env)
	hasClaude := envErr == nil && (len(env.Data["CLAUDE_CODE_OAUTH_TOKEN"]) > 0 || len(env.Data["ANTHROPIC_API_KEY"]) > 0)
	h.Sandbox = cfg.RuntimeClass
	h.SandboxAvailable, _ = workload.RuntimeClassExists(ctx, c.Kube.Client, "gvisor")
	h.Codex = envErr == nil && (len(env.Data["TINY_CODEX_AUTH_JSON"]) > 0 || len(env.Data["OPENAI_API_KEY"]) > 0)
	h.Gemini = envErr == nil && (len(env.Data["TINY_GEMINI_OAUTH_JSON"]) > 0 || len(env.Data["GEMINI_API_KEY"]) > 0)
	if !h.Gemini {
		// With the allow-list on, the key sits in the gateway instead.
		h.Gemini, _ = c.GeminiKeyInGateway(ctx)
	}
	switch {
	case cfg.Federation.On():
		h.SignIn = SignInFederation
	case cfg.ModelGateway != "":
		h.SignIn = SignInGateway
	case hasClaude:
		h.SignIn = SignInStored
	default:
		h.SignIn = SignInNone
	}
	return h, nil
}

// UpgradeRuntime installs this module's runtime into the fleet's cluster
// and namespace, as `tiny init` does: new CRD fields, refreshed add-ons.
// The namespace's settings are kept.
func (c *Client) UpgradeRuntime(ctx context.Context) error {
	if err := tinyruntime.Init(ctx, c.Kube.RESTConfig, c.Kube.Namespace, tinyruntime.Options{}); err != nil {
		return fmt.Errorf("upgrade runtime: %w", err)
	}
	return nil
}

func restClientFor(cfg *rest.Config) (rest.Interface, error) { return rest.RESTClientFor(cfg) }

func setGroupVersionV1(cfg *rest.Config) *rest.Config {
	c := rest.CopyConfig(cfg)
	c.GroupVersion = &corev1.SchemeGroupVersion
	c.APIPath = "/api"
	c.NegotiatedSerializer = scheme.Codecs.WithoutConversion()
	return c
}

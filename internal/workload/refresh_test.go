package workload

// A woken helper moves off a moving default tag onto the client's release,
// and nothing else about its images changes.

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestRefreshImages(t *testing.T) {
	release := Images{
		Agent:   "ghcr.io/tiny-systems/agent:0.19.15",
		Sidecar: "ghcr.io/tiny-systems/controller:0.19.15",
		Web:     "ghcr.io/tiny-systems/web:0.19.15",
	}
	pod := func() *corev1.PodSpec {
		return &corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "inject-agent", Image: "ghcr.io/tiny-systems/agent:main", ImagePullPolicy: corev1.PullAlways}},
			Containers: []corev1.Container{
				{Name: "agent", Image: "ghcr.io/tiny-systems/agent:main", ImagePullPolicy: corev1.PullAlways},
				{Name: "tiny-mcp", Image: "ghcr.io/tiny-systems/controller:0.19.1", ImagePullPolicy: corev1.PullIfNotPresent},
				{Name: "custom", Image: "registry.example:5000/me/agent:main", ImagePullPolicy: corev1.PullAlways},
			},
		}
	}

	p := pod()
	if !RefreshImages(release, p) {
		t.Fatal("nothing changed")
	}
	for _, c := range append(p.InitContainers, p.Containers[:2]...) {
		if c.ImagePullPolicy != corev1.PullIfNotPresent || (c.Image != release.Agent && c.Image != release.Sidecar) {
			t.Errorf("%s: %s %s", c.Name, c.Image, c.ImagePullPolicy)
		}
	}
	if c := p.Containers[2]; c.Image != "registry.example:5000/me/agent:main" || c.ImagePullPolicy != corev1.PullAlways {
		t.Errorf("custom image touched: %s %s", c.Image, c.ImagePullPolicy)
	}
	if RefreshImages(release, p) {
		t.Error("second refresh changed something")
	}

	// A dev client following main never rewrites a helper.
	dev := Images{Agent: "ghcr.io/tiny-systems/agent:main", Sidecar: "ghcr.io/tiny-systems/controller:main", Web: "ghcr.io/tiny-systems/web:main"}
	p = pod()
	p.Containers[1].Image = "ghcr.io/tiny-systems/controller:0.19.1"
	if RefreshImages(dev, p) {
		t.Error("a dev client rewrote images")
	}
}

func TestImageRepo(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io/tiny-systems/agent:main":           "ghcr.io/tiny-systems/agent",
		"ghcr.io/tiny-systems/agent":                "ghcr.io/tiny-systems/agent",
		"ghcr.io/tiny-systems/agent@sha256:abc":     "ghcr.io/tiny-systems/agent",
		"ghcr.io/tiny-systems/agent:0.1@sha256:abc": "ghcr.io/tiny-systems/agent",
		"10.43.0.5:5000/library/golang:1.26":        "10.43.0.5:5000/library/golang",
		"10.43.0.5:5000/library/golang":             "10.43.0.5:5000/library/golang",
	} {
		if got := imageRepo(in); got != want {
			t.Errorf("imageRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

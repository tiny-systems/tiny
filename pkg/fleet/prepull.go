package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/workload"
)

// PrepullLabel marks the short jobs that download a helper's images ahead
// of time.
const PrepullLabel = "tinysystems.io/prepull"

const labelOn = "true"

// prepullTTL is how long a finished download job stays before Kubernetes
// removes it with its pod.
const prepullTTL = int32(120)

// Prepulling is one machine fetching images ahead of the next helper.
type Prepulling struct {
	Node   string   `json:"node"`
	Images []string `json:"images"`
}

// Prepull makes every ready machine fetch the images a new helper would
// start with, so the first helper after an update starts in seconds
// instead of waiting on a gigabyte download. A machine that already holds
// them is left alone, and an image that is fetched again on every start
// anyway (:main and the like) is skipped. Each download is a job of one
// pod that runs `true` and is removed two minutes after it finishes. It
// returns what is downloading now.
func (c *Client) Prepull(ctx context.Context) ([]Prepulling, error) {
	imgs := workload.ResolveImages(ctx, c.Kube.Client, c.Kube.Namespace)
	want := []string{}
	for _, img := range []string{workload.InitImage, imgs.Agent} {
		if img != "" && workload.PullPolicyFor(img) == corev1.PullIfNotPresent {
			want = append(want, img)
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	nodes := &corev1.NodeList{}
	if err := c.Kube.Client.List(ctx, nodes); err != nil {
		return nil, err
	}
	var out []Prepulling
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if n.Spec.Unschedulable || !nodeReady(n) {
			continue
		}
		missing := missingImages(n, want)
		if len(missing) == 0 {
			continue
		}
		done, err := c.startPrepull(ctx, n.Name, missing)
		if err != nil {
			return out, err
		}
		if !done {
			out = append(out, Prepulling{Node: n.Name, Images: missing})
		}
	}
	return out, nil
}

func nodeReady(n *corev1.Node) bool {
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// missingImages are the images of want the machine doesn't list. Docker
// Hub images are listed under their full name (docker.io/library/…).
func missingImages(n *corev1.Node, want []string) []string {
	held := map[string]bool{}
	for _, img := range n.Status.Images {
		for _, name := range img.Names {
			held[name] = true
		}
	}
	var out []string
	for _, img := range want {
		if !held[img] && !held[fullImageName(img)] {
			out = append(out, img)
		}
	}
	return out
}

// fullImageName spells an image the way a node lists it: busybox:1.36 is
// docker.io/library/busybox:1.36.
func fullImageName(img string) string {
	first, _, found := strings.Cut(img, "/")
	switch {
	case !found:
		return "docker.io/library/" + img
	case !strings.ContainsAny(first, ".:") && first != "localhost":
		return "docker.io/" + img
	}
	return img
}

// startPrepull creates the download job for one machine, once: the name
// comes from the machine and the images, so asking again is a no-op. It
// reports whether that job has already finished: the machine's own image
// list catches up only a minute or so later.
func (c *Client) startPrepull(ctx context.Context, node string, images []string) (bool, error) {
	sum := sha256.Sum256([]byte(node + "\n" + strings.Join(images, "\n")))
	name := "tiny-prepull-" + hex.EncodeToString(sum[:])[:12]
	ttl, backoff := prepullTTL, int32(0)
	containers := make([]corev1.Container, 0, len(images))
	for i, img := range images {
		containers = append(containers, corev1.Container{
			Name:            fmt.Sprintf("pull-%d", i),
			Image:           img,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Command:         []string{"/bin/true"}, // the agent image and busybox both have it
			SecurityContext: &corev1.SecurityContext{
				RunAsNonRoot:             ptrTo(true),
				RunAsUser:                ptrTo(int64(1000)),
				AllowPrivilegeEscalation: ptrTo(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
				Limits: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
			},
		})
	}
	labels := map[string]string{PrepullLabel: labelOn}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: c.Kube.Namespace, Name: name, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					NodeName:                     node,
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrTo(false),
					EnableServiceLinks:           ptrTo(false),
					Containers:                   containers,
				},
			},
		},
	}
	err := c.Kube.Client.Create(ctx, job)
	switch {
	case err == nil:
		return false, nil
	case !apierrors.IsAlreadyExists(err):
		return false, fmt.Errorf("start downloading %s on %s: %w", strings.Join(images, ", "), node, err)
	}
	if err := c.Kube.Client.Get(ctx, client.ObjectKeyFromObject(job), job); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return job.Status.Succeeded > 0, nil
}

// PrepullsRunning lists the download jobs still at work, by machine.
func (c *Client) PrepullsRunning(ctx context.Context) ([]Prepulling, error) {
	jobs := &batchv1.JobList{}
	sel := client.MatchingLabels{PrepullLabel: labelOn}
	if err := c.Kube.Client.List(ctx, jobs, client.InNamespace(c.Kube.Namespace), sel); err != nil {
		return nil, err
	}
	var out []Prepulling
	for _, j := range jobs.Items {
		if j.Status.Succeeded > 0 || j.Status.Failed > 0 {
			continue
		}
		p := Prepulling{Node: j.Spec.Template.Spec.NodeName}
		for _, ct := range j.Spec.Template.Spec.Containers {
			p.Images = append(p.Images, ct.Image)
		}
		out = append(out, p)
	}
	return out, nil
}

func ptrTo[T any](v T) *T { return &v }

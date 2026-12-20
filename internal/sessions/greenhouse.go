package sessions

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/settings"
)

// MarkGreenhouse labels the namespace as one tiny's runtime serves
// (settings.RuntimeLabel): the member sandbox policy reads tiny-settings
// and refuses without it, so its binding selects labelled namespaces
// only. The label goes on only once tiny-settings exists, so the label
// never refuses the namespace's own pods; every path that installs or
// upgrades the runtime calls it after RecordHelperSidecar, and handing
// out a member key calls it first.
func (s *Store) MarkGreenhouse(ctx context.Context) error {
	c, name := s.Kube.Client, s.Kube.Namespace
	if err := c.Get(ctx, client.ObjectKey{Namespace: name, Name: settings.Name}, &corev1.ConfigMap{}); err != nil {
		return fmt.Errorf("mark %s as a greenhouse: read %s (run tiny init): %w", name, settings.Name, err)
	}
	ns := &corev1.Namespace{}
	if err := c.Get(ctx, client.ObjectKey{Name: name}, ns); err != nil {
		return fmt.Errorf("mark %s as a greenhouse: %w", name, err)
	}
	if ns.Labels[settings.RuntimeLabel] == trueWord {
		return nil
	}
	base := ns.DeepCopy()
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	ns.Labels[settings.RuntimeLabel] = trueWord
	if err := c.Patch(ctx, ns, client.MergeFrom(base)); err != nil {
		return fmt.Errorf("mark %s as a greenhouse: %w", name, err)
	}
	return nil
}

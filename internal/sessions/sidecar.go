package sessions

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// RecordHelperSidecar writes this release's tiny-mcp image into
// tiny-settings (helperSidecarImage): helpers run it whoever starts them,
// and a member's helper may run no other (tiny-member-sandbox). Every
// path that installs or upgrades the runtime calls it, after the
// namespace defaults made tiny-settings.
func (s *Store) RecordHelperSidecar(ctx context.Context) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: settings.Name}, cm); err != nil {
			return fmt.Errorf("record the helpers' sidecar: read %s: %w", settings.Name, err)
		}
		want := workload.DefaultSidecarImage()
		if cm.Data[settings.KeyHelperSidecar] == want {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[settings.KeyHelperSidecar] = want
		if err := s.Kube.Client.Update(ctx, cm); err != nil {
			return fmt.Errorf("record the helpers' sidecar: %w", err)
		}
		return nil
	})
}

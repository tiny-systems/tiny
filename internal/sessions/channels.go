package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// ErrNoChannels means the greenhouse's runtime predates channels: there is
// no Channel type to list. Helpers still work; `tiny init` adds it.
var ErrNoChannels = errors.New("this greenhouse's runtime predates channels; update the runtime (tiny init) to use them")

// ErrChannelsForbidden means the person may not read this greenhouse's
// channels, though they may see its helpers.
var ErrChannelsForbidden = errors.New("you can't read this greenhouse's channels")

// Channels lists the greenhouse's channels by name, archived ones too.
func (s *Store) Channels(ctx context.Context) ([]agentsv1.Channel, error) {
	list := &agentsv1.ChannelList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return nil, channelErr(err)
	}
	slices.SortFunc(list.Items, func(a, b agentsv1.Channel) int { return strings.Compare(a.Name, b.Name) })
	return list.Items, nil
}

func channelErr(err error) error {
	switch {
	case meta.IsNoMatchError(err), runtime.IsNotRegisteredError(err):
		return fmt.Errorf("%w (%v)", ErrNoChannels, err)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("%w (%v)", ErrChannelsForbidden, err)
	}
	return err
}

// channel reads one channel, refusing one that doesn't exist or is
// archived: naming a channel that isn't there is never silently ignored.
func (s *Store) channel(ctx context.Context, name string) (*agentsv1.Channel, error) {
	ch := &agentsv1.Channel{}
	if err := s.Kube.Client.Get(ctx, types.NamespacedName{Namespace: s.Kube.Namespace, Name: name}, ch); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("there's no channel #%s in this greenhouse", name)
		}
		return nil, channelErr(err)
	}
	if ch.Spec.Archived {
		return nil, fmt.Errorf("channel #%s is archived; unarchive it first", name)
	}
	return ch, nil
}

// CreateChannel adds a channel.
func (s *Store) CreateChannel(ctx context.Context, name, title, topic string) error {
	ch := &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace, Name: name},
		Spec: agentsv1.ChannelSpec{Title: title, Topic: topic}}
	if err := s.Kube.Client.Create(ctx, ch); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("channel #%s already exists", name)
		}
		return channelErr(err)
	}
	return nil
}

// UpdateChannel changes a channel's title or topic; nil leaves it as is.
func (s *Store) UpdateChannel(ctx context.Context, name string, title, topic *string) error {
	return s.editChannel(ctx, name, func(c *agentsv1.Channel) {
		if title != nil {
			c.Spec.Title = *title
		}
		if topic != nil {
			c.Spec.Topic = *topic
		}
	})
}

// ArchiveChannel archives or unarchives a channel; nothing is deleted.
func (s *Store) ArchiveChannel(ctx context.Context, name string, archived bool) error {
	return s.editChannel(ctx, name, func(c *agentsv1.Channel) { c.Spec.Archived = archived })
}

func (s *Store) editChannel(ctx context.Context, name string, mutate func(*agentsv1.Channel)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		ch := &agentsv1.Channel{}
		if err := s.Kube.Client.Get(ctx, types.NamespacedName{Namespace: s.Kube.Namespace, Name: name}, ch); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("there's no channel #%s in this greenhouse", name)
			}
			return channelErr(err)
		}
		mutate(ch)
		return s.Kube.Client.Update(ctx, ch)
	})
}

// MoveToChannel makes channel a helper's home channel; "" makes it a
// direct helper. Only the Session's label changes: the pod keeps running.
func (s *Store) MoveToChannel(ctx context.Context, session, channel string) error {
	var label any // nil removes the label in a merge patch
	if channel != "" {
		if _, err := s.channel(ctx, channel); err != nil {
			return err
		}
		label = channel
	}
	patch := map[string]any{"metadata": map[string]any{"labels": map[string]any{workload.ChannelLabel: label}}}
	raw, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace, Name: session}}
	return s.Kube.Client.Patch(ctx, se, client.RawPatch(types.MergePatchType, raw))
}

// ChannelBrief is what a helper created in a channel reads first: where it
// is and what the channel is for. The task follows it.
func ChannelBrief(c agentsv1.Channel) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are a helper in channel #%s", c.Name)
	if c.Spec.Title != "" {
		fmt.Fprintf(&b, " (%s)", c.Spec.Title)
	}
	b.WriteString(".")
	if t := strings.TrimSpace(c.Spec.Topic); t != "" {
		fmt.Fprintf(&b, " What this channel is for:\n%s", t)
	}
	b.WriteString("\n\nYour task:\n")
	return b.String()
}

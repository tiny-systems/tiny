package fleet

import (
	"context"
	"errors"

	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/workload"
)

// ChannelView is one channel for a list: what it's for and how many
// helpers call it home.
type ChannelView struct {
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	Topic    string `json:"topic,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	Helpers  int    `json:"helpers"`
	// MCPServers are the servers every new helper in it starts with.
	MCPServers []agentsv1.MCPServer `json:"mcpServers,omitempty"`
}

// ChannelViews lists the greenhouse's channels. When channels can't be
// shown for a reason a person can act on (an old runtime, no right to
// read them) it returns that reason and no error, so the helper list
// still draws.
func (c *Client) ChannelViews(ctx context.Context) ([]ChannelView, string, error) {
	chans, err := c.Channels(ctx)
	switch {
	case errors.Is(err, sessions.ErrNoChannels):
		return nil, "update the runtime to use channels", nil
	case errors.Is(err, sessions.ErrChannelsForbidden):
		return nil, "you can't read this greenhouse's channels", nil
	case err != nil:
		return nil, "", err
	}
	count := map[string]int{}
	list := &agentsv1.SessionList{}
	err = c.Kube.Client.List(ctx, list, client.InNamespace(c.Kube.Namespace), client.HasLabels{workload.ChannelLabel})
	if err == nil {
		for _, s := range list.Items {
			count[s.Labels[workload.ChannelLabel]]++
		}
	}
	out := make([]ChannelView, 0, len(chans))
	for _, ch := range chans {
		out = append(out, ChannelView{Name: ch.Name, Title: ch.Spec.Title, Topic: ch.Spec.Topic,
			Archived: ch.Spec.Archived, Helpers: count[ch.Name], MCPServers: ch.Spec.MCPServers})
	}
	return out, "", nil
}

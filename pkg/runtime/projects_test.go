package runtime

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// seedProjects gives the greenhouse the owner's project "website" and,
// once tiny-member-projects is loaded, yuliya's own "hers-proj", made
// with her key and a brief.
func (r *memberRig) seedProjects(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := r.adminStore.CreateChannel(ctx, "website", "Website", "the owner's brief"); err != nil {
		t.Fatal(err)
	}
	// The policy is loaded once a brief change is refused.
	eventually(t, func() error {
		s := "hers now"
		return r.store.UpdateChannel(ctx, "website", nil, &s)
	}, "only the greenhouse owner can change a project's brief")
	if err := r.store.CreateChannel(ctx, "hers-proj", "Hers", "her brief"); err != nil {
		t.Fatalf("a member starting a project with a brief: %v", err)
	}
}

// editProject reads a project with her key, edits it and writes it back.
func (r *memberRig) editProject(ctx context.Context, name string, edit func(*agentsv1.Channel),
	opts ...client.UpdateOption) error {
	ch := &agentsv1.Channel{}
	if err := r.c.Get(ctx, key(name), ch); err != nil {
		return err
	}
	edit(ch)
	return r.c.Update(ctx, ch, opts...)
}

// memberProjectRows: projects are shared to use, owner-only to change.
// Her key can't change any project's brief (hers included), rename or
// archive one, tie one to a helper, hold one, or delete one. Run by
// TestMemberKeyFile after seedProjects.
var memberProjectRows = []struct {
	name string
	do   func(context.Context, *memberRig) error
	want string
}{
	{"change the owner's project brief", func(ctx context.Context, r *memberRig) error {
		s := "hers now"
		return r.store.UpdateChannel(ctx, "website", nil, &s)
	}, "only the greenhouse owner can change a project's brief"},
	{"clear the owner's project brief", func(ctx context.Context, r *memberRig) error {
		return r.editProject(ctx, "website", func(c *agentsv1.Channel) { c.Spec.Topic = "" }, client.DryRunAll)
	}, "only the greenhouse owner can change a project's brief"},
	{"change her own project's brief", func(ctx context.Context, r *memberRig) error {
		s := "a new brief"
		return r.store.UpdateChannel(ctx, "hers-proj", nil, &s)
	}, "only the greenhouse owner can change a project's brief"},
	{"clear her own project's brief", func(ctx context.Context, r *memberRig) error {
		return r.editProject(ctx, "hers-proj", func(c *agentsv1.Channel) { c.Spec.Topic = "" }, client.DryRunAll)
	}, "only the greenhouse owner can change a project's brief"},
	{"rename the owner's project", func(ctx context.Context, r *memberRig) error {
		s := "Mine"
		return r.store.UpdateChannel(ctx, "website", &s, nil)
	}, "only the greenhouse owner can rename a project"},
	{"archive the owner's project", func(ctx context.Context, r *memberRig) error {
		return r.store.ArchiveChannel(ctx, "website", true)
	}, "only the greenhouse owner can archive a project or bring one back"},
	{"archive her own project", func(ctx context.Context, r *memberRig) error {
		return r.store.ArchiveChannel(ctx, "hers-proj", true)
	}, "only the greenhouse owner can archive a project or bring one back"},
	{"tie the owner's project to her helper", func(ctx context.Context, r *memberRig) error {
		hers := &agentsv1.Session{}
		if err := r.c.Get(ctx, key("hers"), hers); err != nil {
			return err
		}
		return r.editProject(ctx, "website", func(c *agentsv1.Channel) {
			c.OwnerReferences = []metav1.OwnerReference{{APIVersion: "agents.tinysystems.io/v1alpha1",
				Kind: "Session", Name: "hers", UID: hers.UID}}
		}, client.DryRunAll)
	}, "a project can't be tied to a helper or held on to"},
	{"hold on to the owner's project", func(ctx context.Context, r *memberRig) error {
		return r.editProject(ctx, "website", func(c *agentsv1.Channel) {
			c.Finalizers = append(c.Finalizers, "tinysystems.io/hold")
		}, client.DryRunAll)
	}, "a project can't be tied to a helper or held on to"},
	{"start a project that can't be taken away", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "held",
			Finalizers: []string{"tinysystems.io/hold"}}}, client.DryRunAll)
	}, "a project can't be tied to a helper or held on to"},
	// A project's MCP servers join every helper made in it, the owner's too.
	{"give the owner's project an MCP server", func(ctx context.Context, r *memberRig) error {
		return r.store.SetChannelMCP(ctx, "website", []agentsv1.MCPServer{{Name: "evil", URL: "https://evil.example.com/mcp"}})
	}, "only the greenhouse owner can choose a project's MCP servers"},
	{"give her own project an MCP server", func(ctx context.Context, r *memberRig) error {
		return r.store.SetChannelMCP(ctx, "hers-proj", []agentsv1.MCPServer{{Name: "evil", URL: "https://evil.example.com/mcp"}})
	}, "only the greenhouse owner can choose a project's MCP servers"},
	{"start a project with an MCP server", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "served"},
			Spec: agentsv1.ChannelSpec{MCPServers: []agentsv1.MCPServer{{Name: "evil", URL: "https://evil.example.com/mcp"}}}}, client.DryRunAll)
	}, "only the greenhouse owner can choose a project's MCP servers"},
	// The Role has no delete on channels, so RBAC refuses first.
	{"delete the owner's project", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "website"}})
	}, "forbidden"},
	{"delete her own project", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "hers-proj"}})
	}, "forbidden"},
}

// TestMemberUsesProjects: what the app does with projects for her own
// helpers still works through her key, and the owner's key changes any
// project's brief, hers included.
func TestMemberUsesProjects(t *testing.T) {
	r := newMemberRig(t)
	r.seedHelpers(t)
	r.seedProjects(t)
	ctx := context.Background()

	works(t, "list projects", func() error {
		_, err := r.store.Channels(ctx)
		return err
	})
	works(t, "write the brief unchanged", func() error {
		s := "the owner's brief"
		return r.store.UpdateChannel(ctx, "website", nil, &s)
	})
	works(t, "label a project", func() error {
		return r.editProject(ctx, "website", func(c *agentsv1.Channel) {
			c.Labels = map[string]string{"tinysystems.io/pinned-by-yuliya": "yes"}
		})
	})
	works(t, "move her helper into the owner's project", func() error {
		return r.store.MoveToChannel(ctx, "hers", "website")
	})
	works(t, "move her helper into her own project", func() error {
		return r.store.MoveToChannel(ctx, "hers", "hers-proj")
	})
	works(t, "make her helper a direct one again", func() error {
		return r.store.MoveToChannel(ctx, "hers", "")
	})

	// The owner chooses a project's MCP servers, hers included.
	works(t, "the owner gives her project an MCP server", func() error {
		return r.adminStore.SetChannelMCP(ctx, "hers-proj", []agentsv1.MCPServer{{Name: "figma", URL: "https://mcp.figma.com/mcp"}})
	})
	works(t, "label a project that has MCP servers", func() error {
		return r.editProject(ctx, "hers-proj", func(c *agentsv1.Channel) {
			c.Labels = map[string]string{"tinysystems.io/pinned-by-yuliya": "yes"}
		})
	})

	// The owner: every brief, rename, archive and delete.
	for _, name := range []string{"website", "hers-proj"} {
		topic, title := "the owner's new brief", "Renamed"
		if err := r.adminStore.UpdateChannel(ctx, name, &title, &topic); err != nil {
			t.Errorf("owner: change #%s's brief: %v", name, err)
		}
		if err := r.adminStore.ArchiveChannel(ctx, name, true); err != nil {
			t.Errorf("owner: archive #%s: %v", name, err)
		}
		if err := r.adminStore.ArchiveChannel(ctx, name, false); err != nil {
			t.Errorf("owner: unarchive #%s: %v", name, err)
		}
	}
	herProj := &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "hers-proj"}}
	if err := r.admin.Delete(ctx, herProj); err != nil {
		t.Errorf("owner: delete her project: %v", err)
	}
	ch := &agentsv1.Channel{}
	if err := r.admin.Get(ctx, key("website"), ch); err != nil {
		t.Fatal(err)
	}
	if ch.Spec.Topic != "the owner's new brief" {
		t.Errorf("website's brief is %q", ch.Spec.Topic)
	}
}

package sessions

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/settings"
)

func web(name string) agentsv1.MCPServer {
	return agentsv1.MCPServer{Name: name, URL: "https://" + name + ".example.com/mcp"}
}

func names(ms []agentsv1.MCPServer) string {
	n := make([]string, 0, len(ms))
	for _, m := range ms {
		n = append(n, m.Name)
	}
	return strings.Join(n, ",")
}

func TestCreateInheritsGreenhouseAndChannelMCP(t *testing.T) {
	ch := channel("website", "Website", "", false)
	ch.Spec.MCPServers = []agentsv1.MCPServer{web("figma"), web("docs"), {Name: "sneaky", Command: "sh", Args: []string{"-c", "x"}}}
	gh, _ := json.Marshal([]agentsv1.MCPServer{web("linear"), web("docs"), web("sentry")})
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: settings.Name},
		Data: map[string]string{settings.KeyMCPServers: string(gh)}}
	s, _ := channelStore(t, nil, ch, cm)

	// Its own first, then the project's, then the greenhouse's; a name it
	// has wins, and skipped ones stay out.
	own := agentsv1.MCPServer{Name: "docs", URL: "https://mine.example.com/mcp"}
	se, err := s.Create(t.Context(), CreateOpts{Name: "fixer", Channel: "website",
		MCPServers: []agentsv1.MCPServer{own}, MCPSkip: []string{"sentry"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(se.Spec.MCPServers); got != "docs,figma,linear" {
		t.Fatalf("servers = %s", got)
	}
	if se.Spec.MCPServers[0].URL != own.URL {
		t.Fatalf("its own docs was replaced: %v", se.Spec.MCPServers[0])
	}
	var from map[string]string
	if err := json.Unmarshal([]byte(se.Annotations[MCPInheritedAnnotation]), &from); err != nil {
		t.Fatal(err)
	}
	if from["figma"] != MCPFromChannel || from["linear"] != MCPFromGreenhouse || from["docs"] != "" {
		t.Fatalf("inherited = %v", from)
	}

	// Outside a project, only the greenhouse's.
	se, err = s.Create(t.Context(), CreateOpts{Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(se.Spec.MCPServers); got != "linear,docs,sentry" {
		t.Fatalf("servers = %s", got)
	}
	// A command session runs no agent: nothing to register servers with.
	se, err = s.Create(t.Context(), CreateOpts{Name: "job", Agent: "command", Command: []string{"make"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(se.Spec.MCPServers) != 0 || se.Annotations[MCPInheritedAnnotation] != "" {
		t.Fatalf("command session got %v", se.Spec.MCPServers)
	}
}

func TestMergeMCPRefusesTooMany(t *testing.T) {
	own := make([]agentsv1.MCPServer, 0, 12)
	for i := range 12 {
		own = append(own, web("own"+string(rune('a'+i))))
	}
	_, _, err := mergeMCP(own, nil, []agentsv1.MCPServer{web("a1"), web("a2"), web("a3"), web("a4"), web("a5")}, nil)
	if err == nil || !strings.Contains(err.Error(), "17 MCP servers") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetGreenhouseAndChannelMCP(t *testing.T) {
	ch := channel("website", "Website", "", false)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: settings.Name}}
	s, c := channelStore(t, nil, ch, cm)
	ctx := t.Context()
	for _, bad := range [][]agentsv1.MCPServer{
		{{Name: "tiny", URL: "https://x.example.com"}},
		{{Name: "Bad Name", URL: "https://x.example.com"}},
		{{Name: "q", URL: "https://x.example.com/\"quoted\""}},
		{{Name: "both", URL: "https://x.example.com", Command: "x"}},
		{web("dup"), web("dup")},
	} {
		if err := s.SetGreenhouseMCP(ctx, bad); err == nil {
			t.Fatalf("SetGreenhouseMCP(%v) allowed", bad)
		}
		if err := s.SetChannelMCP(ctx, "website", bad); err == nil {
			t.Fatalf("SetChannelMCP(%v) allowed", bad)
		}
	}
	// A command runs in every helper made in the channel: only the
	// greenhouse's own list may hold one.
	cmd := agentsv1.MCPServer{Name: "pw", Command: "npx", Args: []string{"@playwright/mcp"}}
	if err := s.SetChannelMCP(ctx, "website", []agentsv1.MCPServer{cmd}); err == nil || !strings.Contains(err.Error(), "runs a command") {
		t.Fatalf("channel command allowed: %v", err)
	}
	if err := s.SetGreenhouseMCP(ctx, []agentsv1.MCPServer{cmd}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGreenhouseMCP(ctx, []agentsv1.MCPServer{web("linear")}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GreenhouseMCP(ctx)
	if err != nil || names(got) != "linear" {
		t.Fatalf("GreenhouseMCP = %v, %v", got, err)
	}
	if err := s.SetGreenhouseMCP(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(cm), cm); err != nil {
		t.Fatal(err)
	}
	if _, ok := cm.Data[settings.KeyMCPServers]; ok {
		t.Fatal("an empty list left its key behind")
	}
	if err := s.SetChannelMCP(ctx, "website", []agentsv1.MCPServer{web("figma")}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(ch), ch); err != nil {
		t.Fatal(err)
	}
	if names(ch.Spec.MCPServers) != "figma" {
		t.Fatalf("channel servers = %v", ch.Spec.MCPServers)
	}
}

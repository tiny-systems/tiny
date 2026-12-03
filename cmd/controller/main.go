/*
tiny-controller has ONE role left: serve — the powerless MCP toolbox
(ask_human, set_title, session_list, session_create, expose_port,
enable_store) running as a localhost sidecar in every session pod.

There is no manager anymore. Sessions are Deployments Kubernetes itself
keeps alive; the gate's actions are executed by the ANSWERING tiny client
with the answerer's own credentials; add-ons are applied by the CLI when
their toggles flip. The voice/hands split survives — the hands are now
the humans' own.
*/
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/egressproxy"
	"github.com/tiny-systems/tiny/internal/tools"
)

func main() {
	args := os.Args[1:]
	// Two roles now. "serve" as a first arg is accepted for compatibility
	// with old pod specs; "proxy" is the namespace's egress allow-list,
	// riding this image so it needs no build of its own.
	if len(args) > 0 && args[0] == "proxy" {
		runProxy(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	serve(args)
}

// runProxy serves the hostname allow-list the NetworkPolicy points at.
// The list is a file so a ConfigMap can own it; it is re-read on every
// change rather than at boot, because editing the list should not mean
// restarting every session's route to the internet.
func runProxy(args []string) {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	addr := fs.String("addr", ":3128", "listen address")
	allowFile := fs.String("allow-file", "/etc/tiny/egress-allow", "file of permitted hosts, one per line")
	dnsAddr := fs.String("dns", ":5353", "answer session DNS here; empty disables")
	resolv := fs.String("resolv", "/etc/resolv.conf", "where the cluster nameserver and search domains are read from")
	gatewayAddr := fs.String("model-gateway", "",
		"serve the model gateway here (agents' ANTHROPIC_BASE_URL); empty disables")
	credDir := fs.String("model-credential-dir", "/etc/tiny-model",
		"directory holding the Claude credential the gateway attaches")
	upstream := fs.String("model-upstream", "https://api.anthropic.com", "where the gateway forwards")
	geminiUpstream := fs.String("gemini-upstream", "https://generativelanguage.googleapis.com",
		"where the gateway forwards Gemini calls")
	_ = fs.Parse(args)

	rules, err := egressproxy.LoadRules(*allowFile)
	if err != nil {
		log.Fatalf("egress allow-list: %v", err)
	}
	p := egressproxy.New(rules)
	go egressproxy.WatchRules(*allowFile, p, 15*time.Second)

	// Sessions get this pod as their only nameserver. Names inside the
	// cluster are forwarded to the resolver this pod itself uses; every
	// other name is NXDOMAIN, which is what actually closes DNS as a
	// channel out — "DNS to kube-system only" in the policy still forwards
	// upstream from there.
	if *dnsAddr != "" {
		upstream, search, err := egressproxy.ResolvConf(*resolv)
		if err != nil {
			log.Fatalf("session dns: %v", err)
		}
		res := egressproxy.NewResolver(upstream, search)
		pc, err := net.ListenPacket("udp", *dnsAddr)
		if err != nil {
			log.Fatalf("session dns udp: %v", err)
		}
		l, err := net.Listen("tcp", *dnsAddr)
		if err != nil {
			log.Fatalf("session dns tcp: %v", err)
		}
		go func() { log.Fatal(res.ServeUDP(pc)) }()
		go func() { log.Fatal(res.ServeTCP(l)) }()
		log.Printf("session dns on %s: forwarding %v to %s, refusing the rest", *dnsAddr, search, upstream)
	}

	// The model gateway: agents hold a placeholder, this attaches the
	// namespace's real Claude credential, which only this pod can read.
	if *gatewayAddr != "" {
		up, err := url.Parse(*upstream)
		if err != nil {
			log.Fatalf("model gateway upstream: %v", err)
		}
		gup, err := url.Parse(*geminiUpstream)
		if err != nil {
			log.Fatalf("gemini gateway upstream: %v", err)
		}
		routes := egressproxy.Routes(egressproxy.NewGateway(up, *credDir), egressproxy.NewGeminiGateway(gup, *credDir))
		gw := &http.Server{Addr: *gatewayAddr, Handler: routes, ReadHeaderTimeout: 20 * time.Second}
		go func() { log.Fatal(gw.ListenAndServe()) }()
		log.Printf("model gateway on %s, forwarding /v1/ to %s and %s/ to %s with the credentials in %s",
			*gatewayAddr, *upstream, egressproxy.GeminiPrefix, *geminiUpstream, *credDir)
	}

	log.Printf("tiny egress proxy on %s, allow-list %s", *addr, *allowFile)
	srv := &http.Server{Addr: *addr, Handler: p, ReadHeaderTimeout: 20 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(agentsv1.AddToScheme(s))
	return s
}

// serve runs the MCP toolbox: localhost sidecar in a session pod, or a
// standalone endpoint for anything else that wants the gate.
func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var addr, namespace string
	fs.StringVar(&addr, "addr", ":8080", "listen address for /mcp, /attention and /healthz")
	fs.StringVar(&namespace, "namespace", os.Getenv("POD_NAMESPACE"),
		"namespace Questions live in (default: POD_NAMESPACE)")
	_ = fs.Parse(args)
	if namespace == "" {
		namespace = "default"
	}

	cfg, err := ctrl.GetConfig()
	if err != nil {
		log.Fatalf("kubeconfig: %v", err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme()})
	if err != nil {
		log.Fatalf("cluster client: %v", err)
	}

	srv := &tools.Server{Client: c, Namespace: namespace}
	// The manager used to write Session phases; now the session announces
	// itself. Best effort — a status write must never block serving.
	srv.AnnounceRunning(context.Background())
	log.Printf("tiny-mcp serving on %s (namespace %s): /mcp, /attention, /healthz", addr, namespace)
	s := &http.Server{
		Addr:    addr,
		Handler: srv.Handler(),
		// ask_human blocks by design; only reads are bounded.
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(s.ListenAndServe())
}

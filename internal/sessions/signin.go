package sessions

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/egressproxy"
	"github.com/tiny-systems/tiny/internal/workload"
)

// SignInHosts are the hosts an agent's login talks to from inside the
// garden. The browser side (accounts.google.com and the like) runs on
// the person's own machine and needs nothing here.
var SignInHosts = map[string][]string{
	workload.AgentClaude: {"platform.claude.com"},
	workload.AgentCodex:  {"auth.openai.com"},
	// Gemini CLI also sets up its Code Assist account during login and
	// dies when that is refused.
	workload.AgentGemini: {"oauth2.googleapis.com", "cloudcode-pa.googleapis.com"},
}

// signInPages are the hosts an agent's sign-in page may be on. The URL
// comes out of the pod, so it is checked before anything opens it: a
// tampered image must not be able to send the person to a look-alike.
var signInPages = map[string][]string{
	workload.AgentClaude: {"claude.com", "claude.ai", "platform.claude.com", "console.anthropic.com"},
	workload.AgentCodex:  {"auth.openai.com"},
	workload.AgentGemini: {"accounts.google.com"},
}

// signInKeys is where each agent's login lands in the agent credentials
// Secret.
var signInKeys = map[string]string{
	workload.AgentClaude: "CLAUDE_CODE_OAUTH_TOKEN",
	workload.AgentCodex:  "TINY_CODEX_AUTH_JSON",
	workload.AgentGemini: "TINY_GEMINI_OAUTH_JSON",
}

// MissingHostsError means the allow-list would refuse the login. Hosts
// are what to allow.
type MissingHostsError struct {
	Hosts []string
	// For is what needs them: "the sign-in" when empty.
	For string
}

func (e *MissingHostsError) Error() string {
	what := e.For
	if what == "" {
		what = "the sign-in"
	}
	return "the allow-list refuses " + strings.Join(e.Hosts, ", ") + ", which " + what + " needs"
}

// SignInStep is a stage SignIn reports while it works.
type SignInStep string

// SignIn stages, in order.
const (
	SignInStarting    SignInStep = "starting"    // the sign-in pod is starting
	SignInDownloading SignInStep = "downloading" // its image is downloading (first time on a machine)
	SignInWaiting     SignInStep = "waiting"     // the sign-in page is open
)

// SignInOpts are SignIn's callbacks. Open is required.
type SignInOpts struct {
	// Open shows the person the page to sign in at. Its callback comes
	// back to a port on this machine, forwarded into the pod.
	Open func(url string) error
	// Step, when set, hears each stage.
	Step func(SignInStep)
}

// SignIn runs an agent's own login (claude setup-token, codex login,
// gemini's Google sign-in) in a short-lived pod in the namespace, so
// nothing has to be installed where the caller runs. It returns the
// Secret key and value the login produced; the caller stores them. The
// pod is deleted before SignIn returns.
func (s *Store) SignIn(ctx context.Context, agent string, o SignInOpts) (key, value string, err error) {
	key, ok := signInKeys[agent]
	if !ok {
		return "", "", fmt.Errorf("no sign-in for agent %q", agent)
	}
	if err := s.signInHostsAllowed(ctx, agent); err != nil {
		return "", "", err
	}
	step := func(st SignInStep) {
		if o.Step != nil {
			o.Step(st)
		}
	}
	step(SignInStarting)
	name := "tiny-signin-" + agent + "-" + randSuffix()
	pod, err := workload.SignInPod(ctx, s.Kube.Client, s.Kube.Namespace, name, agent)
	if err != nil {
		return "", "", err
	}
	if err := s.Kube.Client.Create(ctx, pod); err != nil {
		return "", "", fmt.Errorf("start the sign-in pod: %w", err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = s.Kube.Client.Delete(dctx, pod)
	}()
	if err := s.waitRunning(ctx, name, func() { step(SignInDownloading) }); err != nil {
		return "", "", err
	}

	// Gemini takes its callback port from us; the others choose their own
	// and we read it off the URL.
	port := ""
	if agent == workload.AgentGemini {
		p, err := freePort()
		if err != nil {
			return "", "", err
		}
		port = strconv.Itoa(p)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	execDone := make(chan error, 1)
	go func() {
		execDone <- s.execStream(ctx, name, workload.SignInContainer,
			[]string{"sh", "-c", workload.SignInScript, "signin", agent, port}, nil, pw, io.Discard)
		_ = pw.Close()
	}()
	value, err = s.followSignIn(ctx, name, agent, pr, o.Open, func() { step(SignInWaiting) })
	if err != nil {
		cancel()
		if execErr := <-execDone; value == "" && ctx.Err() == nil && execErr != nil && !errors.Is(err, errSignInEnded) {
			return "", "", fmt.Errorf("%w (%v)", err, execErr)
		}
		return "", "", err
	}
	return key, value, nil
}

var errSignInEnded = errors.New("the sign-in ended without a credential")

// followSignIn reads the script's protocol: forward the callback port and
// open the page when the URL arrives, return the credential.
func (s *Store) followSignIn(ctx context.Context, pod, agent string, r io.Reader, open func(string) error, waiting func()) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		tag, rest, _ := strings.Cut(sc.Text(), " ")
		switch tag {
		case "TINY_SIGNIN_URL":
			if err := signInPage(agent, rest); err != nil {
				return "", err
			}
			p, err := callbackPort(rest)
			if err != nil {
				return "", err
			}
			if err := s.forwardPort(ctx, pod, p); err != nil {
				return "", err
			}
			if err := open(rest); err != nil {
				return "", fmt.Errorf("open the sign-in page: %w", err)
			}
			waiting()
		case "TINY_SIGNIN_CREDENTIAL":
			raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
			if err != nil || len(raw) == 0 {
				return "", errors.New("the sign-in produced an unreadable credential")
			}
			return string(raw), nil
		case "TINY_SIGNIN_FAILED":
			return "", fmt.Errorf("%w: %s", errSignInEnded, strings.TrimSpace(rest))
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", errSignInEnded
}

// signInPage refuses a sign-in URL that isn't https on one of the
// agent's own sign-in hosts.
func signInPage(agent, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return errors.New("the sign-in page address isn't a plain https link")
	}
	if slices.Contains(signInPages[agent], u.Hostname()) {
		return nil
	}
	return fmt.Errorf("the sign-in page is on %s, which isn't %s's", u.Hostname(), agent)
}

// callbackPort is the loopback port a sign-in URL redirects to.
func callbackPort(raw string) (int, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return 0, fmt.Errorf("unreadable sign-in URL: %w", err)
	}
	cb, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil || cb.Port() == "" {
		return 0, errors.New("the sign-in URL has no local callback")
	}
	switch cb.Hostname() {
	case "localhost", loopback4, loopback6:
	default:
		return 0, fmt.Errorf("the sign-in calls back to %s, not this machine", cb.Hostname())
	}
	return strconv.Atoi(cb.Port())
}

// forwardPort forwards a local port to the same port in the pod, on both
// loopback families: browsers resolve "localhost" either way. It runs
// until ctx ends.
func (s *Store) forwardPort(ctx context.Context, pod string, port int) error {
	cfg := setGroupVersion(s.Kube.RESTConfig)
	rc, err := restClientFor(cfg)
	if err != nil {
		return err
	}
	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return err
	}
	req := rc.Post().Resource("pods").Namespace(s.Kube.Namespace).Name(pod).SubResource("portforward")
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, req.URL())
	stop, ready := make(chan struct{}), make(chan struct{})
	pf, err := portforward.NewOnAddresses(dialer, []string{"localhost"},
		[]string{fmt.Sprintf("%d:%d", port, port)}, stop, ready, io.Discard, io.Discard)
	if err != nil {
		return err
	}
	failed := make(chan error, 1)
	go func() { failed <- pf.ForwardPorts() }()
	select {
	case <-ready:
	case err := <-failed:
		return fmt.Errorf("port %d on this machine is busy, so the sign-in cannot come back to it: %w", port, err)
	case <-ctx.Done():
		close(stop)
		return ctx.Err()
	}
	go func() { <-ctx.Done(); close(stop) }()
	return nil
}

func (s *Store) waitRunning(ctx context.Context, name string, pulling func()) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	told := false
	for {
		pod := &corev1.Pod{}
		err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, pod)
		switch {
		case err != nil && !apierrors.IsNotFound(err):
			return err
		case err == nil && pod.Status.Phase == corev1.PodRunning:
			return nil
		case err == nil && (pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded):
			return fmt.Errorf("the sign-in pod stopped (%s)", pod.Status.Phase)
		case err == nil:
			if why := waitingReason(pod); why != "" {
				return fmt.Errorf("the sign-in pod cannot start: %s", why)
			}
			if !told && pullingImage(pod) {
				told = true
				pulling()
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("the sign-in pod did not start in five minutes")
		case <-time.After(time.Second):
		}
	}
}

// pullingImage says whether the pod is still downloading its image: the
// first sign-in on a machine fetches the whole agent image.
func pullingImage(p *corev1.Pod) bool {
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason == "ContainerCreating" {
			return true
		}
	}
	return p.Status.Phase == corev1.PodPending && len(p.Status.ContainerStatuses) == 0 && p.Spec.NodeName != ""
}

// waitingReason names a start failure that will not fix itself.
func waitingReason(p *corev1.Pod) string {
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError":
				return w.Reason + ": " + w.Message
			}
		}
	}
	return ""
}

// signInHostsAllowed refuses up front when the allow-list would block
// the login's own traffic, naming the hosts.
func (s *Store) signInHostsAllowed(ctx context.Context, agent string) error {
	eg, err := s.EgressState(ctx)
	if err != nil || eg.Mode != EgressAllowList {
		return nil //nolint:nilerr // no readable allow-list means nothing to refuse up front
	}
	if missing := missingHosts(egressproxy.NewRules(eg.Hosts), SignInHosts[agent]); len(missing) > 0 {
		return &MissingHostsError{Hosts: missing}
	}
	return nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func randSuffix() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

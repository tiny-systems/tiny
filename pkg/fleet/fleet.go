/*
Package fleet gives programs outside this module what the tiny CLI's fleet
screen uses: read a namespace's sessions and their open questions, answer
questions, pause, resume, create and delete sessions, and attach to a
session's terminal over a stream. The Tiny Systems desktop app is built on
it.

	c, err := fleet.Connect("tinybox", "agents")
	snap, err := c.Load(ctx)
	for _, r := range snap.Rows { fmt.Println(r.Glyph(), r.Name, r.Title) }

It is a thin layer over the CLI's own session code, so it behaves exactly
like the CLI. The API may change before tiny v1.
*/
package fleet

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/transcript"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Types the fleet works with. They are the CLI's own.
type (
	// Snapshot is one consistent read of a namespace: rows and questions
	// not tied to a session.
	Snapshot = sessions.Snapshot
	// Row is one session joined with its open question, if any.
	Row = sessions.Row
	// CreateOpts describes a session to start.
	CreateOpts = sessions.CreateOpts
	// TerminalSize is a terminal's width and height in cells.
	TerminalSize = sessions.TerminalSize
	// Footprint is what a session changed: branch, files, lines, outbox.
	Footprint = sessions.Footprint
	// FileChange is one changed file in a Footprint.
	FileChange = sessions.FileChange
	// Egress is a namespace's internet access: mode, fence, allow-list.
	Egress = sessions.Egress
	// Refusal is one host the allow-list turned away.
	Refusal = sessions.Refusal
	// SearchHit is a message to or from an agent that holds a search
	// (Client.SearchTranscripts).
	SearchHit = sessions.SearchHit
	// FileEntry is one item of a folder in a session's workspace
	// (Client.ListFiles).
	FileEntry = sessions.FileEntry
	// RequestView is one request as its person sees it.
	RequestView = sessions.RequestView
	// DraftView is a card waiting for the viewer on a request.
	DraftView = sessions.DraftView
	// FolderSize is how much a workspace folder holds (Client.FolderSizes).
	FolderSize = sessions.FolderSize
	// Account is one of the model gateway's Claude accounts (no value).
	Account = sessions.Account
	// Federation is the Claude Console rule a namespace signs agents in
	// with (SetFederation, FederationState). None of its IDs is a secret.
	Federation = settings.Federation
	// TranscriptChunk is part of an agent's own session log
	// (Client.ReadTranscript); feed its lines to a TranscriptLog.
	TranscriptChunk = sessions.TranscriptChunk
	// TranscriptLog turns Claude Code, Codex or Gemini CLI session-log lines into a
	// readable conversation, fed one line at a time.
	TranscriptLog = transcript.Log
	// TranscriptEntry is one item of it: a message, a reply, a step.
	TranscriptEntry = transcript.Entry
	// TranscriptUsage is how full the model's context is and what it has
	// generated (TranscriptLog.Usage).
	TranscriptUsage = transcript.Usage
	// SignInOpts are Client.SignIn's callbacks: where to open the sign-in
	// page, and which stage it is at.
	SignInOpts = sessions.SignInOpts
	// SignInStep is a stage of Client.SignIn.
	SignInStep = sessions.SignInStep
	// MissingHostsError is Client.SignIn refusing because the allow-list
	// would block the login; Hosts are what to allow.
	MissingHostsError = sessions.MissingHostsError
)

// Egress modes, as Egress.Mode reports them and SetEgressMode takes them.
const (
	EgressOpen      = sessions.EgressOpen
	EgressFenced    = sessions.EgressFenced
	EgressAllowList = sessions.EgressAllowList
)

// SignIn stages.
const (
	SignInStarting    = sessions.SignInStarting
	SignInDownloading = sessions.SignInDownloading
	SignInWaiting     = sessions.SignInWaiting
)

// ErrNoProxy means the allow-list proxy is not running, so there are no
// refusals to read.
var ErrNoProxy = sessions.ErrNoProxy

// ErrDelivered is a queued message that already went to the agent, so it
// can no longer be taken back (Client.Unqueue, Client.SendQueuedNow).
var ErrDelivered = sessions.ErrDelivered

// ErrQueueUnsupported is a cluster too old to hold a message for later
// (Client.QueueText); the message went at once.
var ErrQueueUnsupported = sessions.ErrQueueUnsupported

// ErrAccountsNeedGateway: extra accounts need the key kept out of helpers.
var ErrAccountsNeedGateway = sessions.ErrAccountsNeedGateway

// ErrScheduleUnsupported is a cluster too old for schedules
// (Client.AddSchedule).
var ErrScheduleUnsupported = sessions.ErrScheduleUnsupported

// MCPCallbackPort is where a session's agent waits for the browser after
// signing in to its i-th MCP server.
func MCPCallbackPort(i int) int { return sessions.MCPCallbackPort(i) }

// ShellContainer is the container to name in ShellStream when the shell
// runs in the inspection pod EnsureShellPod starts.
const ShellContainer = sessions.ShellContainer

// Client acts on one namespace of one cluster, with the caller's own
// kubeconfig credentials. Its methods are the CLI's: Load, Answer, Pause,
// Resume, Create, Delete, AttachStream, ShellStream, Footprint, FilePatch,
// UploadFile, PullTree, SignIn and the rest of the session store.
type Client struct {
	*sessions.Store
}

// Connect builds a client for a kubeconfig context and namespace. An empty
// context means the kubeconfig's current one.
func Connect(kubeContext, namespace string) (*Client, error) {
	k, err := kube.NewClient(kube.Options{Context: kubeContext, Namespace: namespace})
	if err != nil {
		return nil, err
	}
	return &Client{Store: &sessions.Store{Kube: k}}, nil
}

// WorkspaceSummary is what a helper's project holds; see Client.SummarizeWorkspace.
type WorkspaceSummary = sessions.WorkspaceSummary

// WorkspacePath is the absolute path in a session's container of a
// folder or file under /workspace ("repo/src/main.go"), refused outside
// the folders ListFiles may browse (project, uploads, outbox).
func WorkspacePath(rel string) (string, error) { return sessions.WorkspacePath(rel) }

// CopyWorkspace streams a session's workspace (project, .git, uncommitted
// changes, conversation, outbox) from one fleet's pod into a waiting
// handoff session's pod in another, never onto this computer's disk. The
// source garden's sign-ins stay behind. progress gets bytes copied.
func CopyWorkspace(ctx context.Context, from *Client, fromPod string, to *Client, toPod string,
	progress func(n int64)) error {
	return sessions.CopyWorkspace(ctx, from.Store, fromPod, to.Store, toPod, progress)
}

// SetVersion pins the agent images new sessions use to a tiny release
// ("0.17.0" or "v0.17.0") and records the caller's version. Anything that
// isn't a release version leaves the images on "main". Process-wide; call
// once before creating sessions.
func SetVersion(version string) { workload.SetDefaultImageTag(version) }

// CopyAgentCredentials copies the agent credentials Secret (the Claude,
// Codex and Gemini sign-ins `tiny setup` stores) from one fleet to another, creating
// or replacing it there. The values go cluster to cluster through this
// process and are never returned.
func CopyAgentCredentials(ctx context.Context, from, to *Client) error {
	src := &corev1.Secret{}
	srcKey := client.ObjectKey{Namespace: from.Kube.Namespace, Name: workload.AgentEnvSecret}
	if err := from.Kube.Client.Get(ctx, srcKey, src); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%s has no agent credentials to copy", from.Kube.Namespace)
		}
		return err
	}
	dst := &corev1.Secret{}
	err := to.Kube.Client.Get(ctx, client.ObjectKey{Namespace: to.Kube.Namespace, Name: workload.AgentEnvSecret}, dst)
	if apierrors.IsNotFound(err) {
		return to.Kube.Client.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: to.Kube.Namespace, Name: workload.AgentEnvSecret},
			Data:       src.Data,
		})
	}
	if err != nil {
		return err
	}
	dst.Data = src.Data
	return to.Kube.Client.Update(ctx, dst)
}

// Package cli is the tiny CLI: coding-agent sessions as Kubernetes workloads.
//
// The whole surface:
//
//	tiny new "task"   start a session (installs the runtime on first contact)
//	tiny run -- cmd   run one command in a confined session, exit with its code
//	tiny              the fleet screen — who runs, who needs you
//	tiny init         install/upgrade the runtime explicitly (CI, platform habits)
//	tiny upgrade      update this binary
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Persistent target selection. Every mutating command resolves the cluster
// it acts on through these, and confirms before touching it — the wrong
// kubeconfig context is the classic footgun, so the target is always shown
// and (unless --yes) confirmed.
// binaryName is the command's own name — the same "tiny" the release
// archives carry, distinct from the defaultNamespace that happens to match.
const binaryName = "tiny"

var (
	cliVersion    string
	flagContext   string
	flagProfile   string
	flagNamespace string
	flagYes       bool
)

// defaultNamespace is where sessions live unless told otherwise.
const defaultNamespace = "tiny"

// Execute runs the CLI.
func Execute(version string) error {
	cliVersion = version
	workload.SetDefaultImageTag(version)
	runtimeinstall.SetVersion(version)
	// client-go logs unhandled stream errors straight to stderr — over the
	// TUI. Errors we care about come back through our own calls.
	klog.SetLogger(logr.Discard())
	root := &cobra.Command{
		Use:   binaryName,
		Short: "Coding-agent sessions on your own Kubernetes",
		Long: `tiny — coding-agent sessions as Kubernetes workloads.

Start a session with a task; it runs as a pod with a persistent workspace
and keeps working when you disconnect. When the agent needs a decision, its
row lights up — answer from the fleet screen, or from anywhere with kubectl.
Your cluster, your keys, your repos.`,
		Version:      version,
		SilenceUsage: true,
		// Errors are printed below, except a command's exit code, which
		// tiny run passes through silently.
		SilenceErrors: true,
		// Bare tiny is the fleet screen. Every start picks the target —
		// namespaces separate groups of agents, and which group you are
		// looking at is a per-launch choice. Enter-enter keeps yesterday's.
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := pickEveryStart(); err != nil {
				return err
			}
			return runSessionsTUI(cmd.Context())
		},
	}

	// Installed by krew as the tiny-agents plugin, the binary is
	// kubectl-tiny_agents and runs as `kubectl tiny-agents`: help and
	// usage should say so.
	if name := pluginDisplayName(os.Args[0]); name != "" {
		root.Annotations = map[string]string{cobra.CommandDisplayNameAnnotation: name}
	}

	root.PersistentFlags().StringVar(&flagContext, "context", "", "kubeconfig context override (first run pins it; edit the config file to change)")
	root.PersistentFlags().StringVarP(&flagNamespace, "namespace", "n", "", "namespace override (default: pinned, else \"tiny\")")
	root.PersistentFlags().BoolVarP(&flagYes, "yes", "y", false, "skip the target confirmation prompt (for CI)")
	root.PersistentFlags().StringVarP(&flagProfile, "profile", "p", "", "named target, as listed by tiny profile list (e.g. work, home)")

	root.AddCommand(
		newNewCmd(),
		newRunCmd(),
		newShellCmd(),
		newAnswerCmd(),
		newSetupCmd(),
		newInitCmd(),
		newDeliverCmd(),
		newAttachCmd(),
		newDiffCmd(),
		newQuestionsCmd(),
		newShowCmd(),
		newPauseCmd(), newRenameCmd(), newIdleSleepCmd(),
		newResumeCmd(),
		newRmCmd(),
		newEgressCmd(),
		newGatewayCmd(),
		newFederationCmd(),
		newSandboxCmd(),
		newMCPCmd(),
		newHandoffCmd(),
		newPullCmd(),
		newProfileCmd(),
		newBroadcastCmd(),
		newExportCmd(),
		newUpgradeCmd(),
		newPlaybookCmd(),
		newChannelCmd(),
		newCollabCmd(), newRequestsCmd(), newRequestCmd(),
		newMemberCmd(),
	)
	err := root.Execute()
	var exit ExitError
	if err != nil && !errors.As(err, &exit) {
		fmt.Fprintln(os.Stderr, "Error:", err)
	}
	return err
}

// pluginDisplayName turns a kubectl plugin binary name (kubectl-tiny_agents)
// into how it is invoked (kubectl tiny-agents); any other name gives "".
func pluginDisplayName(argv0 string) string {
	base := strings.TrimSuffix(filepath.Base(argv0), ".exe")
	if !strings.HasPrefix(base, "kubectl-") {
		return ""
	}
	return "kubectl " + strings.ReplaceAll(strings.TrimPrefix(base, "kubectl-"), "_", "-")
}

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Install or upgrade the session runtime on the target cluster",
		Long: "Installs the two CRDs, the sidecar's ServiceAccount and its admission policy — no pods, since there\n" +
			"is no operator and no manager. tiny new does this on first contact anyway; init\n" +
			"is for those who want setup as its own explicit, reviewable step. The person who runs it is\n" +
			"recorded as the greenhouse's owner and the command prints who; others get a member key\n" +
			"(tiny member add).",
		RunE: func(cmd *cobra.Command, _ []string) error {
			k, err := sessionKube()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 120*time.Second)
			defer cancel()
			if err := confirmTarget(runtimeinstall.ConfirmPrompt); err != nil {
				return err
			}
			if err := applyRuntime(ctx, k); err != nil {
				return err
			}
			if err := initNamespace(ctx, newStore(k)); err != nil {
				return err
			}
			fmt.Println("  ✓ runtime installed")
			fmt.Printf("  start a session:  tiny new \"your task\" -n %s\n", k.Namespace)
			return nil
		},
	}
}

// initNamespace is what tiny init does in the namespace once the runtime
// is applied. Same namespace defaults tiny new applies on first contact:
// init is the explicit, reviewable path to the same state, so it must not
// leave a namespace less contained than the implicit one does.
func initNamespace(ctx context.Context, store *sessions.Store) error {
	if err := store.EnsureNamespaceDefaults(ctx); err != nil {
		fmt.Printf("  ! egress policy not applied: %v\n", err)
	}
	printOwner(ctx, store)
	// The sidecar this release's helpers run: a member's may run no other.
	if err := store.RecordHelperSidecar(ctx); err != nil {
		return err
	}
	// Labelled once its switchboard exists: the member sandbox binds here.
	if err := store.MarkGreenhouse(ctx); err != nil {
		return err
	}
	// Add-ons already switched on get this CLI's spec for them — the only
	// upgrade path, since nothing runs to do it later.
	if err := store.ReapplyAddons(ctx); err != nil {
		fmt.Printf("  ! add-ons not re-applied: %v\n", err)
	} else {
		fmt.Println("  ✓ add-ons match the switchboard")
	}
	return nil
}

// printOwner records the greenhouse's owner (see Store.EnsureOwner) and
// says who it is, or why it isn't recorded.
func printOwner(ctx context.Context, store *sessions.Store) {
	owner, err := store.EnsureOwner(ctx)
	if err != nil {
		fmt.Printf("  ! owner not recorded: %v\n", err)
		return
	}
	fmt.Printf("  ✓ owner: %s\n", owner)
}

// targetContext returns the context to act on — the pinned one.
func targetContext() string {
	ctxName, _, err := resolveTarget()
	if err != nil {
		return ""
	}
	return ctxName
}

// confirmTarget prints the exact context + namespace a mutating command is
// about to touch and requires a y/N (skipped with --yes).
func confirmTarget(action string) error {
	ctx := targetContext()
	if ctx == "" {
		return fmt.Errorf("no kubeconfig context found — is kubectl configured? (set one with --context)")
	}
	_, ns, _ := resolveTarget()
	fmt.Printf("\n  %s\n", action)
	fmt.Printf("    context   %s\n", ctx)
	fmt.Printf("    namespace %s\n\n", ns)
	if flagYes {
		return nil
	}
	fmt.Print("  Continue? [y/N] ")
	reader := bufio.NewReader(os.Stdin)
	answer, _ := reader.ReadString('\n')
	if !confirmed(answer) {
		return fmt.Errorf("aborted")
	}
	return nil
}

// newStore builds the session store every command shares, carrying the
// build stamp and the profile the target resolved through.
func newStore(k *kube.Client) *sessions.Store {
	// The profile name is shown only when it actually chose the target —
	// an explicit --context overrides it, and the label must not claim
	// otherwise.
	profile := flagProfile
	if flagContext != "" {
		profile = ""
	}
	return &sessions.Store{Kube: k, Version: cliVersion, Profile: profile}
}

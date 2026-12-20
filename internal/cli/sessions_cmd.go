package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/sessions"
)

// The session-runtime commands: the product's new front door.
//
//	tiny new "fix the flaky test"   start a session (installs the runtime on
//	                                first contact, one confirm)
//	tiny sessions                   the fleet screen: ✳ needs-you rows,
//	                                attach, answer, start, delete

// confirmStart names the target and asks once before a session is created.
// Default is yes — the pinned profile is almost always right — and -y or a
// non-interactive stdin skips it entirely, so scripts are unaffected.
func confirmStart(k *kube.Client) error {
	if flagYes || !stdinIsTTY() {
		return nil
	}
	line := "context " + k.ContextName + " · namespace " + k.Namespace
	if flagProfile != "" {
		line += " · profile " + flagProfile
	}
	fmt.Printf("  → %s\n", line)
	fmt.Print("  Start the session here? [Y/n] ")
	r := bufio.NewReader(os.Stdin)
	ans, _ := r.ReadString('\n')
	ans = strings.ToLower(strings.TrimSpace(ans))
	if ans == "n" || ans == "no" {
		return fmt.Errorf("aborted — pick another target with -p <profile> or --context")
	}
	return nil
}

func sessionKube() (*kube.Client, error) {
	ctxName, ns, err := resolveTarget()
	if err != nil {
		return nil, err
	}
	return kube.NewClient(kube.Options{
		Context:   ctxName,
		Namespace: ns,
	})
}

// ensureRuntime installs CRDs + manager when absent. One confirmed touch;
// re-running is a server-side-apply no-op, so it doubles as upgrade.
func ensureRuntime(ctx context.Context, k *kube.Client) error {
	installed := false
	if !runtimeinstall.Installed(ctx, k) {
		if err := confirmTarget(runtimeinstall.ConfirmPrompt); err != nil {
			return err
		}
		if err := runtimeinstall.Apply(ctx, k.RESTConfig, k.Namespace); err != nil {
			return err
		}
		fmt.Println("  ✓ runtime installed")
		installed = true
	}
	// The CRDs are cluster-scoped, so an installed cluster tells us nothing
	// about THIS namespace: a second team's namespace still arrives with no
	// switchboard and needs its defaults.
	// A runtime older than this binary silently drops newer spec fields.
	// Creates refuse that on their own; say it here first, once, so the
	// fix is known before anything is attempted.
	if missing := runtimeinstall.MissingFields(ctx, k); len(missing) > 0 {
		fmt.Printf("  ! the tiny runtime on this cluster is older than this CLI (it lacks %s): run `tiny init` to upgrade it\n", strings.Join(missing, ", "))
	}
	store := newStore(k)
	if err := store.EnsureNamespaceDefaults(ctx); err != nil {
		// A namespace that cannot hold a NetworkPolicy is still a namespace
		// that should run sessions. Say so and carry on.
		fmt.Printf("  ! egress policy not applied: %v\n", err)
	}
	// Whoever installs the runtime here owns the greenhouse, as with
	// tiny init; an installed one already has its owner (or gets it at
	// its next tiny init).
	if installed {
		printOwner(ctx, store)
		if err := store.RecordHelperSidecar(ctx); err != nil {
			return err
		}
		if err := store.MarkGreenhouse(ctx); err != nil {
			return err
		}
	}
	return nil
}

func newNewCmd() *cobra.Command {
	var name, repo, dir, image, cpu, memory, agent, model string
	var user int64
	var unconfined bool
	var runtimeClass string
	var channel string
	var noAttachHint bool
	var idleSleep string
	var owner string
	var headless bool
	var mcpSkip []string
	cmd := &cobra.Command{
		Use:   "new [task]",
		Short: "Start a coding-agent session on the cluster",
		Long: "Start a session: the task becomes a Session object, the controller runs it as a pod\n" +
			"with a persistent workspace, and it keeps working when you disconnect. Installs the\n" +
			"runtime on first contact (asks once).\n\n" +
			"Without a task the session boots idle and you are attached straight into the\n" +
			"agent's terminal — talk to it like a local one, detach with ctrl-q d.\n\n" +
			"--repo clones from git; --dir ships a local folder as it stands, uncommitted\n" +
			"changes and .git included — the way to move work to a cluster that cannot\n" +
			"reach your git remote, or that is not pushed anywhere yet.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			task := strings.TrimSpace(strings.Join(args, " "))
			sleepAfter, err := parseIdleSleep(idleSleep)
			if err != nil {
				return err
			}
			if dir != "" && repo != "" {
				return fmt.Errorf("--dir and --repo both name a workspace source; pick one")
			}
			if dir != "" {
				abs, aerr := filepath.Abs(dir)
				if aerr != nil {
					return aerr
				}
				if st, serr := os.Stat(abs); serr != nil || !st.IsDir() {
					return fmt.Errorf("--dir %s is not a directory", dir)
				}
				dir = abs
			}
			k, err := sessionKube()
			if err != nil {
				return err
			}
			// Name the target before creating anything: tiny new uses the
			// pinned profile silently, and a session on the wrong cluster is
			// easy to start when you have forgotten which one is pinned.
			if err := confirmStart(k); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			if err := ensureRuntime(ctx, k); err != nil {
				return err
			}
			store := newStore(k)
			allowHosts, err := offerAgentHosts(ctx, store, agent)
			if err != nil {
				return err
			}
			se, err := store.Create(ctx, sessions.CreateOpts{
				Name: name, Task: task, Repo: repo,
				Image: image, Agent: agent, Model: model,
				CPU: cpu, Memory: memory, User: user, Unconfined: unconfined, RuntimeClass: runtimeClass,
				IdleSleep: sleepAfter, AllowHosts: allowHosts, Channel: channel, Owner: owner, Headless: headless, MCPSkip: mcpSkip,
				// A shipped folder arrives after the pod starts, so the
				// entrypoint must wait for it instead of starting the agent
				// on an empty workspace.
				Handoff: dir != "",
			})
			if err != nil {
				return err
			}
			fmt.Printf("  ◌ session %s created on %s\n", se.Name, store.Target())
			pod, err := waitForSession(ctx, store, se.Name)
			if err != nil {
				return err
			}
			if dir != "" {
				fmt.Printf("  ◌ shipping %s\n", dir)
				var files int
				if err := store.PushTree(ctx, pod, "/workspace/repo", dir, func(string) { files++ }); err != nil {
					return err
				}
				if err := store.MarkHandoffComplete(ctx, pod); err != nil {
					return err
				}
				fmt.Printf("  ✓ %d files landed in /workspace/repo\n", files)
			}
			if task == "" {
				fmt.Println("  attaching — detach with ctrl-q d")
				return store.Attach(cmd.Context(), se.Name, pod)
			}
			if !noAttachHint && headless {
				fmt.Printf("    runs once and finishes; watch it:  tiny\n")
			} else if !noAttachHint {
				fmt.Printf("    watch and answer:  tiny\n")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "session name (generated when omitted)")
	cmd.Flags().StringVar(&repo, "repo", "", "git URL cloned into the workspace")
	cmd.Flags().StringVar(&dir, "dir", "", "local folder shipped into the workspace as it stands (uncommitted changes and .git included)")
	cmd.Flags().StringVar(&image, "image", "", "session image — any glibc-based image with git (golang:1.26, your dev image); default: the tiny agent image")
	cmd.Flags().StringVar(&agent, "agent", "", "coding agent to run: claude (default), codex or gemini")
	cmd.Flags().StringVar(&model, "model", "", "model override for the agent (claude --model / codex -m / gemini -m)")
	cmd.Flags().StringVar(&cpu, "cpu", "", "CPU request (e.g. 2, 500m)")
	cmd.Flags().StringVar(&memory, "memory", "", "memory request and limit (e.g. 4Gi)")
	cmd.Flags().Int64Var(&user, "user", 0, "uid to run as, for images wired to a specific user (buildah: 1000)")
	cmd.Flags().StringVar(&channel, "channel", "", "start the helper in this channel: it is labeled with it and starts from the channel's topic (see tiny channel)")
	cmd.Flags().StringSliceVar(&mcpSkip, "mcp-skip", nil, "leave out one of the MCP servers every helper here starts with (tiny mcp); repeatable")
	cmd.Flags().BoolVar(&headless, "headless", false, "run the task once as one turn of claude -p and finish (no attaching or messages; a Claude plan's API credit pays for it)")
	cmd.Flags().StringVar(&owner, "owner", "", "start the session as this owner (for trying two people on one machine)")
	_ = cmd.Flags().MarkHidden("owner")
	cmd.Flags().StringVar(&runtimeClass, "runtime-class", "", "run the session under a sandboxed runtime the cluster provides, e.g. gvisor or kata (the RuntimeClass must exist); default: the namespace sandbox (tiny sandbox), none to opt out")
	cmd.Flags().BoolVar(&unconfined, "unconfined", false, "lift the seccomp/capability hardening — for rootless buildah and podman, which need user namespaces")
	cmd.Flags().BoolVar(&noAttachHint, "quiet", false, "skip the follow-up hint")
	cmd.Flags().StringVar(&idleSleep, "idle-sleep", "", "sleep after waiting this long for a message (e.g. 30m, 2h; off never sleeps); default 30m. A message wakes it")
	return cmd
}

// runSessionsTUI is also what bare `tiny` runs.
func runSessionsTUI(parent context.Context) error {
	k, err := sessionKube()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := ensureRuntime(ctx, k); err != nil {
		return err
	}
	store := newStore(k)
	_, err = tea.NewProgram(sessions.NewModel(store), tea.WithAltScreen()).Run()
	return err
}

// applyRuntime is init's unconditional install/upgrade.
func applyRuntime(ctx context.Context, k *kube.Client) error {
	return runtimeinstall.Apply(ctx, k.RESTConfig, k.Namespace)
}

func newShellCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "shell <session>",
		Short: "Open a shell on a session's workspace (works on finished sessions too)",
		Long: "Starts a small inspection pod mounting the session's persistent workspace and\n" +
			"drops you into it. The agent is not disturbed; finished sessions work too —\n" +
			"their workspace outlives their pod. The pod is removed when you exit.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := sessionKube()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
			defer cancel()
			store := newStore(k)
			fmt.Println("  ◌ starting inspection shell…")
			pod, err := store.EnsureShellPod(ctx, args[0])
			if err != nil {
				return err
			}
			c := exec.Command("kubectl", "exec", "-it", "-n", k.Namespace, pod, "--", "bash")
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			runErr := c.Run()
			// Best effort cleanup; the 12h self-reap covers the rest.
			cleanupCtx, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel2()
			_ = store.DeleteShellPod(cleanupCtx, args[0])
			return runErr
		},
	}
}

// offerAgentHosts asks before a session whose agent the allow-list would
// cut off: allow the hosts it needs, or stop here instead of starting a
// session that stalls at its own sign-in. --yes allows them.
func offerAgentHosts(ctx context.Context, store *sessions.Store, agent string) (bool, error) {
	missing := store.MissingAgentHosts(ctx, agent)
	if len(missing) == 0 {
		return false, nil
	}
	if agent == "" {
		agent = "claude"
	}
	fmt.Printf("  ! this namespace's allow-list refuses what a %s session needs:\n", agent)
	for _, h := range missing {
		fmt.Printf("      %s\n", h)
	}
	if !flagYes {
		fmt.Print("  Allow them for every session in this namespace? [y/N] ")
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if !confirmed(answer) {
			return false, fmt.Errorf("not started: allow %s first (tiny egress allow <host>)", strings.Join(missing, ", "))
		}
	}
	fmt.Println("  ◌ allowing them; the proxy picks the list up within a minute or so")
	return true, nil
}

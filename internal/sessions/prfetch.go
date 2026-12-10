package sessions

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// PR names a GitHub pull request.
type PR struct {
	Owner, Repo string
	Number      int
}

func (p PR) String() string { return fmt.Sprintf("%s/%s#%d", p.Owner, p.Repo, p.Number) }

var (
	prShort = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100})#([1-9][0-9]{0,9})$`)
	prURL   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100})/pull/([1-9][0-9]{0,9})(/.*)?$`)
)

// ParsePR accepts owner/repo#N and https://github.com/owner/repo/pull/N.
func ParsePR(input string) (PR, error) {
	in := strings.TrimSpace(input)
	m := prShort.FindStringSubmatch(in)
	if m == nil {
		m = prURL.FindStringSubmatch(in)
	}
	if m == nil {
		return PR{}, fmt.Errorf("%q isn't a pull request: use owner/repo#123 or https://github.com/owner/repo/pull/123", input)
	}
	n, _ := strconv.Atoi(m[3])
	return PR{Owner: m[1], Repo: m[2], Number: n}, nil
}

// cloneURL is where a PR's repository is fetched from; tests point it at
// a local fixture.
var cloneURL = func(pr PR) string { return "https://github.com/" + pr.Owner + "/" + pr.Repo }

// gitEnv keeps git from ever waiting for a password: a run starts from an
// approval card, often with nobody at a terminal.
func gitEnv() []string {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "GIT_ASKPASS=", "SSH_ASKPASS=")
	// A git config that rewrites https to ssh would ask for a passphrase
	// or a host key on the terminal; BatchMode refuses instead.
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	return env
}

// fetchPR is FetchPR, replaceable in tests that don't need git.
var fetchPR = FetchPR

// FetchPR checks out a PR's head into dir with the person's own git
// access, and returns the repository's default branch, which the PR is
// reviewed against.
func FetchPR(ctx context.Context, pr PR, dir string) (string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = gitEnv()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		if err != nil {
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			return "", fmt.Errorf("couldn't fetch PR %s with your git access: %s", pr, strings.TrimSpace(lines[len(lines)-1]))
		}
		return strings.TrimSpace(out.String()), nil
	}
	if _, err := run("-c", "credential.interactive=never", "clone", "-q", "--filter=blob:none", "--no-checkout", cloneURL(pr), dir); err != nil {
		return "", err
	}
	branch := fmt.Sprintf("tiny-pr-%d", pr.Number)
	if _, err := run("-C", dir, "fetch", "-q", "origin", fmt.Sprintf("pull/%d/head:%s", pr.Number, branch)); err != nil {
		return "", err
	}
	if _, err := run("-C", dir, "checkout", "-q", branch); err != nil {
		return "", err
	}
	head, err := run("-C", dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(head, "origin/"), nil
}

// ReachPR checks, without cloning, that the person's git access can see a
// PR: the repository answers and has the pull request. Check runs it so a
// private repo or a wrong number fails before anything starts.
func ReachPR(ctx context.Context, pr PR) error {
	ref := fmt.Sprintf("refs/pull/%d/head", pr.Number)
	cmd := exec.CommandContext(ctx, "git", "-c", "credential.interactive=never", "ls-remote", cloneURL(pr), ref)
	cmd.Env = gitEnv()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(errOut.String()+"\n"+err.Error()), "\n")
		return fmt.Errorf("couldn't reach PR %s with your git access: %s", pr, strings.TrimSpace(lines[0]))
	}
	if !strings.Contains(out.String(), ref) {
		return fmt.Errorf("%s/%s has no pull request #%d", pr.Owner, pr.Repo, pr.Number)
	}
	return nil
}

package sessions

import (
	"fmt"
	"strconv"
	"strings"
)

// describeCreateSession says, in plain words, what allowing a card that
// starts a helper does: everything internal/actions would set on it,
// with the answerer's key.
func describeCreateSession(p map[string]string) (string, error) {
	task := strings.TrimSpace(p["task"])
	if task == "" {
		return "", fmt.Errorf("it names no task for the new helper")
	}
	var b strings.Builder
	b.WriteString("Start a new helper")
	if name := p["name"]; name != "" {
		fmt.Fprintf(&b, " named %s", name)
	}
	b.WriteString(" with your key. It will work on:\n\n" + task + "\n")
	// What actions.createSession sets past task and name: the same
	// fields as the new-helper form (formLabels), in its order.
	for i, param := range formLabels[2:] {
		if v := p[param]; v != "" {
			fmt.Fprintf(&b, createSays[i], v)
		}
	}
	if uid, err := strconv.ParseInt(p["user"], 10, 64); err == nil && uid > 0 {
		fmt.Fprintf(&b, "\nIt runs as account number %d inside its box, not the usual one.", uid)
	}
	return b.String(), nil
}

// createSays words each of formLabels[2:] (repo, image, agent, model,
// cpu, memory) on a card that starts a helper.
var createSays = []string{
	"\nIt starts from the code at %s.",
	"\nIt runs %s instead of the greenhouse's usual helper.",
	"\nAssistant: %s.",
	"\nModel: %s.",
	"\nProcessors: %s.",
	"\nMemory: %s.",
}

// describeExposePort says what allowing a card that opens a helper's
// port does.
func describeExposePort(p map[string]string) (string, error) {
	port, err := strconv.ParseInt(p["port"], 10, 32)
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("port %q is not a port", p["port"])
	}
	helper := p["session"]
	if helper == "" {
		helper = p["name"] // cards from before the session param
	}
	if helper == "" {
		return "", fmt.Errorf("it names no helper")
	}
	return fmt.Sprintf("Let every helper and app in the greenhouse reach helper %s on port %d.",
		helper, port), nil
}

// featureMinio is the shared file store, the one feature a card turns on.
const featureMinio = "minio"

// describeEnableFeature says what allowing a card that turns a greenhouse
// feature on does.
func describeEnableFeature(feature string) (string, error) {
	if feature != featureMinio {
		return "", fmt.Errorf("unknown feature %q", feature)
	}
	return "Turn on the shared file store for the whole greenhouse, for everyone's helpers. " +
		"This changes a greenhouse setting.", nil
}

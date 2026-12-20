/*
Package roles names the two roles a greenhouse has: its owner, who runs
tiny init and may change anything, and members, who hold a key that can
work with their own helpers but not change the greenhouse.

A member is recognised by the name of their key alone: a ServiceAccount
tiny-member-<name> in the greenhouse's namespace. Every other identity
(the owner, other admins, runners, controllers) is not a member and keeps
full power, so a wrongly recorded owner can't lock anyone out.
*/
package roles

import (
	"errors"
	"regexp"
	"strings"
)

const (
	// MemberPrefix starts every member's ServiceAccount name.
	MemberPrefix = "tiny-member-"
	// MemberRole is the namespaced Role every member is bound to.
	MemberRole = "tiny-member"
	// MemberLabel marks a member's ServiceAccount and binding; its value
	// is the person's name.
	MemberLabel = "tinysystems.io/member"
)

// serviceAccountPrefix starts every service account's username.
const serviceAccountPrefix = "system:serviceaccount:"

// MemberUsername is the username the API server gives a member's key.
func MemberUsername(namespace, name string) string {
	return serviceAccountPrefix + namespace + ":" + MemberPrefix + name
}

// MemberName returns the person's name behind a member's username.
func MemberName(username string) (string, bool) {
	rest, ok := strings.CutPrefix(username, serviceAccountPrefix)
	if !ok {
		return "", false
	}
	ns, sa, ok := strings.Cut(rest, ":")
	if !ok || ns == "" || strings.Contains(sa, ":") {
		return "", false
	}
	name, ok := strings.CutPrefix(sa, MemberPrefix)
	if !ok || name == "" {
		return "", false
	}
	return name, true
}

// IsMember reports whether username is a member's key.
func IsMember(username string) bool {
	_, ok := MemberName(username)
	return ok
}

var memberName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// ValidMemberName refuses a name that can't be a member's: it becomes part
// of a ServiceAccount name and starts every helper of hers
// (HelperPrefix). Single dashes only, so one person's start is never
// another's; and no "agent" between dashes, which helper names can't hold.
func ValidMemberName(name string) error {
	if len(name) > 30 || !memberName.MatchString(name) {
		return errors.New("a person's name here is lowercase letters, digits and dashes, at most 30")
	}
	if strings.Contains("-"+name+"-", "-agent-") {
		return errors.New("a person's name here can't hold the word agent between dashes")
	}
	return nil
}

var anyMemberName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`)

// ValidExistingMemberName refuses only what was never a member's name, by
// the looser rule keys were once given under (double and trailing dashes,
// the word agent). It is for taking a key back, never for giving one: a
// key given under an older release must stay revocable.
func ValidExistingMemberName(name string) error {
	if !anyMemberName.MatchString(name) {
		return errors.New("a person's name here is lowercase letters, digits and dashes, at most 30")
	}
	return nil
}

// HelperPrefix starts the name of every helper a member starts: the
// greenhouse lets her start, and work on, helpers named so and no others,
// and lets nobody else start one.
func HelperPrefix(member string) string { return "m-" + member + "--" }

package requests

import (
	"reflect"
	"strings"
	"testing"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

func opener() DraftParams {
	return DraftParams{
		Session: "po", To: "dev", Kind: agentsv1.RequestBug, Title: "login loops",
		Drafts: []Draft{
			{Label: "Report it", Intent: agentsv1.IntentComment, Text: "login loops on Safari"},
			{Label: "Propose a fix", Intent: agentsv1.IntentPropose, Text: "clear the cookie"},
		},
		Suggested: "Report it",
	}
}

func TestDraftParamsRoundTrip(t *testing.T) {
	for _, p := range []DraftParams{
		opener(),
		{Request: "r-1", Session: "dev", Proposal: "m2", Suggested: "Accept",
			Drafts: []Draft{{Label: "Accept", Intent: agentsv1.IntentAccept, Text: "ok"},
				{Label: "Deliver", Intent: agentsv1.IntentDeliver, Text: "done", Link: "https://example.com/pr/2"}}},
	} {
		got, err := DraftParamsFrom(p.Map())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, p) {
			t.Fatalf("round trip:\n got %+v\nwant %+v", got, p)
		}
	}
}

func TestDraftParamsRefusals(t *testing.T) {
	cases := map[string]func(p *DraftParams){
		"session":         func(p *DraftParams) { p.Session = "" },
		"at least one":    func(p *DraftParams) { p.Drafts = nil },
		"at most":         func(p *DraftParams) { p.Drafts = append(p.Drafts, p.Drafts[0], p.Drafts[0], p.Drafts[0]) },
		"twice":           func(p *DraftParams) { p.Drafts[1].Label = p.Drafts[0].Label },
		"suggested":       func(p *DraftParams) { p.Suggested = "nope" },
		"reserved":        func(p *DraftParams) { p.Drafts[1].Label = DontSend },
		"unknown intent":  func(p *DraftParams) { p.Drafts[0].Intent = "shout" },
		"text":            func(p *DraftParams) { p.Drafts[0].Text = " " },
		"to":              func(p *DraftParams) { p.To = "" },
		"title":           func(p *DraftParams) { p.Title = "" },
		"kind":            func(p *DraftParams) { p.Kind = "chore" },
		"200 characters":  func(p *DraftParams) { p.Title = strings.Repeat("x", 201) },
		"needs no title":  func(p *DraftParams) { p.Request = "r-1" },
		"label is empty":  func(p *DraftParams) { p.Drafts[0].Label = "" },
		"4000 characters": func(p *DraftParams) { p.Drafts[0].Text = strings.Repeat("x", 4001) },
	}
	for want, mutate := range cases {
		p := opener()
		mutate(&p)
		if _, err := DraftParamsFrom(p.Map()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", want, err)
		}
	}
	if _, err := DraftParamsFrom(map[string]string{"session": "po", "drafts": "{"}); err == nil {
		t.Error("broken drafts JSON accepted")
	}
}

func TestPick(t *testing.T) {
	p := opener()
	cases := []struct {
		answer, chosen, text string
		intent               agentsv1.Intent
		send                 bool
	}{
		{answer: DontSend},
		{answer: agentsv1.AnswerDeny},
		{answer: "Propose a fix", chosen: "Propose a fix", intent: agentsv1.IntentPropose, text: "clear the cookie", send: true},
		{answer: agentsv1.AnswerAllow, chosen: "Report it", intent: agentsv1.IntentComment, text: "login loops on Safari", send: true},
		{answer: "it loops on Firefox too", chosen: Edited, intent: agentsv1.IntentComment, text: "it loops on Firefox too", send: true},
	}
	for _, c := range cases {
		d, chosen, send := p.Pick(c.answer)
		if send != c.send || chosen != c.chosen || (send && (d.Intent != c.intent || d.Text != c.text)) {
			t.Errorf("%q: got %+v %q %v", c.answer, d, chosen, send)
		}
	}
}

func TestCheckRejectsReservedLabels(t *testing.T) {
	for _, l := range []string{"Yes", "ALLOW", "deny"} {
		p := opener()
		p.Drafts[1].Label = l
		if _, err := DraftParamsFrom(p.Map()); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("%s: err = %v", l, err)
		}
	}
}

func TestPickPrefersExactLabel(t *testing.T) {
	p := opener()
	p.Drafts[1].Label = "yes" // bypasses check on purpose
	d, chosen, send := p.Pick("yes")
	if !send || chosen != "yes" || d.Text != "clear the cookie" {
		t.Fatalf("got %+v %q %v", d, chosen, send)
	}
	if d, _, _ := p.Pick("allow"); d.Text != "login loops on Safari" {
		t.Fatalf("allow should still pick the suggested draft, got %+v", d)
	}
}

func TestCheckRejectsUnsafeLabelsAndLinks(t *testing.T) {
	for _, label := range []string{"a\nb", "[x]", "x]", "tab\there"} {
		p := opener()
		p.Drafts[0].Label = label
		p.Suggested = label
		if err := p.check(); err == nil {
			t.Errorf("label %q was accepted", label)
		}
	}
	for _, link := range []string{"http://x y", "http://x\n"} {
		p := opener()
		p.Drafts[0].Link = link
		if err := p.check(); err == nil {
			t.Errorf("link %q was accepted", link)
		}
	}
}

// A link opens on the other person's machine: only web addresses pass.
func TestCheckRejectsNonWebLinks(t *testing.T) {
	for _, link := range []string{"file:///etc/passwd", "javascript:alert(1)", "x-apple.systempreferences:", "example.com"} {
		p := opener()
		p.Drafts[0].Link = link
		if err := p.check(); err == nil {
			t.Errorf("link %q was accepted", link)
		}
	}
	p := opener()
	p.Drafts[0].Link = "https://example.com/pr/1"
	if err := p.check(); err != nil {
		t.Errorf("a web link was refused: %v", err)
	}
}

// A redirect's link names the request that took over: a Kubernetes object
// name, not a web address.
func TestCheckRedirectLinkIsARequestName(t *testing.T) {
	reply := func(link string) DraftParams {
		return DraftParams{Request: "r-1", Session: "dev", Suggested: "Moved",
			Drafts: []Draft{{Label: "Moved", Intent: agentsv1.IntentRedirect, Text: "handled in r-2", Link: link}}}
	}
	if err := reply("r-abc12").check(); err != nil {
		t.Fatalf("a request name was refused: %v", err)
	}
	for _, link := range []string{"https://example.com/r-2", "R_2", "r-2/x", "-r2", strings.Repeat("r", 254)} {
		if err := reply(link).check(); err == nil {
			t.Errorf("redirect link %q was accepted", link)
		}
	}
	// Anything else still needs a web address.
	p := reply("r-abc12")
	p.Drafts[0].Intent = agentsv1.IntentDeliver
	if err := p.check(); err == nil {
		t.Error("a deliver linking a request name was accepted")
	}
}

// The answer words deny, allow and yes match whatever their case, once no
// label matched exactly; an edit that is only whitespace sends nothing.
func TestPickAnswerWordsAnyCaseAndBlankEdit(t *testing.T) {
	p := opener()
	for _, a := range []string{"Deny", "DENY", "  ", "\n\t"} {
		if d, chosen, send := p.Pick(a); send {
			t.Errorf("%q sent %+v (%q)", a, d, chosen)
		}
	}
	for _, a := range []string{"Allow", "YES", "Yes"} {
		d, chosen, send := p.Pick(a)
		if !send || chosen != "Report it" || d.Text != "login loops on Safari" {
			t.Errorf("%q: got %+v %q %v", a, d, chosen, send)
		}
	}
}

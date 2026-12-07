package playbook

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/tiny-systems/tiny/config"
)

// Entry is one playbook as a greenhouse sees it.
type Entry struct {
	Name     string
	Playbook *Playbook
	Source   []byte
	Team     bool
	Err      error
}

func load(name string, src []byte, team bool) Entry {
	e := Entry{Name: name, Source: src, Team: team}
	p, err := Parse(src)
	if err == nil {
		err = p.Validate()
	}
	if err == nil && p.Name != name {
		err = fmt.Errorf("name %q doesn't match its key %q", p.Name, name)
	}
	if err != nil {
		e.Err = err
		return e
	}
	e.Playbook = p
	return e
}

// Library is the built-in playbooks plus a greenhouse's own (the data of
// its tiny-playbooks ConfigMap, one key per playbook). A team playbook
// with a built-in name replaces it; a broken one is listed with its error.
func Library(team map[string]string) []Entry {
	byName := map[string]Entry{}
	files, _ := fs.Glob(config.Playbooks, "playbooks/*.yaml")
	for _, f := range files {
		src, err := config.Playbooks.ReadFile(f)
		name := strings.TrimSuffix(path.Base(f), ".yaml")
		if err != nil {
			byName[name] = Entry{Name: name, Err: err}
			continue
		}
		byName[name] = load(name, src, false)
	}
	for key, src := range team {
		name := strings.TrimSuffix(strings.TrimSuffix(key, ".yaml"), ".yml")
		byName[name] = load(name, []byte(src), true)
	}
	out := make([]Entry, 0, len(byName))
	for _, e := range byName {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Find resolves one playbook by name.
func Find(team map[string]string, name string) (*Playbook, []byte, error) {
	var names []string
	for _, e := range Library(team) {
		if e.Name == name {
			if e.Err != nil {
				return nil, nil, fmt.Errorf("playbook %s is broken: %w", name, e.Err)
			}
			return e.Playbook, e.Source, nil
		}
		if e.Err == nil {
			names = append(names, e.Name)
		}
	}
	return nil, nil, fmt.Errorf("no playbook named %q; there are: %s", name, strings.Join(names, ", "))
}

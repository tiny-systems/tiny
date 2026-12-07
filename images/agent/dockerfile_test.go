package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestDockerfileBuildsEverySource: the image builds tiny-notify from a
// list of files, so a new source file left off the list breaks the image
// build in CI while every test here still passes.
func TestDockerfileBuildsEverySource(t *testing.T) {
	df, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^COPY ((?:\S+\.go )+)\./$`).FindSubmatch(df)
	if m == nil {
		t.Fatal("no COPY line for the notifier's Go files in the Dockerfile")
	}
	listed := strings.Fields(string(m[1]))
	build := regexp.MustCompile(`(?m)^RUN .*go build .* -o /tiny-notify ((?:\S+\.go ?)+)$`).FindSubmatch(df)
	if build == nil {
		t.Fatal("no go build line for tiny-notify in the Dockerfile")
	}
	built := strings.Fields(string(build[1]))

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if !slices.Contains(listed, f) {
			t.Errorf("%s isn't copied into the notify build stage", f)
		}
		if !slices.Contains(built, f) {
			t.Errorf("%s isn't passed to go build for tiny-notify", f)
		}
	}
}

// TestDockerignoreKeepsEmbeds: the root .dockerignore drops everything
// not re-included, so a go:embed of a new directory builds locally and
// fails in the image build.
func TestDockerignoreKeepsEmbeds(t *testing.T) {
	ignore, err := os.ReadFile(filepath.Join("..", "..", ".dockerignore"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "config", "embed.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`//go:embed (.+)`).FindAllSubmatch(src, -1) {
		for p := range strings.FieldsSeq(string(m[1])) {
			if !strings.Contains(string(ignore), "!config/"+p) {
				t.Errorf(".dockerignore doesn't re-include config/%s, which config/embed.go embeds", p)
			}
		}
	}
}

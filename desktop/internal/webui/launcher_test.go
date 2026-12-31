package webui

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildChromiumAppArgsDarwin(t *testing.T) {
	tmp := t.TempDir()
	args := buildChromiumAppArgs("darwin", "http://127.0.0.1:9999/?t=abc", tmp)
	if !slices.Contains(args, "--app=http://127.0.0.1:9999/?t=abc") {
		t.Fatalf("missing --app arg: %v", args)
	}
	for _, want := range []string{"--no-first-run", "--no-default-browser-check", "--disable-default-apps"} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing %s on darwin: %v", want, args)
		}
	}
	foundProfile := false
	for _, a := range args {
		if strings.HasPrefix(a, "--user-data-dir=") && strings.Contains(a, "webui-profile") {
			foundProfile = true
		}
	}
	if !foundProfile {
		t.Fatalf("missing isolated --user-data-dir on darwin: %v", args)
	}
}

func TestDarwinChromiumCandidates(t *testing.T) {
	cands := darwinChromiumCandidates("/Users/tester")
	if len(cands) != 8 {
		t.Fatalf("expected 8 candidates, got %d", len(cands))
	}
	if !strings.Contains(cands[0], "Google Chrome.app") {
		t.Fatalf("unexpected first candidate: %s", cands[0])
	}
}

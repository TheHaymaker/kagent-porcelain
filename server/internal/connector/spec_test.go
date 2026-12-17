package connector

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseSpec(t *testing.T) {
	s, err := ParseSpec(censusSpec)
	if err != nil {
		t.Fatal(err)
	}
	if s.Path != "/mcp" || s.Credential.Prefix != "" || len(s.Served(false)) != 2 || len(s.Served(true)) != 3 {
		t.Fatalf("%+v", s)
	}
	bad := map[string]string{
		"unknown field":   censusSpec + "extra: 1\n",
		"http origin":     strings.Replace(censusSpec, "https://api.census.gov", "http://api.census.gov", 1),
		"private address": strings.Replace(censusSpec, "https://api.census.gov", "https://10.0.0.4", 1),
		"internal name":   strings.Replace(censusSpec, "https://api.census.gov", "https://db.internal", 1),
		"bad name":        strings.Replace(censusSpec, "name: census", "name: Census_Data", 1),
		"duplicate tool":  strings.Replace(censusSpec, "name: list_datasets", "name: get_population", 1),
	}
	for what, raw := range bad {
		if _, err := ParseSpec(raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestImageFrom(t *testing.T) {
	p := []string{testPrefix}
	for _, ref := range []string{testPrefix + "census-mcp" + digest, testPrefix + "census-mcp:" + commit} {
		if !imageFrom(ref, p) {
			t.Fatalf("%s was refused", ref)
		}
	}
	for _, ref := range []string{testPrefix + "census-mcp", testPrefix + "census-mcp@sha256:abc", testPrefix + "census-mcp:latest", testPrefix + "census-mcp:abc1234", testPrefix + "x/y" + digest, "evil.io/" + digest} {
		if imageFrom(ref, p) {
			t.Errorf("%s was allowed", ref)
		}
	}
}

func TestConfigRefusesACrewNamespace(t *testing.T) {
	c := Config{DraftNamespace: "crew-research", TestImagePrefixes: []string{testPrefix}, CallerNamespace: "kagent", CallerPodLabels: map[string]string{"a": "b"}}
	if err := c.Validate(); err == nil {
		t.Fatal("a crew namespace for test copies was allowed")
	}
}

func TestTestCopyNameFits(t *testing.T) {
	n := testCopyName(strings.Repeat("s", 40), strings.Repeat("n", 40), "con_0123456789")
	if len(n+"-upstream") > 63 {
		t.Fatalf("%d: %s", len(n), n)
	}
}

func TestPinnedFrom(t *testing.T) {
	src := testPrefix + "census-mcp:" + commit
	if !pinnedFrom(testPrefix+"census-mcp@"+Digest, src) {
		t.Fatal("the tag's own build was refused")
	}
	for _, running := range []string{testPrefix + "other@" + Digest, src, ""} {
		if pinnedFrom(running, src) {
			t.Errorf("%q passed", running)
		}
	}
	if pinnedFrom(testPrefix+"census-mcp@"+Digest, testPrefix+"census-mcp"+digest) {
		t.Fatal("another digest passed for a pinned image")
	}
}

func TestBuildImage(t *testing.T) {
	c := Config{TestImagePrefixes: []string{"r/p/apps-mr/", "r/p/apps/"}, DeployImagePrefixes: []string{"r/p/apps/"}}
	if got, err := c.buildImage("research/census-mcp", commit, BuildDefault); err != nil || got != "r/p/apps/census-mcp:"+commit {
		t.Fatalf("%s %v", got, err)
	}
	if got, err := c.buildImage("census-mcp", commit, BuildMergeRequest); err != nil || got != "r/p/apps-mr/census-mcp:"+commit {
		t.Fatalf("%s %v", got, err)
	}
	for _, bad := range [][3]string{{"research/census-mcp", "abc", BuildDefault}, {"../x y", commit, BuildDefault}, {"census-mcp", commit, "prod"}} {
		if _, err := c.buildImage(bad[0], bad[1], bad[2]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

// A test copy is waited for inside one tool call, and kagent gives a tool
// call 30s by default: waiting longer timed the call out instead of
// answering "still starting".
func TestReadyWaitFitsInAToolCall(t *testing.T) {
	for in, want := range map[int]time.Duration{0: MaxReadyTimeout, 10: 10 * time.Second, 120: MaxReadyTimeout} {
		c := Config{DraftNamespace: "workbench-connector-drafts", TestImagePrefixes: []string{testPrefix},
			DeployImagePrefixes: []string{"us-central1-docker.pkg.dev/proj/workbench/"}, CallerNamespace: "kagent",
			CallerPodLabels: map[string]string{"a": "b"}, ReadyTimeoutSeconds: in}
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		if c.ReadyTimeout != want {
			t.Errorf("readyTimeoutSeconds %d: waits %s, want %s", in, c.ReadyTimeout, want)
		}
	}
	if MaxReadyTimeout >= 30*time.Second {
		t.Errorf("MaxReadyTimeout %s leaves no room inside kagent's 30s tool call", MaxReadyTimeout)
	}
}

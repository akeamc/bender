package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-github/v88/github"
)

const testPR = `{"number": 5, "base": {"ref": "main"}, "head": {"ref": "x", "sha": "new", "repo": {"clone_url": "https://example.com/fork.git", "owner": {"login": "stranger"}}}}`

// A repo with two jobs that run on push.
func rerunHandler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch path := r.URL.Path; {
		case path == "/repos/o/r/pulls/5":
			fmt.Fprint(w, testPR)
		case path == "/repos/o/r/check-suites/9/check-runs":
			fmt.Fprint(w, `{"check_runs": [
				{"name": "ci/one", "head_sha": "old", "external_id": "push/dev"},
				{"name": "ci/two", "head_sha": "old", "external_id": "push/dev"}]}`)
		case path == "/repos/o/r/contents/.github/ci":
			if ref := r.URL.Query().Get("ref"); ref != "old" {
				t.Errorf("read the jobs at %s, want old", ref)
			}
			fmt.Fprint(w, `[{"type": "file", "name": "one.sh", "path": ".github/ci/one.sh"},
				{"type": "file", "name": "two.sh", "path": ".github/ci/two.sh"}]`)
		case strings.HasPrefix(path, "/repos/o/r/contents/.github/ci/"):
			script := base64.StdEncoding.EncodeToString([]byte("#!/bin/bash\n## on push\n## dedup kill\n"))
			fmt.Fprintf(w, `{"type": "file", "encoding": "base64", "content": "%s"}`, script)
		default:
			t.Errorf("unexpected request: %s", path)
		}
	}
}

func checkRun(name, externalID string) *github.CheckRun {
	return &github.CheckRun{Name: &name, ExternalID: &externalID, HeadSHA: github.Ptr("old")}
}

func TestRerunOnePushJob(t *testing.T) {
	gh := testGithub(t, rerunHandler(t))
	s := &Service{}
	original := &Job{Name: "two", Event: pushEvent(testRepo(), "feature/a", "old", 3)}

	event, err := s.rerunEvent(context.Background(), gh, testRepo(), checkRun("ci/two", original.checkExternalID()), 3)
	if err != nil {
		t.Fatal(err)
	}
	want := *original.Event
	want.Rerun = "two"
	if !reflect.DeepEqual(*event, want) {
		t.Fatalf("got %+v, want %+v", *event, want)
	}

	jobs, err := s.handleEvent(context.Background(), gh, event)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Name != "two" {
		t.Fatalf("got %d jobs, want only 'two'", len(jobs))
	}
	if jobs[0].Dedup != DedupNone {
		t.Error("a rerun must not displace other jobs")
	}
}

// Reruns the check's own commit, and gives a fork no secrets.
func TestRerunPullRequestJob(t *testing.T) {
	gh := testGithub(t, rerunHandler(t))
	event, err := (&Service{}).rerunEvent(context.Background(), gh, testRepo(), checkRun("ci/one", "pull_request/5"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if event.Event != "pull_request" || event.SHA != "old" || event.CloneURL != "https://example.com/fork.git" || event.Trusted {
		t.Fatalf("got %+v", *event)
	}
	if id := (&Job{Event: event}).checkExternalID(); id != "pull_request/5" {
		t.Fatalf("external id became %s", id)
	}
}

func TestRerunSuite(t *testing.T) {
	gh := testGithub(t, rerunHandler(t))
	events, err := (&Service{}).rerunSuite(context.Background(), gh, testRepo(), &github.CheckSuite{ID: github.Ptr(int64(9))}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Rerun != "one" || events[1].Rerun != "two" {
		t.Fatalf("got %d events", len(events))
	}
}

func TestRerunRejectsUnknownChecks(t *testing.T) {
	for _, run := range []*github.CheckRun{
		checkRun("other", "push/main"),
		checkRun("ci/", "push/main"),
		checkRun("ci/one", ""),
		checkRun("ci/one", "pull_request/x"),
	} {
		if _, err := (&Service{}).rerunEvent(context.Background(), nil, testRepo(), run, 3); err == nil {
			t.Errorf("accepted %s with '%s'", run.GetName(), run.GetExternalID())
		}
	}
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v88/github"
)

func testGithub(t *testing.T, h http.HandlerFunc) *github.Client {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	base := srv.URL + "/"
	gh, err := github.NewClient(github.WithURLs(&base, &base))
	if err != nil {
		t.Fatal(err)
	}
	return gh
}

func testRepo() *github.Repository {
	return &github.Repository{
		Name:          github.Ptr("r"),
		Owner:         &github.User{Login: github.Ptr("o")},
		CloneURL:      github.Ptr("https://example.com/o/r.git"),
		DefaultBranch: github.Ptr("main"),
	}
}

// A final state must win even if an earlier one is still being retried when
// it's set.
func TestStatusSenderNewestWins(t *testing.T) {
	statusRetryInitialDelay = 10 * time.Millisecond

	var mu sync.Mutex
	var got []string
	failQueued := true
	gh := testGithub(t, func(w http.ResponseWriter, r *http.Request) {
		var run github.CheckRun
		json.NewDecoder(r.Body).Decode(&run)
		mu.Lock()
		defer mu.Unlock()
		if run.GetStatus() == "queued" && failQueued {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		got = append(got, run.GetStatus()+" "+run.GetConclusion())
		w.Write([]byte("{}"))
	})

	s := &Service{}
	job := &Job{ID: "j", Name: "test", Event: &Event{Repo: testRepo(), SHA: "sha"}}
	s.setStatus(gh, job, checkQueued, "")
	time.Sleep(50 * time.Millisecond) // let queued fail a few times
	s.setStatus(gh, job, checkSuccess, "")
	mu.Lock()
	failQueued = false // a stray queued retry would now succeed
	mu.Unlock()

	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "completed success" {
		t.Fatalf("got %v, want [completed success]", got)
	}
	s.statuses.mu.Lock()
	defer s.statuses.mu.Unlock()
	if len(s.statuses.slots) != 0 {
		t.Fatalf("worker didn't exit, %d slots left", len(s.statuses.slots))
	}
}

// One job has one check run: created once, then updated.
func TestStatusSenderUpdatesOneCheckRun(t *testing.T) {
	got := make(chan string, 10)
	gh := testGithub(t, func(w http.ResponseWriter, r *http.Request) {
		var run github.CheckRun
		json.NewDecoder(r.Body).Decode(&run)
		got <- fmt.Sprintf("%s %s %s %s %s started=%t completed=%t", r.Method, r.URL.Path, run.GetStatus(),
			run.GetConclusion(), run.GetExternalID(), run.StartedAt != nil, run.CompletedAt != nil)
		w.Write([]byte(`{"id": 7}`))
	})

	s := &Service{}
	job := &Job{ID: "j", Name: "test", Event: pushEvent(testRepo(), "a/b", "sha", 1)}
	for _, step := range []struct {
		state checkState
		want  string
	}{
		{checkQueued, "POST /repos/o/r/check-runs queued  push/a/b started=false completed=false"},
		{checkInProgress, "PATCH /repos/o/r/check-runs/7 in_progress  push/a/b started=true completed=false"},
		{checkCancelled, "PATCH /repos/o/r/check-runs/7 completed cancelled push/a/b started=false completed=true"},
	} {
		s.setStatus(gh, job, step.state, "title")
		select {
		case line := <-got:
			if line != step.want {
				t.Fatalf("got  %s\nwant %s", line, step.want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no request")
		}
	}
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-github/v88/github"
)

func TestReadAnnotations(t *testing.T) {
	name := filepath.Join(t.TempDir(), "a.jsonl")
	long := strings.Repeat("å", annotationMaxText)
	os.WriteFile(name, []byte(strings.Join([]string{
		`{"path":"a.rs","start_line":3,"end_line":3,"start_column":1,"end_column":2,"annotation_level":"failure","message":"ok"}`,
		`{"path":"a.rs","start_line":3,"end_line":5,"start_column":1,"end_column":2,"annotation_level":"warning","message":"` + long + `"}`,
		``,
		`{"path":"/a.rs","start_line":3,"annotation_level":"failure","message":"absolute"}`,
		`{"path":"../a.rs","start_line":3,"annotation_level":"failure","message":"outside"}`,
		`{"path":"a.rs","annotation_level":"failure","message":"no line"}`,
		`{"path":"a.rs","start_line":3,"annotation_level":"error","message":"bad level"}`,
		`{"path":"a.rs","start_line":3,"annotation_level":"failure"}`,
		`{"path":"a.r`,
	}, "\n")), 0600)

	var logs strings.Builder
	got, err := readAnnotations(name, &logs)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got[0].GetEndColumn() != 2 || got[1].StartColumn != nil {
		t.Errorf("columns must only survive within one line: %v", got)
	}
	if m := got[1].GetMessage(); len(m) > annotationMaxText || !strings.HasSuffix(m, "å…") {
		t.Errorf("message not cut cleanly: %d bytes", len(m))
	}
	if n := strings.Count(logs.String(), "skipped annotation"); n != 6 {
		t.Errorf("reported %d bad lines, want 6:\n%s", n, &logs)
	}
}

func TestReadAnnotationsOddFiles(t *testing.T) {
	dir := t.TempDir()
	if got, err := readAnnotations(filepath.Join(dir, "missing"), os.Stderr); got != nil || err != nil {
		t.Errorf("missing file: got %v, %v", got, err)
	}
	link, pipe := filepath.Join(dir, "link"), filepath.Join(dir, "pipe")
	os.Symlink("/etc/passwd", link)
	syscall.Mkfifo(pipe, 0600)
	for _, name := range []string{link, pipe, dir} {
		if _, err := readAnnotations(name, os.Stderr); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// Retries must not repeat a batch.
func TestStatusSenderBatchesAnnotations(t *testing.T) {
	statusRetryInitialDelay = 10 * time.Millisecond
	got := make(chan string, 10)
	calls := 0
	gh := testGithub(t, func(w http.ResponseWriter, r *http.Request) {
		var run github.CheckRun
		json.NewDecoder(r.Body).Decode(&run)
		if calls++; calls == 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		first := ""
		if a := run.GetOutput().Annotations; len(a) > 0 {
			first = a[0].GetMessage()
		}
		got <- fmt.Sprintf("%s %s %d %s", r.Method, run.GetConclusion(), len(run.GetOutput().Annotations), first)
		w.Write([]byte(`{"id": 7}`))
	})

	var all []*github.CheckRunAnnotation
	for i := range 120 {
		all = append(all, &github.CheckRunAnnotation{Message: github.Ptr(fmt.Sprint(i))})
	}
	s := &Service{}
	job := &Job{ID: "j", Name: "test", Event: pushEvent(testRepo(), "a/b", "sha", 1)}
	s.setStatus(gh, job, checkFailure, "title", all...)
	for _, want := range []string{"POST failure 0 ", "PATCH  50 0", "PATCH  50 50", "PATCH  20 100"} {
		select {
		case line := <-got:
			if line != want {
				t.Fatalf("got  %q\nwant %q", line, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no request")
		}
	}
}

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v88/github"
)

func TestIsRelevant(t *testing.T) {
	const script = ".github/ci/job.sh"
	for _, test := range []struct {
		paths string
		file  string
		want  bool
	}{
		{"ncud", "ncud/src/main.rs", true},
		{"ncud/", "ncud/src/main.rs", true},
		{"ncud", "ncud", true},
		{"ncud", "ncud2/main.rs", false},
		{"ncud", "old/ncud/main.rs", false},
		{"libtcu proto", "proto/a.proto", true},
		{"proto/proto", "proto/README.md", false},
		{"*.rs", "a/b/c.rs", true},
		{"*.rs", "a/b/crs", false},
		{"*Cargo.toml", "Cargo.toml", true},
		{"glunk !glunk/hardware", "glunk/c6/main.rs", true},
		{"glunk !glunk/hardware", "glunk/hardware/a.kicad_pcb", false},
		{"!docs", "ncud/main.rs", true},
		{"!docs", "docs/a.md", false},
		{"ncud", script, true},
		{"ncud !.github", script, true},
		{"ncud", ".github/ci/other.sh", false},
		{"ncud", ".github/ci/image/Dockerfile", true},
	} {
		if got := isRelevant(strings.Fields(test.paths), script, test.file); got != test.want {
			t.Errorf("paths %s, file %s: got %v", test.paths, test.file, got)
		}
	}
}

func TestParsePaths(t *testing.T) {
	meta, err := parseMeta("#!/bin/bash\n## on push\n## paths glunk !glunk/hardware *.rs\n## paths \"a b\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"glunk", "!glunk/hardware", "*.rs", "a b"}; !reflect.DeepEqual(meta.Paths, want) {
		t.Fatalf("got %q, want %q", meta.Paths, want)
	}
	for _, bad := range []string{"## paths", "## paths a b=c", "## paths !", "## paths a;b"} {
		if _, err := parseMeta(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

type fakeCompare struct {
	status string
	files  []*github.CommitFile
	code   int
}

func changed(names ...string) []*github.CommitFile {
	var files []*github.CommitFile
	for _, n := range names {
		files = append(files, &github.CommitFile{Filename: github.Ptr(n)})
	}
	return files
}

// pathsGithub serves one script and some comparisons.
func pathsGithub(t *testing.T, script string, compares map[string]fakeCompare) *github.Client {
	return testGithub(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if base, ok := strings.CutPrefix(path, "/repos/o/r/compare/"); ok {
			c, ok := compares[strings.TrimSuffix(base, "...head")]
			if !ok {
				t.Errorf("unexpected comparison: %s", base)
			}
			if c.code != 0 {
				w.WriteHeader(c.code)
				return
			}
			json.NewEncoder(w).Encode(github.CommitsComparison{
				Status:          &c.status,
				Files:           c.files,
				MergeBaseCommit: &github.RepositoryCommit{SHA: github.Ptr("mergebase")},
			})
			return
		}
		if path == "/repos/o/r/contents/.github/ci" {
			fmt.Fprint(w, `[{"type": "file", "name": "job.sh", "path": ".github/ci/job.sh"}]`)
			return
		}
		if path == "/repos/o/r/contents/.github/ci/job.sh" {
			fmt.Fprintf(w, `{"type": "file", "encoding": "base64", "content": "%s"}`,
				base64.StdEncoding.EncodeToString([]byte(script)))
			return
		}
		w.Write([]byte("{}"))
	})
}

func pathsService(t *testing.T) *Service {
	s := &Service{queue: newQueue(1)}
	s.config.DataDir = t.TempDir()
	if err := os.Mkdir(filepath.Join(s.config.DataDir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	return s
}

const pathsScript = "#!/bin/bash\n## on push\n## dedup kill\n## paths ncud\n"

func TestSkipDecision(t *testing.T) {
	many := make([]string, compareMaxFiles)
	for i := range many {
		many[i] = fmt.Sprintf("docs/%d", i)
	}
	renamed := changed("docs/a.rs")
	renamed[0].PreviousFilename = github.Ptr("ncud/a.rs")

	for _, test := range []struct {
		name     string
		passed   map[string]string
		compares map[string]fakeCompare
		rerun    string
		manual   bool
		skip     bool
	}{
		{name: "irrelevant since passed", passed: map[string]string{"branch-dev": "p"},
			compares: map[string]fakeCompare{"p": {status: "ahead", files: changed("docs/a")}}, skip: true},
		{name: "relevant since passed", passed: map[string]string{"branch-dev": "p"},
			compares: map[string]fakeCompare{"p": {status: "ahead", files: changed("docs/a", "ncud/a")}}},
		{name: "same commit", passed: map[string]string{"branch-dev": "p"},
			compares: map[string]fakeCompare{"p": {status: "identical"}}, skip: true},
		{name: "passed on main", passed: map[string]string{"branch-main": "p"},
			compares: map[string]fakeCompare{"p": {status: "ahead", files: changed("docs/a")}}, skip: true},
		{name: "force push", passed: map[string]string{"branch-dev": "p"},
			compares: map[string]fakeCompare{"p": {status: "diverged"}, "main": {status: "ahead", files: changed("ncud/a")}}},
		{name: "passed commit gone", passed: map[string]string{"branch-dev": "p"},
			compares: map[string]fakeCompare{"p": {code: 404}, "main": {status: "diverged", files: changed("docs/a")}}, skip: true},
		{name: "new branch", compares: map[string]fakeCompare{"main": {status: "ahead", files: changed("docs/a")}}, skip: true},
		{name: "already on main", compares: map[string]fakeCompare{"main": {status: "identical"}}},
		{name: "behind main", compares: map[string]fakeCompare{"main": {status: "behind"}}},
		{name: "api error", passed: map[string]string{"branch-dev": "p"},
			compares: map[string]fakeCompare{"p": {code: 500}}},
		{name: "too many files", compares: map[string]fakeCompare{"main": {status: "ahead", files: changed(many...)}}},
		{name: "moved away", compares: map[string]fakeCompare{"main": {status: "ahead", files: renamed}}},
		{name: "rerun", passed: map[string]string{"branch-dev": "p"}, rerun: "job"},
		{name: "manual", passed: map[string]string{"branch-dev": "p"}, manual: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			gh := pathsGithub(t, pathsScript, test.compares)
			s := pathsService(t)
			event := pushEvent(testRepo(), "dev", "head", 3)
			event.Rerun, event.Manual = test.rerun, test.manual
			for cache, sha := range test.passed {
				s.recordPassedCommit(&Job{Name: "job", Event: &Event{Repo: testRepo(), SHA: sha, Cache: []string{cache}}})
			}

			jobs, err := s.handleEvent(context.Background(), gh, event)
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != 1 {
				t.Fatalf("got %d jobs", len(jobs))
			}
			if got := jobs[0].Verdict == checkSkipped; got != test.skip {
				t.Fatalf("skipped: %v (%s), want %v", got, jobs[0].VerdictReason, test.skip)
			}
		})
	}
}

func TestPassedCommitFiles(t *testing.T) {
	s := pathsService(t)
	job := &Job{Name: "job", Event: pushEvent(testRepo(), "feature/a", "one", 3)}
	s.recordPassedCommit(job)
	if got := s.readPassedCommit(job, "branch-feature/a"); got != "one" {
		t.Fatalf("got %q", got)
	}
	if got := s.readPassedCommit(job, "branch-main"); got != "" {
		t.Fatalf("main got %q", got)
	}

	// Another commit's failure changes nothing.
	job.SHA = "two"
	s.forgetPassedCommit(job)
	if got := s.readPassedCommit(job, "branch-feature/a"); got != "one" {
		t.Fatalf("got %q", got)
	}
	job.SHA = "one"
	s.forgetPassedCommit(job)
	if got := s.readPassedCommit(job, "branch-feature/a"); got != "" {
		t.Fatalf("still have %q", got)
	}
}

func TestInvalidJobFails(t *testing.T) {
	for script, want := range map[string]int{
		"#!/bin/bash\n## on push\n## nonsense\n": 1,
		"# Our CI\n\n## Usage\n":                 0,
	} {
		gh := pathsGithub(t, script, nil)
		jobs, err := pathsService(t).handleEvent(context.Background(), gh, pushEvent(testRepo(), "dev", "head", 3))
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) != want {
			t.Fatalf("%q: got %d jobs, want %d", script, len(jobs), want)
		}
		if want == 1 && (jobs[0].Verdict != checkFailure || !strings.Contains(jobs[0].VerdictReason, "nonsense")) {
			t.Fatalf("got %s: %s", jobs[0].Verdict, jobs[0].VerdictReason)
		}
	}
}

func TestPostVerdict(t *testing.T) {
	got := make(chan github.CheckRun, 1)
	gh := testGithub(t, func(w http.ResponseWriter, r *http.Request) {
		var run github.CheckRun
		json.NewDecoder(r.Body).Decode(&run)
		w.Write([]byte("{}"))
		got <- run
	})
	s := pathsService(t)
	job := &Job{ID: "j", Name: "job", Event: pushEvent(testRepo(), "dev", "head", 3), Verdict: checkSkipped, VerdictReason: "why"}
	s.postVerdict(gh, job)
	select {
	case run := <-got:
		if run.GetStatus() != "completed" || run.GetConclusion() != "skipped" {
			t.Fatalf("got %s %s", run.GetStatus(), run.GetConclusion())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no check run")
	}
	if log, err := os.ReadFile(filepath.Join(s.config.DataDir, "logs", "j")); err != nil || string(log) != "why\n" {
		t.Fatalf("log %q, %v", log, err)
	}
}

// A skipped job still replaces older ones.
func TestSkippedJobStaysOut(t *testing.T) {
	s := pathsService(t)
	older := &Job{ID: "a", Name: "job", Dedup: DedupKill, Event: pushEvent(testRepo(), "dev", "old", 3)}
	skipped := &Job{ID: "b", Name: "job", Dedup: DedupKill, Verdict: checkSkipped, Event: pushEvent(testRepo(), "dev", "head", 3)}
	s.queue.enqueueJobs([]*Job{older}, s)
	s.queue.enqueueJobs([]*Job{skipped}, s)
	if jobs := s.queue.getAllJobs(); len(jobs) != 0 {
		t.Fatalf("%d jobs left", len(jobs))
	}
}

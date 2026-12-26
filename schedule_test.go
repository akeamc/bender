package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestScheduleMeta(t *testing.T) {
	meta, err := parseMeta("#!/bin/bash\n## on push\n## on schedule cron=\"0 4 * * *\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := meta.Events[1].Conditions[0].Value; got != "0 4 * * *" {
		t.Errorf("got cron '%s'", got)
	}
	for _, bad := range []string{
		`## on schedule`,
		`## on schedule cron="0 25 * * *"`,
		`## on schedule cron!="0 4 * * *"`,
		`## on schedule branch=main`,
		`## on schedule cron="0 4 * * *" branch=main`,
	} {
		if _, err := parseMeta(bad); err == nil {
			t.Errorf("accepted '%s'", bad)
		}
	}
}

func TestIsDue(t *testing.T) {
	at := func(s string) time.Time {
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, test := range []struct {
		last, now string
		want      bool
	}{
		{"2026-01-01T03:55:00Z", "2026-01-01T03:59:59Z", false},
		{"2026-01-01T03:55:00Z", "2026-01-01T04:00:00Z", true},
		{"2026-01-01T04:00:00Z", "2026-01-01T04:05:00Z", false},
		{"2026-01-01T04:30:00+01:00", "2026-01-01T05:30:00+01:00", true},
		{"2026-01-01T05:30:00+01:00", "2026-01-01T06:30:00+01:00", false},
		{"2026-01-01T12:00:00Z", "2026-01-05T12:00:00Z", true},
	} {
		if got := isDue("0 4 * * *", at(test.last), at(test.now)); got != test.want {
			t.Errorf("%s to %s: got %v", test.last, test.now, got)
		}
	}
}

func TestDueJobs(t *testing.T) {
	scripts := map[string]string{
		"daily": "#!/bin/bash\n## on push\n## on schedule cron=\"0 4 * * *\"\n## paths nothing\n",
		"later": "#!/bin/bash\n## on schedule cron=\"0 9 * * *\"\n",
		"push":  "#!/bin/bash\n## on push\n",
	}
	fail, reads := false, 0
	gh := testGithub(t, func(w http.ResponseWriter, r *http.Request) {
		const dir = "/repos/o/r/contents/.github/ci"
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/repos/o/r/branches/main" {
			fmt.Fprint(w, `{"commit": {"sha": "head"}}`)
			return
		}
		if ref := r.URL.Query().Get("ref"); ref != "head" {
			t.Errorf("read %s at '%s'", r.URL.Path, ref)
		}
		if r.URL.Path == dir {
			reads++
			fmt.Fprint(w, `[{"type": "file", "name": "daily.sh", "path": ".github/ci/daily.sh"},
				{"type": "file", "name": "later.sh", "path": ".github/ci/later.sh"},
				{"type": "file", "name": "push.sh", "path": ".github/ci/push.sh"}]`)
			return
		}
		for name, script := range scripts {
			if r.URL.Path == dir+"/"+name+".sh" {
				fmt.Fprintf(w, `{"type": "file", "encoding": "base64", "content": "%s"}`, base64.StdEncoding.EncodeToString([]byte(script)))
				return
			}
		}
		t.Errorf("unexpected request: %s", r.URL.Path)
	})

	s := &Service{config: Config{DataDir: t.TempDir()}}
	seen := map[string]repoSchedules{}
	start := time.Date(2026, 1, 1, 3, 58, 0, 0, time.UTC)
	check := func(after time.Duration) []*Job {
		t.Helper()
		jobs, err := s.dueJobs(context.Background(), gh, testRepo(), 3, seen, start.Add(after))
		if err != nil {
			t.Fatal(err)
		}
		return jobs
	}

	if jobs := check(0); len(jobs) != 0 {
		t.Fatalf("a new repo started %d jobs", len(jobs))
	}

	// A failed check must not lose the run.
	fail = true
	if _, err := s.dueJobs(context.Background(), gh, testRepo(), 3, seen, start.Add(4*time.Minute)); err == nil {
		t.Fatal("expected an error")
	}
	fail = false

	jobs := check(5 * time.Minute)
	if len(jobs) != 1 || jobs[0].Name != "daily" || jobs[0].Verdict != "" {
		t.Fatalf("got %d jobs, want only 'daily', not skipped", len(jobs))
	}
	job := jobs[0]
	if job.SHA != "head" || job.CloneURL == "" || !job.Trusted || job.Attributes["branch"] != "main" {
		t.Errorf("bad event: %+v", *job.Event)
	}
	if jobs := check(10 * time.Minute); len(jobs) != 0 {
		t.Error("the job started twice")
	}
	if reads != 2 {
		t.Errorf("listed the scripts %d times, want 2", reads)
	}

	event, err := s.rerunEvent(context.Background(), gh, testRepo(), checkRun("ci/daily", job.checkExternalID()), 3)
	if err != nil {
		t.Fatal(err)
	}
	want := *job.Event
	want.SHA, want.Rerun = "old", "daily"
	if !reflect.DeepEqual(*event, want) {
		t.Errorf("rerun: got %+v, want %+v", *event, want)
	}
}

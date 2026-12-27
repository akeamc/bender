package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeLog(t *testing.T, text string) string {
	name := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(name, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestCheckLog(t *testing.T) {
	got, err := checkLog(writeLog(t, "\x1b[31mred\x1b(B\x1b[m\n10%\r100%\r\nkey s3cret\n```\nbad \xff\n"), "s3cret")
	want := "### Log\n\n```text\nred\n100%\nkey ***\n``\nbad ?\n```\n"
	if err != nil || got != want {
		t.Errorf("got  %q, %v\nwant %q", got, err, want)
	}
	if got, err := checkLog(writeLog(t, ""), ""); got != "" || err != nil {
		t.Errorf("empty log: got %q, %v", got, err)
	}
}

func TestCheckLogKeepsTheEnd(t *testing.T) {
	var short, long strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&short, "line %d\n", i)
		fmt.Fprintf(&long, "line %d %s\n", i, strings.Repeat("x", 1000))
	}
	got, _ := checkLog(writeLog(t, short.String()), "")
	if !strings.HasPrefix(got, "### Last 300 lines") || !strings.HasSuffix(got, "line 4999\n```\n") {
		t.Errorf("got %.60q", got)
	}
	got, _ = checkLog(writeLog(t, long.String()), "")
	if len(got) > 65535 || len(got) < 50000 || !strings.Contains(got, "line 4999 ") {
		t.Errorf("got %d bytes", len(got))
	}
	got, _ = checkLog(writeLog(t, strings.Repeat("x", 10*checkLogMax)), "")
	if len(got) > 65535 {
		t.Errorf("one long line: got %d bytes", len(got))
	}
}

func TestCheckSummary(t *testing.T) {
	now := time.Now()
	job := &Job{}
	if got := checkSummary(job, "Queued", "http://x", now); strings.Contains(got, "|") {
		t.Errorf("a queued job has no facts yet: %s", got)
	}
	job.EnqueuedAt, job.StartedAt, job.memoryPeak = now.Add(-3*time.Minute), now.Add(-time.Minute), "1 GiB"
	got := checkSummary(job, "Done", "http://x", now)
	for _, want := range []string{"(http://x)", "Waited", "Ran", "1 GiB"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
}

package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	// GitHub allows 65535 characters.
	checkLogMax   = 60000
	checkLogLines = 300
)

var checkLogInterval = 15 * time.Second

var (
	ansiCodes = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\([A-Z0-9])`)
	backticks = regexp.MustCompile("`{3,}")
)

// checkSummary returns Markdown.
func checkSummary(job *Job, title, url string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n**[Open the full log](%s)**\n", title, url)
	if job.StartedAt.IsZero() {
		return b.String()
	}
	b.WriteString("\n| | |\n|---|---|\n")
	fmt.Fprintf(&b, "| Waited | %s |\n", formatDuration(job.StartedAt.Sub(job.EnqueuedAt)))
	fmt.Fprintf(&b, "| Ran | %s |\n", formatDuration(now.Sub(job.StartedAt)))
	if job.memoryPeak != "" {
		fmt.Fprintf(&b, "| Peak memory | %s |\n", job.memoryPeak)
	}
	return b.String()
}

// checkLog returns the end as Markdown.
func checkLog(name, token string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return "", err
	}
	// Color codes take space too.
	start := max(0, stat.Size()-4*checkLogMax)
	data, err := io.ReadAll(io.NewSectionReader(f, start, stat.Size()-start))
	if err != nil {
		return "", err
	}

	text := string(data)
	cut := start > 0
	if cut {
		// May hold half a token.
		_, text, _ = strings.Cut(text, "\n")
	}
	text = ansiCodes.ReplaceAllString(text, "")
	if token != "" {
		text = strings.ReplaceAll(text, token, "***")
	}
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "?"), "\x00", "")

	lines := strings.Split(strings.TrimRight(text, "\r\n"), "\n")
	size, first := 0, len(lines)
	for i := len(lines) - 1; i >= 0 && len(lines)-i <= checkLogLines; i-- {
		// Progress bars redraw their line.
		line := strings.TrimRight(lines[i], "\r")
		line = line[strings.LastIndexByte(line, '\r')+1:]
		// Logs must not end the block.
		line = backticks.ReplaceAllString(line, "``")
		if size += len(line) + 1; size > checkLogMax {
			break
		}
		lines[i], first = line, i
	}
	text = strings.Join(lines[first:], "\n")
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	heading := "### Log"
	if cut || first > 0 {
		heading = fmt.Sprintf("### Last %d lines of the log", len(lines)-first)
	}
	return fmt.Sprintf("%s\n\n```text\n%s\n```\n", heading, text), nil
}

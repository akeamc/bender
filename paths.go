package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/google/go-github/v88/github"
)

// GitHub cuts off longer file lists.
const compareMaxFiles = 300

const ciDir = ".github/ci/"

// matchesPath works like a Git pathspec.
func matchesPath(pattern, file string) bool {
	expr := regexp.QuoteMeta(strings.TrimSuffix(pattern, "/"))
	expr = strings.ReplaceAll(expr, `\*`, ".*")
	expr = strings.ReplaceAll(expr, `\?`, ".")
	return regexp.MustCompile("(?s)^" + expr + "(/.*)?$").MatchString(file)
}

// isRelevant also covers shared CI files.
func isRelevant(patterns []string, script, file string) bool {
	if file == script {
		return true
	}
	if rest, ok := strings.CutPrefix(file, ciDir); ok && strings.Contains(rest, "/") {
		return true
	}

	included, hasInclude := false, false
	for _, p := range patterns {
		if excluded, ok := strings.CutPrefix(p, "!"); ok {
			if matchesPath(excluded, file) {
				return false
			}
			continue
		}
		hasInclude = true
		included = included || matchesPath(p, file)
	}
	return included || !hasInclude
}

func anyRelevant(patterns []string, script string, files []*github.CommitFile) bool {
	for _, f := range files {
		if isRelevant(patterns, script, f.GetFilename()) {
			return true
		}
		if old := f.GetPreviousFilename(); old != "" && isRelevant(patterns, script, old) {
			return true
		}
	}
	return false
}

// commitComparer remembers comparisons within one event.
type commitComparer struct {
	gh    *github.Client
	event *Event
	seen  map[string]*github.CommitsComparison
}

// compare returns nil for unknown commits.
func (c *commitComparer) compare(ctx context.Context, base string) (*github.CommitsComparison, error) {
	if cmp, ok := c.seen[base]; ok {
		return cmp, nil
	}
	repo := c.event.Repo
	cmp, _, err := c.gh.Repositories.CompareCommits(ctx, repo.GetOwner().GetLogin(), repo.GetName(), base, c.event.SHA, nil)
	if is404(err) {
		cmp = nil
	} else if err != nil {
		return nil, err
	}
	c.seen[base] = cmp
	return cmp, nil
}

// skipReason returns "" if the job must run.
func (s *Service) skipReason(ctx context.Context, c *commitComparer, job *Job, patterns []string) string {
	if len(patterns) == 0 || job.Rerun != "" || job.Manual {
		return ""
	}

	irrelevant := func(cmp *github.CommitsComparison) bool {
		return len(cmp.Files) < compareMaxFiles && !anyRelevant(patterns, job.Script, cmp.Files)
	}

	for _, cache := range job.Cache {
		passed := s.readPassedCommit(job, cache)
		if passed == "" {
			continue
		}
		cmp, err := c.compare(ctx, passed)
		if err != nil {
			log.Printf("job %s: comparing with %s failed: %v", job.Name, passed, err)
			return ""
		}
		// Only ancestors count.
		if status := cmp.GetStatus(); status != "ahead" && status != "identical" {
			continue
		}
		if !irrelevant(cmp) {
			return ""
		}
		s.recordPassedCommit(job)
		return fmt.Sprintf("Nothing relevant changed since %.8s", passed)
	}

	// GitHub compares from the merge base.
	base := job.Repo.GetDefaultBranch()
	cmp, err := c.compare(ctx, base)
	if err != nil {
		log.Printf("job %s: comparing with %s failed: %v", job.Name, base, err)
		return ""
	}
	if status := cmp.GetStatus(); status != "ahead" && status != "diverged" {
		return ""
	}
	if !irrelevant(cmp) {
		return ""
	}
	return fmt.Sprintf("Nothing relevant changed since %.8s", cmp.GetMergeBaseCommit().GetSHA())
}

func (s *Service) passedCommitPath(job *Job, cache string) string {
	return filepath.Join(s.config.DataDir, "passed",
		job.Repo.GetOwner().GetLogin(), job.Repo.GetName(), job.Name, url.PathEscape(cache))
}

func (s *Service) readPassedCommit(job *Job, cache string) string {
	sha, err := os.ReadFile(s.passedCommitPath(job, cache))
	if err != nil && !os.IsNotExist(err) {
		log.Printf("failed to read passed commit: %v", err)
	}
	return strings.TrimSpace(string(sha))
}

func (s *Service) recordPassedCommit(job *Job) {
	path := s.passedCommitPath(job, job.Cache[0])
	err := os.MkdirAll(filepath.Dir(path), 0700)
	if err == nil {
		err = os.WriteFile(path, []byte(job.SHA+"\n"), 0600)
	}
	if err != nil {
		log.Printf("failed to record passed commit: %v", err)
	}
}

// forgetPassedCommit handles reruns that fail.
func (s *Service) forgetPassedCommit(job *Job) {
	for _, cache := range job.Cache {
		if s.readPassedCommit(job, cache) != job.SHA {
			continue
		}
		if err := os.Remove(s.passedCommitPath(job, cache)); err != nil {
			log.Printf("failed to forget passed commit: %v", err)
		}
	}
}

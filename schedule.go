package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v88/github"
	"github.com/robfig/cron/v3"
	"github.com/sqlbunny/errors"
)

const scheduleInterval = 5 * time.Minute

// repoSchedules saves reading unchanged scripts again.
type repoSchedules struct {
	sha   string
	crons []string
}

func scheduleEvent(repo *github.Repository, sha, cron string, installationID int64) *Event {
	event := pushEvent(repo, repo.GetDefaultBranch(), sha, installationID)
	event.Event = "schedule"
	event.Attributes["cron"] = cron
	event.CloneURL = repo.GetCloneURL()
	event.Manual = true
	return event
}

func checkSchedule(conditions []DirectiveCondition) error {
	if len(conditions) != 1 || conditions[0].Key != "cron" || conditions[0].Op != "=" {
		return errors.New(`'on schedule' needs one cron="..." condition`)
	}
	expr := conditions[0].Value
	if _, err := cron.ParseStandard(expr); err != nil {
		return errors.Errorf("bad cron expression '%s': %v", expr, err)
	}
	return nil
}

// isDue reports a start in (last, now].
func isDue(expr string, last, now time.Time) bool {
	schedule, err := cron.ParseStandard(expr)
	if err != nil {
		return false
	}
	next := schedule.Next(last.UTC())
	return !next.IsZero() && !next.After(now)
}

func (s *Service) scheduleRun() {
	seen := map[string]repoSchedules{}
	for {
		if err := s.checkSchedules(seen); err != nil {
			log.Printf("[schedule] failed to check schedules: %v", err)
		}
		time.Sleep(scheduleInterval)
	}
}

func (s *Service) checkSchedules(seen map[string]repoSchedules) error {
	ctx, cancel := context.WithTimeout(context.Background(), scheduleInterval)
	defer cancel()

	app, err := s.githubAppClient()
	if err != nil {
		return err
	}
	opts := &github.ListOptions{PerPage: 100}
	for {
		installations, resp, err := app.Apps.ListInstallations(ctx, opts)
		if err != nil {
			return errors.Errorf("listing installations: %w", err)
		}
		for _, installation := range installations {
			if installation.SuspendedAt != nil {
				continue
			}
			if err := s.checkInstallation(ctx, installation.GetID(), seen); err != nil {
				log.Printf("[schedule] installation %d: %v", installation.GetID(), err)
			}
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

func (s *Service) checkInstallation(ctx context.Context, id int64, seen map[string]repoSchedules) error {
	gh, err := s.githubClient(id)
	if err != nil {
		return err
	}
	opts := &github.ListOptions{PerPage: 100}
	for {
		repos, resp, err := gh.Apps.ListRepos(ctx, opts)
		if err != nil {
			return errors.Errorf("listing repos: %w", err)
		}
		for _, repo := range repos.Repositories {
			if repo.GetArchived() {
				continue
			}
			jobs, err := s.dueJobs(ctx, gh, repo, id, seen, time.Now())
			if err != nil {
				log.Printf("[schedule] %s: %v", repo.GetFullName(), err)
				continue
			}
			s.queue.enqueueJobs(jobs, s)
		}
		if resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

// dueJobs returns each due job once.
func (s *Service) dueJobs(ctx context.Context, gh *github.Client, repo *github.Repository, installationID int64, seen map[string]repoSchedules, now time.Time) ([]*Job, error) {
	last, err := s.readScheduleTime(repo)
	if os.IsNotExist(err) {
		return nil, s.writeScheduleTime(repo, now)
	} else if err != nil {
		return nil, err
	}

	owner, name := repo.GetOwner().GetLogin(), repo.GetName()
	branch, _, err := gh.Repositories.GetBranch(ctx, owner, name, repo.GetDefaultBranch(), 1)
	if is404(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	sha := branch.GetCommit().GetSHA()

	key := owner + "/" + name
	if seen[key].sha != sha {
		crons, err := readCrons(ctx, gh, repo, sha)
		if err != nil {
			return nil, err
		}
		seen[key] = repoSchedules{sha: sha, crons: crons}
	}

	var jobs []*Job
	for _, expr := range seen[key].crons {
		if !isDue(expr, last, now) {
			continue
		}
		log.Printf("[schedule] %s: '%s' is due", key, expr)
		due, err := s.handleEvent(ctx, gh, scheduleEvent(repo, sha, expr, installationID))
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, due...)
	}

	// Without this they would start again.
	if err := s.writeScheduleTime(repo, now); err != nil {
		return nil, err
	}
	return jobs, nil
}

func readCrons(ctx context.Context, gh *github.Client, repo *github.Repository, sha string) ([]string, error) {
	scripts, err := readScripts(ctx, gh, repo, sha, "")
	if err != nil {
		return nil, err
	}
	var crons []string
	for _, script := range scripts {
		meta, err := parseMeta(script.content)
		if err != nil {
			continue
		}
		for _, event := range meta.Events {
			if event.Event == "schedule" && !slices.Contains(crons, event.Conditions[0].Value) {
				crons = append(crons, event.Conditions[0].Value)
			}
		}
	}
	return crons, nil
}

func (s *Service) scheduleTimePath(repo *github.Repository) string {
	return filepath.Join(s.config.DataDir, "scheduled", repo.GetOwner().GetLogin(), repo.GetName())
}

func (s *Service) readScheduleTime(repo *github.Repository) (time.Time, error) {
	text, err := os.ReadFile(s.scheduleTimePath(repo))
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(string(text)))
}

func (s *Service) writeScheduleTime(repo *github.Repository, t time.Time) error {
	path := s.scheduleTimePath(repo)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(t.UTC().Format(time.RFC3339)+"\n"), 0600)
}

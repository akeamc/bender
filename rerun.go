package main

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/go-github/v88/github"
	"github.com/sqlbunny/errors"
)

var mergeQueueBranch = regexp.MustCompile("^gh-readonly-queue/([^/]+)/")

func pushEvent(repo *github.Repository, branch, sha string, installationID int64) *Event {
	cacheBranch := branch
	if m := mergeQueueBranch.FindStringSubmatch(branch); m != nil {
		cacheBranch = m[1]
		log.Printf("branch '%s' is from merge queue, using target branch '%s' for cache", branch, cacheBranch)
	}
	return &Event{
		Event:          "push",
		Attributes:     map[string]string{"branch": branch},
		Repo:           repo,
		SHA:            sha,
		InstallationID: installationID,
		Cache: []string{
			fmt.Sprintf("branch-%s", cacheBranch),
			fmt.Sprintf("branch-%s", *repo.DefaultBranch),
		},
		Trusted: true,
	}
}

func pullRequestEvent(repo *github.Repository, pr *github.PullRequest, installationID int64) *Event {
	return &Event{
		Event:          "pull_request",
		Attributes:     map[string]string{"branch": *pr.Base.Ref},
		Repo:           repo,
		PullRequest:    pr,
		CloneURL:       *pr.Head.Repo.CloneURL,
		SHA:            *pr.Head.SHA,
		InstallationID: installationID,
		Cache: []string{
			fmt.Sprintf("pr-%d", *pr.Number),
			fmt.Sprintf("branch-%s", *pr.Base.Ref),
			fmt.Sprintf("branch-%s", *repo.DefaultBranch),
		},
		Trusted: isPRTrusted(repo, pr),
	}
}

// checkExternalID says what started the job. GitHub keeps it with the check run
// and gives it back when someone asks for a rerun, so Bender stores nothing.
func (j *Job) checkExternalID() string {
	if j.PullRequest != nil {
		return fmt.Sprintf("pull_request/%d", j.PullRequest.GetNumber())
	}
	if j.Event.Event == "schedule" {
		return "schedule/" + j.Attributes["cron"]
	}
	return "push/" + j.Attributes["branch"]
}

// rerunEvent rebuilds the event behind a check run, for that one job. GitHub
// only lets people with write access ask for a rerun.
func (s *Service) rerunEvent(ctx context.Context, gh *github.Client, repo *github.Repository, run *github.CheckRun, installationID int64) (*Event, error) {
	name, ok := strings.CutPrefix(run.GetName(), "ci/")
	if !ok || name == "" {
		return nil, errors.Errorf("check run '%s' is not a job", run.GetName())
	}

	var event *Event
	kind, value, _ := strings.Cut(run.GetExternalID(), "/")
	switch kind {
	case "push":
		event = pushEvent(repo, value, run.GetHeadSHA(), installationID)
	case "schedule":
		event = scheduleEvent(repo, run.GetHeadSHA(), value, installationID)
	case "pull_request":
		number, err := strconv.Atoi(value)
		if err != nil {
			return nil, errors.Errorf("bad external id '%s'", run.GetExternalID())
		}
		pr, _, err := gh.PullRequests.Get(ctx, repo.GetOwner().GetLogin(), repo.GetName(), number)
		if err != nil {
			return nil, err
		}
		event = pullRequestEvent(repo, pr, installationID)
		// The PR may have newer commits by now.
		event.SHA = run.GetHeadSHA()
	default:
		return nil, errors.Errorf("bad external id '%s'", run.GetExternalID())
	}
	event.Rerun = name
	return event, nil
}

// rerunSuite rebuilds the events behind a commit's newest check runs.
func (s *Service) rerunSuite(ctx context.Context, gh *github.Client, repo *github.Repository, suite *github.CheckSuite, installationID int64) ([]*Event, error) {
	opts := &github.ListCheckRunsOptions{
		Filter:      github.Ptr("latest"),
		ListOptions: github.ListOptions{PerPage: 100},
	}
	var events []*Event
	for {
		runs, resp, err := gh.Checks.ListCheckRunsCheckSuite(ctx, repo.GetOwner().GetLogin(), repo.GetName(), suite.GetID(), opts)
		if err != nil {
			return nil, err
		}
		for _, run := range runs.CheckRuns {
			event, err := s.rerunEvent(ctx, gh, repo, run, installationID)
			if err != nil {
				return nil, err
			}
			events = append(events, event)
		}
		if resp.NextPage == 0 {
			return events, nil
		}
		opts.Page = resp.NextPage
	}
}

package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/go-github/v88/github"
	"github.com/sqlbunny/errors"
)

// Variables rather than constants so tests can shrink them.
var (
	statusRetryInitialDelay = time.Second
	statusRetryMaxDelay     = 5 * time.Minute
	// Give up on an update after this long. GitHub outages rarely last longer,
	// and a status that shows up hours late is more confusing than useful.
	statusRetryGiveUp = 2 * time.Hour
)

// checkState is a check run's status, or its conclusion once it's completed.
type checkState string

const (
	checkQueued     checkState = "queued"
	checkInProgress checkState = "in_progress"
	checkSuccess    checkState = "success"
	checkFailure    checkState = "failure"
	checkCancelled  checkState = "cancelled"
	checkSkipped    checkState = "skipped"
)

// GitHub doesn't document its limit on titles, so stay well below 255.
const checkTitleMax = 140

type statusUpdate struct {
	gh          *github.Client
	job         *Job
	owner, repo string
	url         string
	state       checkState
	title       string
	summary     string
	text        string
	at          time.Time
	annotations []*github.CheckRunAnnotation // Not yet sent.
	posted      bool                         // Only annotations are left.
}

type statusSlot struct {
	// next is the newest update not yet sent, if any. A newer update replaces
	// it: there's no point sending a state GitHub would immediately forget.
	next *statusUpdate
	// wake interrupts the worker's retry sleep when next changes.
	wake chan struct{}
}

// statusSender posts check runs to GitHub in the background, retrying
// transient failures with exponential backoff.
//
// There's at most one worker per job, which sends updates strictly one
// after another, so an older update can never land after a newer one: if an
// earlier "queued" is still being retried when the final "success" is set,
// the worker drops the "queued" and sends the "success" instead.
//
// The zero value is ready to use.
type statusSender struct {
	mu    sync.Mutex
	slots map[*Job]*statusSlot
}

func (ss *statusSender) set(u *statusUpdate) {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	if ss.slots == nil {
		ss.slots = make(map[*Job]*statusSlot)
	}
	slot, ok := ss.slots[u.job]
	if ok {
		// A worker is already running for this job; hand it the new update.
		slot.next = u
		select {
		case slot.wake <- struct{}{}:
		default:
		}
		return
	}
	slot = &statusSlot{next: u, wake: make(chan struct{}, 1)}
	ss.slots[u.job] = slot
	go ss.worker(u.job, slot)
}

// take returns the next update to send, or nil (removing the slot, so the
// worker exits) if there is none.
func (ss *statusSender) take(job *Job, slot *statusSlot) *statusUpdate {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	u := slot.next
	slot.next = nil
	if u == nil {
		delete(ss.slots, job)
	}
	return u
}

// superseded reports whether a newer update is waiting.
func (ss *statusSender) superseded(slot *statusSlot) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return slot.next != nil
}

func (ss *statusSender) worker(job *Job, slot *statusSlot) {
	for {
		u := ss.take(job, slot)
		if u == nil {
			return
		}
		ss.send(slot, u)
	}
}

// send posts u, retrying until it succeeds, fails permanently, times out, or
// a newer update for the same job supersedes it.
func (ss *statusSender) send(slot *statusSlot, u *statusUpdate) {
	start := time.Now()
	delay := statusRetryInitialDelay
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := u.step(ctx)
		cancel()
		if err == nil {
			if len(u.annotations) == 0 {
				return
			}
			continue
		}
		if !isRetryableGithubError(err) {
			log.Printf("error setting %s status for job %s, not retrying: %v", u.state, u.job.ID, err)
			return
		}
		if time.Since(start)+delay > statusRetryGiveUp {
			log.Printf("error setting %s status for job %s, giving up after %d attempts: %v", u.state, u.job.ID, attempt, err)
			return
		}
		log.Printf("error setting %s status for job %s (attempt %d), retrying in %s: %v", u.state, u.job.ID, attempt, delay, err)

		select {
		case <-slot.wake:
		case <-time.After(delay):
		}
		if ss.superseded(slot) {
			log.Printf("dropping %s status for job %s: superseded by a newer one", u.state, u.job.ID)
			return
		}
		delay = min(delay*2, statusRetryMaxDelay)
	}
}

// isRetryableGithubError reports whether a GitHub API error is likely
// transient. Server errors (5xx), 429 and network errors are retried; other
// 4xx responses mean the request itself is bad and retrying won't help.
func isRetryableGithubError(err error) bool {
	var errResp *github.ErrorResponse
	if errors.As(err, &errResp) && errResp.Response != nil {
		code := errResp.Response.StatusCode
		return code >= 500 || code == http.StatusTooManyRequests
	}
	return true
}

// checkRunUpdate adds the start time, which go-github leaves out. Without it
// GitHub counts the time spent in the queue as run time.
type checkRunUpdate struct {
	github.UpdateCheckRunOptions
	StartedAt *github.Timestamp `json:"started_at,omitempty"`
}

func (u *statusUpdate) output(annotations []*github.CheckRunAnnotation) *github.CheckRunOutput {
	o := &github.CheckRunOutput{Title: &u.title, Summary: &u.summary, Annotations: annotations}
	if u.text != "" {
		o.Text = &u.text
	}
	return o
}

// step never resends a batch: GitHub appends.
func (u *statusUpdate) step(ctx context.Context) error {
	if !u.posted {
		err := u.post(ctx)
		u.posted = err == nil
		return err
	}

	n := min(len(u.annotations), annotationBatch)
	_, _, err := u.gh.Checks.UpdateCheckRun(ctx, u.owner, u.repo, u.job.checkRunID, github.UpdateCheckRunOptions{
		Name:   "ci/" + u.job.Name,
		Output: u.output(u.annotations[:n]),
	})
	if err == nil {
		u.annotations = u.annotations[n:]
	}
	return err
}

// post creates the job's check run, or updates it if it exists. Only the job's
// worker calls it, so checkRunID needs no lock.
func (u *statusUpdate) post(ctx context.Context) error {
	opts := checkRunUpdate{
		UpdateCheckRunOptions: github.UpdateCheckRunOptions{
			Name:       "ci/" + u.job.Name,
			DetailsURL: &u.url,
			ExternalID: github.Ptr(u.job.checkExternalID()),
			Output:     u.output(nil),
		},
	}
	switch u.state {
	case checkQueued:
		opts.Status = github.Ptr("queued")
	case checkInProgress:
		opts.Status = github.Ptr("in_progress")
		opts.StartedAt = &github.Timestamp{Time: u.at}
	default:
		opts.Status = github.Ptr("completed")
		opts.Conclusion = github.Ptr(string(u.state))
		opts.CompletedAt = &github.Timestamp{Time: u.at}
	}

	if u.job.checkRunID == 0 {
		run, _, err := u.gh.Checks.CreateCheckRun(ctx, u.owner, u.repo, github.CreateCheckRunOptions{
			Name:        opts.Name,
			HeadSHA:     u.job.SHA,
			DetailsURL:  opts.DetailsURL,
			ExternalID:  opts.ExternalID,
			Status:      opts.Status,
			Conclusion:  opts.Conclusion,
			StartedAt:   opts.StartedAt,
			CompletedAt: opts.CompletedAt,
			Output:      opts.Output,
		})
		if err == nil {
			u.job.checkRunID = run.GetID()
		}
		return err
	}

	path := fmt.Sprintf("repos/%s/%s/check-runs/%d", u.owner, u.repo, u.job.checkRunID)
	req, err := u.gh.NewRequest(ctx, http.MethodPatch, path, opts)
	if err != nil {
		return err
	}
	_, err = u.gh.Do(req, nil)
	return err
}

// setStatus queues a check run update for the job. It returns immediately; the
// update is sent (and retried) in the background.
func (s *Service) setStatus(gh *github.Client, j *Job, state checkState, title string, annotations ...*github.CheckRunAnnotation) {
	if r := []rune(title); len(r) > checkTitleMax {
		title = string(r[:checkTitleMax-1]) + "…"
	}
	now := time.Now()
	url := fmt.Sprintf("%s/jobs/%s", s.config.ExternalURL, j.ID)
	text := ""
	if !j.StartedAt.IsZero() {
		var err error
		if text, err = checkLog(filepath.Join(s.config.DataDir, "logs", j.ID), j.token); err != nil {
			log.Printf("failed to read the log of job %s: %v", j.ID, err)
		}
	}
	at := now
	if state == checkInProgress && !j.StartedAt.IsZero() {
		at = j.StartedAt // Repeated while the job runs.
	}
	s.statuses.set(&statusUpdate{
		gh:    gh,
		job:   j,
		owner: *j.Repo.Owner.Login,
		repo:  *j.Repo.Name,
		url:   url,
		state: state,
		title: title,
		at:    at,

		summary:     checkSummary(j, title, url, now),
		text:        text,
		annotations: annotations,
	})
}

// Call stop before setting another status.
func (s *Service) showLog(gh *github.Client, j *Job, logs *os.File) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(checkLogInterval)
		defer ticker.Stop()
		var shown int64
		for {
			select {
			case <-quit:
				return
			case <-ticker.C:
			}
			if stat, err := logs.Stat(); err == nil && stat.Size() != shown {
				shown = stat.Size()
				s.setStatus(gh, j, checkInProgress, "Running")
			}
		}
	}()
	return func() {
		close(quit)
		<-done
	}
}

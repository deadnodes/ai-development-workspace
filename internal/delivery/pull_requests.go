package delivery

import (
	"context"
	"time"
)

// PullRequestObserver reads PR identity even when its source branch was deleted.
// It does not bind that historical source to a deployable branch.
type PullRequestObserver interface {
	ObservePullRequest(context.Context, Connection, string, int) (PullRequestObservation, error)
}
type PullRequestObservation struct {
	Number                                           int
	BaseRepositoryID, HeadRepositoryID               int64
	URL, Title, State, Head, Base, HeadSHA, MergeSHA string
	CreatedAt, MergedAt                              time.Time
	Draft                                            bool
	Author, MergedBy                                 string
	UpdatedAt                                        time.Time
	ApprovalState                                    string
	ApprovalsCount                                   int
	Approvers                                        []string
	// Description is only matched against IDs and keys. It is never stored.
	Description string
}

// PullRequestHistoryObserver reads every PR of a repository, whatever its branch.
type PullRequestHistoryObserver interface {
	// ListUpdatedPullRequests returns one page of at most 100 PRs updated at or
	// after the given time, oldest update first, and whether the page was full.
	ListUpdatedPullRequests(ctx context.Context, c Connection, repo string, updatedAfter time.Time, page int) ([]PullRequestObservation, bool, error)
	PullRequestCommits(ctx context.Context, c Connection, repo string, number int) ([]CommitInfo, error)
}

// RateLimitError says when the provider accepts requests again.
type RateLimitError struct {
	RetryAfter time.Duration
	Err        error
}

func (e *RateLimitError) Error() string { return e.Err.Error() }
func (e *RateLimitError) Unwrap() error { return e.Err }

// ScopedGitObserver reads only a bound branch and its latest PRs.
type ScopedGitObserver interface {
	ObserveBranch(context.Context, Connection, string, string) (BranchInfo, error)
	DiscoverBranchPullRequests(context.Context, Connection, string, string) ([]PullRequestObservation, error)
}

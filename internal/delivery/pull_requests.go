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
}

// ScopedGitObserver reads only a bound branch and its latest PRs.
type ScopedGitObserver interface {
	ObserveBranch(context.Context, Connection, string, string) (BranchInfo, error)
	DiscoverBranchPullRequests(context.Context, Connection, string, string) ([]PullRequestObservation, error)
}

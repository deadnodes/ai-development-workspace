package domain

import "time"

type ListMergeRequestsRequest struct {
	ProductID       string `json:"product_id"`
	RepositoryID    string `json:"repository_id,omitempty"`
	State           string `json:"state,omitempty"`
	Author          string `json:"author,omitempty"`
	UpdatedFrom     string `json:"updated_from,omitempty"`
	UpdatedTo       string `json:"updated_to,omitempty"`
	Link            string `json:"link,omitempty"`
	FeatureID       string `json:"feature_id,omitempty"`
	Query           string `json:"q,omitempty"`
	WithDescription bool   `json:"with_description,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
}

type MergeRequestItem struct {
	ID                     string     `json:"id"`
	RepositoryID           string     `json:"repository_id"`
	RegisteredRepositoryID string     `json:"registered_repository_id"`
	Repository             string     `json:"repository"`
	Number                 int        `json:"number"`
	URL                    string     `json:"url"`
	Title                  string     `json:"title"`
	Description            *string    `json:"description,omitempty"`
	State                  string     `json:"state"`
	Draft                  bool       `json:"draft"`
	Author                 string     `json:"author"`
	MergedBy               string     `json:"merged_by,omitempty"`
	SourceBranch           string     `json:"source_branch"`
	TargetBranch           string     `json:"target_branch"`
	HeadSHA                string     `json:"head_sha"`
	MergeSHA               string     `json:"merge_sha,omitempty"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
	MergedAt               *time.Time `json:"merged_at,omitempty"`
	CommitCount            int        `json:"commit_count"`
	FeatureRefs            []string   `json:"feature_refs,omitempty"`
	HistoryLinkResult
}

// HistoryLinkResult names the Feature and the rule that found it: manual,
// feature_line, integration, jira_key, or merge_request for a commit. Without
// feature_id the record is unlinked; candidates are the Features the rule could
// not choose between.
type HistoryLinkResult struct {
	FeatureID        string   `json:"feature_id,omitempty"`
	ProductID        string   `json:"product_id,omitempty"`
	IntegrationID    string   `json:"integration_id,omitempty"`
	LinkRule         string   `json:"link_rule,omitempty"`
	Candidates       []string `json:"candidates,omitempty"`
	LinkedElsewhere  bool     `json:"linked_elsewhere,omitempty"`
	HiddenCandidates bool     `json:"hidden_candidates,omitempty"`
}

type ListCommitsRequest struct {
	ProductID    string `json:"product_id"`
	RepositoryID string `json:"repository_id,omitempty"`
	Author       string `json:"author,omitempty"`
	LandedFrom   string `json:"landed_from,omitempty"`
	LandedTo     string `json:"landed_to,omitempty"`
	MergeRequest string `json:"merge_request,omitempty"`
	Link         string `json:"link,omitempty"`
	FeatureID    string `json:"feature_id,omitempty"`
	Query        string `json:"q,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Cursor       string `json:"cursor,omitempty"`
}

// CommitItem is a commit of the base branch. LandedAt is when its merge request
// was merged; for a commit without one it is the commit date.
type CommitItem struct {
	ID                     string    `json:"id"`
	RepositoryID           string    `json:"repository_id"`
	RegisteredRepositoryID string    `json:"registered_repository_id"`
	Repository             string    `json:"repository"`
	Branch                 string    `json:"branch"`
	SHA                    string    `json:"sha"`
	Message                string    `json:"message"`
	Author                 string    `json:"author"`
	URL                    string    `json:"url"`
	CommittedAt            time.Time `json:"committed_at"`
	LandedAt               time.Time `json:"landed_at"`
	MergeRequestNumber     int       `json:"merge_request_number,omitempty"`
	MergeRequestURL        string    `json:"merge_request_url,omitempty"`
	FeatureRefs            []string  `json:"feature_refs,omitempty"`
	HistoryLinkResult
}

// FeatureHistory holds the newest merge requests and direct commits of a
// Feature; the totals count all of them.
type FeatureHistory struct {
	MergeRequests      []MergeRequestItem `json:"merge_requests"`
	MergeRequestsTotal int                `json:"merge_requests_total"`
	Commits            []CommitItem       `json:"commits"`
	CommitsTotal       int                `json:"commits_total"`
}

type CommitPage struct {
	Items      []CommitItem          `json:"items"`
	NextCursor string                `json:"next_cursor,omitempty"`
	Sync       []RepositorySyncState `json:"sync"`
}

type RepositorySyncState struct {
	RepositoryID  string     `json:"repository_id"`
	Repository    string     `json:"repository"`
	Since         time.Time  `json:"since"`
	Cursor        time.Time  `json:"cursor"`
	BackfillDone  bool       `json:"backfill_done"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	LastErrorAt   *time.Time `json:"last_error_at,omitempty"`
}

type MergeRequestPage struct {
	Items      []MergeRequestItem    `json:"items"`
	NextCursor string                `json:"next_cursor,omitempty"`
	Sync       []RepositorySyncState `json:"sync"`
}

type ListUnlinkedWorkRequest struct {
	ProductID   string   `json:"product_id"`
	UpdatedFrom string   `json:"updated_from,omitempty"`
	UpdatedTo   string   `json:"updated_to,omitempty"`
	KeyPrefixes []string `json:"key_prefixes,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Cursor      string   `json:"cursor,omitempty"`
}

type UnlinkedWorkPage struct {
	Items      []UnlinkedWorkGroup `json:"items"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

type UnlinkedWorkGroup struct {
	Key                string                 `json:"key"`
	LinkProblem        string                 `json:"link_problem,omitempty"`
	MergeRequests      []UnlinkedMergeRequest `json:"merge_requests"`
	MergeRequestsTotal int                    `json:"merge_requests_total"`
	KnownPrefix        bool                   `json:"known_prefix"`
	ExistingFeatures   []UnlinkedFeatureRef   `json:"existing_features"`
	MentionedIn        []UnlinkedFeatureRef   `json:"mentioned_in"`
}

type UnlinkedMergeRequest struct {
	ID          string     `json:"-"`
	Repository  string     `json:"repository"`
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	State       string     `json:"state"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	MergedAt    *time.Time `json:"merged_at,omitempty"`
	CommitCount int        `json:"commit_count"`
	URL         string     `json:"url"`
}

type UnlinkedFeatureRef struct {
	ID        string `json:"id"`
	ProductID string `json:"product_id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
}

// ParseTimeOrDate accepts RFC 3339 or YYYY-MM-DD (midnight UTC).
func ParseTimeOrDate(value string) (time.Time, error) {
	if at, err := time.Parse(time.DateOnly, value); err == nil {
		return at, nil
	}
	return time.Parse(time.RFC3339, value)
}

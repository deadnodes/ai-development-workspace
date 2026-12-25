package domain

import "time"

type ListMergeRequestsRequest struct {
	ProductID    string `json:"product_id"`
	RepositoryID string `json:"repository_id,omitempty"`
	State        string `json:"state,omitempty"`
	Author       string `json:"author,omitempty"`
	UpdatedFrom  string `json:"updated_from,omitempty"`
	UpdatedTo    string `json:"updated_to,omitempty"`
	Query        string `json:"q,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Cursor       string `json:"cursor,omitempty"`
}

type MergeRequestItem struct {
	ID           string     `json:"id"`
	RepositoryID string     `json:"repository_id"`
	Repository   string     `json:"repository"`
	Number       int        `json:"number"`
	URL          string     `json:"url"`
	Title        string     `json:"title"`
	State        string     `json:"state"`
	Draft        bool       `json:"draft"`
	Author       string     `json:"author"`
	MergedBy     string     `json:"merged_by,omitempty"`
	SourceBranch string     `json:"source_branch"`
	TargetBranch string     `json:"target_branch"`
	HeadSHA      string     `json:"head_sha"`
	MergeSHA     string     `json:"merge_sha,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	MergedAt     *time.Time `json:"merged_at,omitempty"`
	CommitCount  int        `json:"commit_count"`
	FeatureRefs  []string   `json:"feature_refs,omitempty"`
}

type ListCommitsRequest struct {
	ProductID    string `json:"product_id"`
	RepositoryID string `json:"repository_id,omitempty"`
	Author       string `json:"author,omitempty"`
	LandedFrom   string `json:"landed_from,omitempty"`
	LandedTo     string `json:"landed_to,omitempty"`
	MergeRequest string `json:"merge_request,omitempty"`
	Query        string `json:"q,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Cursor       string `json:"cursor,omitempty"`
}

// CommitItem is a commit of the base branch. LandedAt is when its merge request
// was merged; for a commit without one it is the commit date.
type CommitItem struct {
	ID                 string    `json:"id"`
	RepositoryID       string    `json:"repository_id"`
	Repository         string    `json:"repository"`
	Branch             string    `json:"branch"`
	SHA                string    `json:"sha"`
	Message            string    `json:"message"`
	Author             string    `json:"author"`
	URL                string    `json:"url"`
	CommittedAt        time.Time `json:"committed_at"`
	LandedAt           time.Time `json:"landed_at"`
	MergeRequestNumber int       `json:"merge_request_number,omitempty"`
	MergeRequestURL    string    `json:"merge_request_url,omitempty"`
	FeatureRefs        []string  `json:"feature_refs,omitempty"`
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

// ParseTimeOrDate accepts RFC 3339 or YYYY-MM-DD (midnight UTC).
func ParseTimeOrDate(value string) (time.Time, error) {
	if at, err := time.Parse(time.DateOnly, value); err == nil {
		return at, nil
	}
	return time.Parse(time.RFC3339, value)
}

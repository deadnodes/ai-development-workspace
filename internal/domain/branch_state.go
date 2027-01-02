package domain

import "time"

// FeatureBranchState is a small browser read of the latest branch observations.
type FeatureBranchState struct {
	Items []BranchStateItem `json:"items"`
}

type BranchStateItem struct {
	IntegrationID   string    `json:"integration_id"`
	RepositoryID    string    `json:"repository_id"`
	Branch          string    `json:"branch"`
	HeadCommit      string    `json:"head_commit"`
	MainCommit      string    `json:"main_commit"`
	Ahead           int       `json:"ahead"`
	Behind          int       `json:"behind"`
	BehindTruncated bool      `json:"behind_truncated"`
	Status          string    `json:"status"`
	ObservedAt      time.Time `json:"observed_at"`
}

type FeatureBranchStateRequest struct {
	FeatureID         string
	RestrictProducts  bool
	AllowedProductIDs []string
}

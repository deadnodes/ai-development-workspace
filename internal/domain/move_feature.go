package domain

type MoveFeatureRequest struct {
	DryRun             bool `json:"dry_run"`
	AttachRepositories bool `json:"attach_repositories"`
}

type MoveFeatureCollection struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

type MoveFeatureRepository struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type MoveFeatureResult struct {
	FromProductID string                  `json:"from_product_id,omitempty"`
	ToProductID   string                  `json:"to_product_id,omitempty"`
	Feature       Feature                 `json:"feature"`
	Moves         []MoveFeatureCollection `json:"moves"`
	BlockedBy     []MoveFeatureCollection `json:"blocked_by"`
	Repositories  []MoveFeatureRepository `json:"repositories"`
}

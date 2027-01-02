package domain

// StateSummary answers "what is there and is it finished" for every visible
// Product. It is not a State export.
type StateSummary struct {
	Features []FeatureSummary `json:"features"`
	// Truncated is true when MaxStateSummaryFeatures cut the list.
	Truncated bool `json:"truncated"`
}
type FeatureSummary struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

const MaxStateSummaryFeatures = 5000

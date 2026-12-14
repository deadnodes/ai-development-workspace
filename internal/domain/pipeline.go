package domain

import (
	"encoding/json"
	"time"
)

type ListPipelinesRequest struct {
	Source        string `json:"source,omitempty"`
	JobPath       string `json:"job_path,omitempty"`
	ProductID     string `json:"product_id"`
	ProfileID     string `json:"profile_id,omitempty"`
	Status        string `json:"status,omitempty"`
	EnvironmentID string `json:"environment_id,omitempty"`
	Query         string `json:"q,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
}

type Pipeline struct {
	Build           Build           `json:"build"`
	Deployments     []Deployment    `json:"deployments"`
	Status          string          `json:"status"`
	Stages          []PipelineStage `json:"stages"`
	CommitURL       string          `json:"commit_url,omitempty"`
	StartedAt       *time.Time      `json:"started_at,omitempty"`
	FinishedAt      *time.Time      `json:"finished_at,omitempty"`
	DurationSeconds int64           `json:"duration_seconds,omitempty"`
}

type PipelineStage struct {
	Kind           string   `json:"kind"`
	EnvironmentID  string   `json:"environment_id,omitempty"`
	EntityID       string   `json:"entity_id,omitempty"`
	RawStatus      string   `json:"raw_status"`
	FailureCode    string   `json:"failure_code,omitempty"`
	Status         string   `json:"status"`
	Label          string   `json:"label"`
	Hint           string   `json:"hint,omitempty"`
	AllowedActions []string `json:"allowed_actions,omitempty"`
}

type PipelinePage struct {
	Items         []Pipeline                `json:"items"`
	NextCursor    string                    `json:"next_cursor,omitempty"`
	Profiles      []string                  `json:"profiles"`
	Environments  []string                  `json:"environments"`
	JenkinsBuilds []JenkinsBuildObservation `json:"-"`
	JenkinsJobs   []JenkinsJob              `json:"-"`
	JenkinsSource bool                      `json:"-"`
}

func (p PipelinePage) MarshalJSON() ([]byte, error) {
	type page struct {
		Items         []Pipeline                 `json:"items"`
		NextCursor    string                     `json:"next_cursor,omitempty"`
		Profiles      []string                   `json:"profiles"`
		Environments  []string                   `json:"environments"`
		JenkinsBuilds *[]JenkinsBuildObservation `json:"jenkins_builds,omitempty"`
		JenkinsJobs   *[]JenkinsJob              `json:"jenkins_jobs,omitempty"`
	}
	out := page{Items: p.Items, NextCursor: p.NextCursor, Profiles: p.Profiles, Environments: p.Environments}
	if p.JenkinsSource {
		builds := p.JenkinsBuilds
		jobs := p.JenkinsJobs
		if builds == nil {
			builds = []JenkinsBuildObservation{}
		}
		if jobs == nil {
			jobs = []JenkinsJob{}
		}
		out.JenkinsBuilds = &builds
		out.JenkinsJobs = &jobs
	}
	return json.Marshal(out)
}

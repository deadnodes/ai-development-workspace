package jenkins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

const maxJobs = 50

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrValidation, fmt.Sprintf(format, args...))
}
func missing(kind, id string) error {
	return fmt.Errorf("%w: %s %q", domain.ErrNotFound, kind, id)
}
func decode(data map[string]any, v any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return invalid("invalid data")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("invalid fields: %v", err)
	}
	return nil
}
func secretRef(ref string) bool {
	return (strings.HasPrefix(ref, "env:") && len(ref) > 4 && !strings.ContainsAny(ref[4:], " /\n\r\t")) || (strings.HasPrefix(ref, "file:/") && len(ref) > 6 && !strings.ContainsAny(ref, "\n\r"))
}

// Config validates the create command without persisting it. Core adds the
// connection and its optional Product grant in one transaction.
func Config(data map[string]any) (string, delivery.Connection, error) {
	var in struct {
		Name     string `json:"name"`
		BaseURL  string `json:"base_url"`
		TokenRef string `json:"token_ref"`
		CARef    string `json:"ca_ref"`
	}
	if err := decode(data, &in); err != nil {
		return "", delivery.Connection{}, err
	}
	u, err := url.Parse(in.BaseURL)
	if strings.TrimSpace(in.Name) == "" || !strings.HasPrefix(in.TokenRef, "file:/") || !secretRef(in.TokenRef) || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", delivery.Connection{}, invalid("name, HTTPS base_url and file: token_ref required")
	}
	if in.CARef != "" && (!strings.HasPrefix(in.CARef, "file:/") || !secretRef(in.CARef)) {
		return "", delivery.Connection{}, invalid("ca_ref must reference a PEM file under RCP_SECRET_DIR")
	}
	return strings.TrimSpace(in.Name), delivery.Connection{ProviderKind: "jenkins", APIURL: strings.TrimRight(in.BaseURL, "/"), TokenRef: in.TokenRef, CARef: in.CARef}, nil
}

func New(client *jenkinsprovider.Provider, interval, retention time.Duration) plugin.Plugin {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	connection := plugin.ConnectionKind{
		Kind: "jenkins", Title: "Jenkins", Action: "create_jenkins_connection", Config: Config,
		Fields: []plugin.Field{{Name: "name", Label: "Name", Required: true}, {Name: "base_url", Label: "Base URL", Required: true, Hint: "HTTPS"}, {Name: "token_ref", Label: "Token reference", Required: true, Hint: "file:/run/secrets/..."}, {Name: "ca_ref", Label: "CA reference", Hint: "Optional PEM file"}},
	}
	if client != nil {
		connection.Client = client
	}
	return plugin.Plugin{
		ID: "jenkins", Title: "Jenkins", About: "Read-only watched job and build history.", Page: "plugins/jenkins.js",
		InUse: func(st *domain.State) bool {
			if len(st.JenkinsJobs) != 0 {
				return true
			}
			for _, c := range st.GitHubConnections {
				if c.Config.ProviderKind == "jenkins" {
					return true
				}
			}
			return false
		},
		Connections: []plugin.ConnectionKind{connection},
		Actions: []plugin.Action{
			{Name: "create_jenkins_connection", Scope: "", Required: []string{"name", "base_url", "token_ref"}, Properties: map[string]any{"base_url": str(), "token_ref": str(), "ca_ref": str()}, Guide: connectionGuide, MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"}},
			{Name: "watch_jenkins_job", Scope: "product_id", Required: []string{"connection_id", "job_path"}, Properties: map[string]any{"job_path": str(), "image_parameter": str(), "repository_id": str()}, Guide: watchGuide, MutableCollections: []string{"jenkins_jobs"}, AppendCollections: []string{"events"}, Apply: watch},
			{Name: "unwatch_jenkins_job", Scope: "product_id", Required: []string{"job_id"}, Properties: map[string]any{"job_id": str()}, Guide: unwatchGuide, MutableCollections: []string{"jenkins_jobs", "jenkins_build_observations"}, AppendCollections: []string{"events"}, Apply: unwatch},
		},
		Jobs: []plugin.Job{{Name: "jenkins_poll", Interval: interval, Timeout: 50*25*time.Second + 5*time.Second, Run: func(ctx context.Context, host plugin.Host) error {
			return PollOnce(ctx, host, client, time.Now().UTC(), retention)
		}}},
		Pipelines: &plugin.PipelineSource{Name: "jenkins", List: ListPipelines},
		Guide:     "Jenkins watches read-only job history. Grant its connection to a Product, watch a job, and use list_pipelines with source jenkins to review recorded builds. Switching the plugin off preserves its records.",
	}
}

func watch(_ context.Context, host plugin.Host, st *domain.State, c domain.Command, m domain.Meta) (any, error) {
	var in struct {
		ConnectionID   string `json:"connection_id"`
		JobPath        string `json:"job_path"`
		RepositoryID   string `json:"repository_id"`
		ImageParameter string `json:"image_parameter"`
	}
	if err := decode(c.Data, &in); err != nil {
		return nil, err
	}
	conn, err := host.GrantedConnection(st, in.ConnectionID, c.ProductID)
	if err != nil {
		return nil, err
	}
	if conn.Config.ProviderKind != "jenkins" {
		return nil, invalid("Jenkins connection required")
	}
	if _, err := jenkinsprovider.ValidateJobPath(in.JobPath); err != nil {
		return nil, invalid("valid Jenkins job_path required")
	}
	if in.RepositoryID != "" && !host.Repository(st, in.RepositoryID, c.ProductID) {
		return nil, invalid("repository must belong to product")
	}
	for _, j := range st.JenkinsJobs {
		if j.ProductID == c.ProductID && j.ConnectionID == in.ConnectionID && j.JobPath == in.JobPath {
			return nil, invalid("Jenkins job already watched")
		}
	}
	if len(st.JenkinsJobs) >= maxJobs {
		return nil, invalid("at most 50 Jenkins jobs can be watched per instance")
	}
	v := domain.JenkinsJob{Meta: m, ConnectionID: in.ConnectionID, JobPath: in.JobPath, RepositoryID: in.RepositoryID, ImageParameter: strings.TrimSpace(in.ImageParameter)}
	st.JenkinsJobs = append(st.JenkinsJobs, v)
	return v, nil
}

func unwatch(_ context.Context, _ plugin.Host, st *domain.State, c domain.Command, _ domain.Meta) (any, error) {
	var in struct {
		JobID string `json:"job_id"`
	}
	if err := decode(c.Data, &in); err != nil {
		return nil, err
	}
	found := false
	jobs := st.JenkinsJobs[:0]
	for _, j := range st.JenkinsJobs {
		if j.ID == in.JobID && j.ProductID == c.ProductID {
			found = true
		} else {
			jobs = append(jobs, j)
		}
	}
	if !found {
		return nil, missing("Jenkins job", in.JobID)
	}
	st.JenkinsJobs = jobs
	rows := st.JenkinsBuildObservations[:0]
	for _, row := range st.JenkinsBuildObservations {
		if row.JobID != in.JobID {
			rows = append(rows, row)
		}
	}
	st.JenkinsBuildObservations = rows
	return map[string]string{"removed_job_id": in.JobID}, nil
}

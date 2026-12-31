package jenkins

import (
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

type pipelineCursor struct {
	Product, Query, Status, JobPath string
	StartedAt                       time.Time
	Number                          int
	ID                              string
}

// ListPipelines reads only stored Jenkins observations. Core checks Product
// visibility and plugin state before calling it.
func ListPipelines(st *domain.State, in domain.ListPipelinesRequest) (domain.PipelinePage, error) {
	out := domain.PipelinePage{Items: []domain.Pipeline{}, Profiles: []string{}, Environments: []string{}, JenkinsSource: true}
	if in.ProfileID != "" || in.EnvironmentID != "" {
		return out, invalid("profile and environment filters are unavailable for Jenkins")
	}
	var cursor pipelineCursor
	if in.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		if len(in.Cursor) > 2048 || err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Product != in.ProductID || cursor.Query != in.Query || cursor.Status != in.Status || cursor.JobPath != in.JobPath {
			return out, invalid("invalid Jenkins pipeline cursor")
		}
	}
	jobs := map[string]bool{}
	for _, j := range st.JenkinsJobs {
		if j.ProductID == in.ProductID {
			out.JenkinsJobs = append(out.JenkinsJobs, j)
			jobs[j.ID] = true
		}
	}
	q := strings.ToLower(in.Query)
	for _, b := range st.JenkinsBuildObservations {
		if b.ProductID != in.ProductID || !jobs[b.JobID] || in.Status != "" && b.Status != in.Status || in.JobPath != "" && b.JobPath != in.JobPath && !strings.HasPrefix(b.JobPath, in.JobPath+"/") {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(b.JobPath), q) && !strings.Contains(strings.ToLower(b.Branch), q) && !strings.HasPrefix(strings.ToLower(b.SHA), q) && !strings.Contains(strings.ToLower(b.Author), q) && !strings.Contains(strings.ToLower(b.Image), q) {
			continue
		}
		if in.Cursor != "" && (b.StartedAt.After(cursor.StartedAt) || b.StartedAt.Equal(cursor.StartedAt) && (b.Number > cursor.Number || b.Number == cursor.Number && b.ID >= cursor.ID)) {
			continue
		}
		out.JenkinsBuilds = append(out.JenkinsBuilds, b)
	}
	sort.Slice(out.JenkinsBuilds, func(i, j int) bool {
		a, b := out.JenkinsBuilds[i], out.JenkinsBuilds[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.After(b.StartedAt)
		}
		if a.Number != b.Number {
			return a.Number > b.Number
		}
		return a.ID > b.ID
	})
	if len(out.JenkinsBuilds) > in.Limit {
		out.JenkinsBuilds = out.JenkinsBuilds[:in.Limit]
		last := out.JenkinsBuilds[len(out.JenkinsBuilds)-1]
		raw, _ := json.Marshal(pipelineCursor{in.ProductID, in.Query, in.Status, in.JobPath, last.StartedAt, last.Number, last.ID})
		out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	sort.Slice(out.JenkinsJobs, func(i, j int) bool { return out.JenkinsJobs[i].JobPath < out.JenkinsJobs[j].JobPath })
	return out, nil
}

package jenkins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func connection(st *domain.State, id string) *domain.GitHubConnection {
	for i := range st.GitHubConnections {
		if st.GitHubConnections[i].ID == id {
			return &st.GitHubConnections[i]
		}
	}
	return nil
}

// PollOnce polls at most 50 watched jobs. A failed job is isolated from other jobs.
// A poll that changes nothing (same builds, same error) writes nothing. Builds that the
// retention pass would prune (not among the latest three of a job and older than the
// retention window) are not imported, so pruning is not undone by the next poll.
func PollOnce(ctx context.Context, host plugin.Host, client *jenkinsprovider.Provider, now time.Time, retention time.Duration) error {
	if client == nil {
		return nil
	}
	var st domain.State
	err := host.View(ctx, func(all *domain.State) error {
		st.JenkinsJobs = slices.Clone(all.JenkinsJobs)
		st.PluginChoices = slices.Clone(all.PluginChoices)
		st.GitHubConnections = slices.Clone(all.GitHubConnections)
		st.ConnectionGrants = slices.Clone(all.ConnectionGrants)
		st.JenkinsBuildObservations = slices.Clone(all.JenkinsBuildObservations)
		sort.Slice(st.JenkinsJobs, func(i, j int) bool { return st.JenkinsJobs[i].ID < st.JenkinsJobs[j].ID })
		if len(st.JenkinsJobs) > maxJobs {
			st.JenkinsJobs = st.JenkinsJobs[:maxJobs]
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !host.Enabled(&st, "jenkins", "") {
		return nil
	}
	for _, job := range st.JenkinsJobs {
		on := false
		if err := host.View(ctx, func(current *domain.State) error {
			on = host.Enabled(current, "jenkins", job.ProductID)
			return nil
		}); err != nil {
			return err
		}
		if !on {
			continue
		}
		conn := connection(&st, job.ConnectionID)
		var builds []jenkinsprovider.Build
		msg := ""
		if conn == nil || conn.Config.ProviderKind != "jenkins" {
			msg = "Jenkins connection unavailable"
		} else if _, e := host.GrantedConnection(&st, job.ConnectionID, job.ProductID); e != nil {
			msg = "Jenkins connection is not granted to product"
		} else {
			ctxJob, cancel := context.WithTimeout(ctx, 25*time.Second)
			var pollErr error
			builds, pollErr = client.ReadJob(ctxJob, conn.Config, job.JobPath, job.ImageParameter)
			cancel()
			builds = retainedJenkinsBuilds(builds, now, retention)
			if pollErr != nil {
				msg = "Jenkins poll failed: " + pollErr.Error()
				if r := []rune(msg); len(r) > 300 {
					msg = string(r[:300])
				}
			}
		}
		if !jobChanged(&st, job, builds, msg) {
			continue
		}
		if e := host.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"jenkins_jobs", "jenkins_build_observations"}}, func(cur *domain.State) error {
			if !host.Enabled(cur, "jenkins", job.ProductID) {
				return nil
			}
			applyPoll(cur, job, builds, msg, now)
			return nil
		}); e != nil {
			return e
		}
	}
	return nil
}

func rowIndex(st *domain.State, job domain.JenkinsJob, path string, number int) int {
	for i := range st.JenkinsBuildObservations {
		r := &st.JenkinsBuildObservations[i]
		if r.ProductID == job.ProductID && r.JobID == job.ID && r.JobPath == path && r.Number == number {
			return i
		}
	}
	return -1
}

func buildPath(job domain.JenkinsJob, b jenkinsprovider.Build) string {
	if strings.TrimSpace(b.JobPath) != "" {
		return b.JobPath
	}
	return job.JobPath
}

func jobChanged(st *domain.State, job domain.JenkinsJob, builds []jenkinsprovider.Build, msg string) bool {
	for _, j := range st.JenkinsJobs {
		if j.ID == job.ID {
			if j.LastError != msg {
				return true
			}
			break
		}
	}
	if msg != "" {
		return false
	}
	for _, b := range builds {
		i := rowIndex(st, job, buildPath(job, b), b.Number)
		if i < 0 || st.JenkinsBuildObservations[i].ContentHash != b.ContentHash {
			return true
		}
	}
	return false
}

func applyPoll(cur *domain.State, job domain.JenkinsJob, builds []jenkinsprovider.Build, msg string, now time.Time) {
	ji := -1
	for i := range cur.JenkinsJobs {
		if cur.JenkinsJobs[i].ID == job.ID {
			ji = i
			break
		}
	}
	if ji < 0 {
		return
	}
	cur.JenkinsJobs[ji].LastError = msg
	cur.JenkinsJobs[ji].LastPolledAt = now
	if msg != "" {
		return
	}
	for _, b := range builds {
		path := buildPath(job, b)
		found := rowIndex(cur, job, path, b.Number)
		if found >= 0 && cur.JenkinsBuildObservations[found].ContentHash == b.ContentHash {
			continue
		}
		row := domain.JenkinsBuildObservation{Meta: domain.Meta{ID: newID(), ProductID: job.ProductID, CreatedAt: now, UpdatedAt: now}, ConnectionID: job.ConnectionID, JobID: job.ID, JobPath: path, Number: b.Number, URL: b.URL, Status: b.Status, RawResult: b.RawResult, Building: b.Building, SHA: b.SHA, Branch: b.Branch, Author: b.Author, Image: b.Image, RepositoryID: job.RepositoryID, StartedAt: b.StartedAt, DurationSeconds: b.DurationSeconds, ContentHash: b.ContentHash, ObservedAt: now, LastSeenAt: now}
		if found >= 0 {
			row.ID = cur.JenkinsBuildObservations[found].ID
			row.CreatedAt = cur.JenkinsBuildObservations[found].CreatedAt
			cur.JenkinsBuildObservations[found] = row
		} else {
			cur.JenkinsBuildObservations = append(cur.JenkinsBuildObservations, row)
		}
	}
}

func retainedJenkinsBuilds(builds []jenkinsprovider.Build, now time.Time, retention time.Duration) []jenkinsprovider.Build {
	if retention <= 0 {
		return builds
	}
	cutoff := now.Add(-retention)
	byPath := map[string][]jenkinsprovider.Build{}
	for _, b := range builds {
		byPath[b.JobPath] = append(byPath[b.JobPath], b)
	}
	out := make([]jenkinsprovider.Build, 0, len(builds))
	for _, group := range byPath {
		sort.SliceStable(group, func(i, j int) bool { return group[i].Number > group[j].Number })
		for i, b := range group {
			if i < 3 || !b.StartedAt.Before(cutoff) {
				out = append(out, b)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].JobPath != out[j].JobPath {
			return out[i].JobPath < out[j].JobPath
		}
		return out[i].Number > out[j].Number
	})
	return out
}

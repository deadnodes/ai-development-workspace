package application

import (
	"context"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/domain"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

// maxJenkinsJobs bounds watched jobs per instance; watch_jenkins_job rejects more, so every watch is polled.
const maxJenkinsJobs = 50

// PollJenkinsOnce polls at most 50 watched jobs. A failed job is isolated from other jobs.
// A poll that changes nothing (same builds, same error) writes nothing. Builds that the
// retention pass would prune (not among the latest three of a job and older than the
// retention window) are not imported, so pruning is not undone by the next poll.
func (s *Service) PollJenkinsOnce(ctx context.Context, now time.Time, retention time.Duration) error {
	if s.jenkinsProvider == nil {
		return nil
	}
	scoped, ok := s.store.(interface {
		UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	})
	if !ok {
		return nil
	}
	st, err := s.store.Read(ctx)
	if err != nil {
		return err
	}
	jobs := append([]domain.JenkinsJob(nil), st.JenkinsJobs...)
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].ID < jobs[j].ID })
	if len(jobs) > maxJenkinsJobs {
		jobs = jobs[:maxJenkinsJobs]
	}
	for _, job := range jobs {
		conn := connection(&st, job.ConnectionID)
		var builds []jenkinsprovider.Build
		msg := ""
		if conn == nil || conn.Config.ProviderKind != "jenkins" {
			msg = "Jenkins connection unavailable"
		} else if _, e := scopedConnection(&st, job.ConnectionID, job.ProductID); e != nil {
			msg = "Jenkins connection is not granted to product"
		} else {
			ctxJob, cancel := context.WithTimeout(ctx, 25*time.Second)
			var pollErr error
			builds, pollErr = s.jenkinsProvider.ReadJob(ctxJob, conn.Config, job.JobPath, job.ImageParameter)
			cancel()
			builds = retainedJenkinsBuilds(builds, now, retention)
			if pollErr != nil {
				msg = "Jenkins poll failed: " + pollErr.Error()
				if r := []rune(msg); len(r) > 300 {
					msg = string(r[:300])
				}
			}
		}
		if !jenkinsJobChanged(&st, job, builds, msg) {
			continue
		}
		if e := scoped.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"jenkins_jobs", "jenkins_build_observations"}}, func(cur *domain.State) error {
			applyJenkinsPoll(cur, job, builds, msg, now)
			return nil
		}); e != nil {
			return e
		}
		if fresh, e := s.store.Read(ctx); e == nil {
			st = fresh
		}
	}
	return nil
}

func jenkinsRowIndex(st *domain.State, job domain.JenkinsJob, path string, number int) int {
	for i := range st.JenkinsBuildObservations {
		r := &st.JenkinsBuildObservations[i]
		if r.ProductID == job.ProductID && r.ConnectionID == job.ConnectionID && r.JobPath == path && r.Number == number {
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

func jenkinsJobChanged(st *domain.State, job domain.JenkinsJob, builds []jenkinsprovider.Build, msg string) bool {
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
		i := jenkinsRowIndex(st, job, buildPath(job, b), b.Number)
		if i < 0 || st.JenkinsBuildObservations[i].ContentHash != b.ContentHash {
			return true
		}
	}
	return false
}

func applyJenkinsPoll(cur *domain.State, job domain.JenkinsJob, builds []jenkinsprovider.Build, msg string, now time.Time) {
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
		found := jenkinsRowIndex(cur, job, path, b.Number)
		if found >= 0 && cur.JenkinsBuildObservations[found].ContentHash == b.ContentHash {
			continue
		}
		row := domain.JenkinsBuildObservation{Meta: domain.Meta{ID: id(), ProductID: job.ProductID, CreatedAt: now, UpdatedAt: now}, ConnectionID: job.ConnectionID, JobID: job.ID, JobPath: path, Number: b.Number, URL: b.URL, Status: b.Status, RawResult: b.RawResult, Building: b.Building, SHA: b.SHA, Branch: b.Branch, Author: b.Author, Image: b.Image, RepositoryID: job.RepositoryID, StartedAt: b.StartedAt, DurationSeconds: b.DurationSeconds, ContentHash: b.ContentHash, ObservedAt: now, LastSeenAt: now}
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

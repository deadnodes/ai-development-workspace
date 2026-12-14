package application

import (
	"context"
	"sort"
	"time"

	"releasecontrol/internal/domain"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

// PollJenkinsOnce polls at most 50 watched jobs. A failed job is isolated from other jobs.
func (s *Service) PollJenkinsOnce(ctx context.Context, now time.Time) error {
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
	if len(jobs) > 50 {
		jobs = jobs[:50]
	}
	for _, job := range jobs {
		conn := connection(&st, job.ConnectionID)
		var builds []jenkinsprovider.Build
		var pollErr error
		if conn == nil || conn.Config.ProviderKind != "jenkins" {
			pollErr = ErrNotFound
		} else if _, e := scopedConnection(&st, job.ConnectionID, job.ProductID); e != nil {
			pollErr = e
		} else {
			ctxJob, cancel := context.WithTimeout(ctx, 25*time.Second)
			builds, pollErr = s.jenkinsProvider.ReadJob(ctxJob, conn.Config, job.JobPath, job.ImageParameter)
			cancel()
		}
		if pollErr != nil {
			msg := "Jenkins poll failed"
			if conn == nil {
				msg = "Jenkins connection unavailable"
			} else if _, e := scopedConnection(&st, job.ConnectionID, job.ProductID); e != nil {
				msg = "Jenkins connection is not granted to product"
			}
			if e := scoped.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"jenkins_jobs"}}, func(cur *domain.State) error {
				for i := range cur.JenkinsJobs {
					if cur.JenkinsJobs[i].ID == job.ID && cur.JenkinsJobs[i].LastError != msg {
						cur.JenkinsJobs[i].LastError = msg
						cur.JenkinsJobs[i].LastPolledAt = now
						break
					}
				}
				return nil
			}); e != nil {
				return e
			}
			continue
		}
		if e := scoped.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"jenkins_jobs", "jenkins_build_observations"}}, func(cur *domain.State) error {
			ji := -1
			for i := range cur.JenkinsJobs {
				if cur.JenkinsJobs[i].ID == job.ID {
					ji = i
					break
				}
			}
			if ji < 0 {
				return nil
			}
			changed := cur.JenkinsJobs[ji].LastError != ""
			cur.JenkinsJobs[ji].LastError = ""
			for _, b := range builds {
				found := -1
				for i := range cur.JenkinsBuildObservations {
					r := &cur.JenkinsBuildObservations[i]
					if r.ProductID == job.ProductID && r.ConnectionID == job.ConnectionID && r.JobPath == b.JobPath && r.Number == b.Number {
						found = i
						break
					}
				}
				if found >= 0 && cur.JenkinsBuildObservations[found].ContentHash == b.ContentHash {
					if cur.JenkinsBuildObservations[found].LastSeenAt.Before(now) {
						cur.JenkinsBuildObservations[found].LastSeenAt = now
						changed = true
					}
					continue
				}
				row := domain.JenkinsBuildObservation{Meta: domain.Meta{ID: id(), ProductID: job.ProductID, CreatedAt: now}, ConnectionID: job.ConnectionID, JobID: job.ID, JobPath: job.JobPath, Number: b.Number, URL: b.URL, Status: b.Status, RawResult: b.RawResult, Building: b.Building, SHA: b.SHA, Branch: b.Branch, Author: b.Author, Image: b.Image, RepositoryID: job.RepositoryID, StartedAt: b.StartedAt, DurationSeconds: b.DurationSeconds, ContentHash: b.ContentHash, ObservedAt: now, LastSeenAt: now}
				if found >= 0 {
					row.ID = cur.JenkinsBuildObservations[found].ID
					cur.JenkinsBuildObservations[found] = row
				} else {
					cur.JenkinsBuildObservations = append(cur.JenkinsBuildObservations, row)
				}
				changed = true
			}
			if changed {
				cur.JenkinsJobs[ji].LastPolledAt = now
			}
			return nil
		}); e != nil {
			return e
		}
	}
	return nil
}

package application

import (
	"context"
	"errors"
	"releasecontrol/internal/domain"
	"sort"
	"time"
)

var errNoRuntimePrune = errors.New("runtime observation prune became idle")

// PruneRuntimeObservations plans without a write and revalidates its bounded batch under the writer
// lock. Events are implicitly append-only in StateMutationScope.
func (s *Service) PruneRuntimeObservations(ctx context.Context, now time.Time, retention time.Duration) error {
	if retention == 0 {
		return nil
	}
	cutoff := now.Add(-retention)
	var candidates map[string]map[string]bool
	if err := s.view(ctx, func(st *domain.State) error {
		candidates = s.prunableObservations(st, cutoff, 5000)
		candidates["runtime_observations"] = domain.PrunableRuntimeObservations(st, cutoff, 5000)
		return nil
	}); err != nil || candidateCount(candidates) == 0 {
		return err
	}
	boundObservationCandidates(candidates, 5000)
	scoped, ok := s.store.(interface {
		UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	})
	// Never silently fall back to a whole-state mutation for this maintenance pass.
	if !ok {
		return nil
	}
	kinds := []string{"runtime_observations", "git_observations", "merge_request_observations", "commit_status_observations", "jenkins_build_observations", "runtime_snapshots"}
	err := scoped.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: kinds}, func(st *domain.State) error {
		current := s.prunableObservations(st, cutoff, 5000)
		remove := map[string]map[string]bool{}
		for _, kind := range kinds {
			if kind == "runtime_observations" {
				remove[kind] = domain.RevalidateRuntimeObservationCandidates(st, candidates[kind], cutoff)
				continue
			}
			for id := range current[kind] {
				if candidates[kind][id] {
					if remove[kind] == nil {
						remove[kind] = map[string]bool{}
					}
					remove[kind][id] = true
				}
			}
		}
		count := candidateCount(remove)
		if count == 0 {
			return errNoRuntimePrune
		}
		deleted := map[string]int{}
		for _, kind := range kinds {
			deleted[kind] = len(remove[kind])
			switch kind {
			case "runtime_observations":
				st.RuntimeObservations = filterRows(st.RuntimeObservations, remove[kind], func(r domain.RuntimeObservation) string { return r.ID })
			case "git_observations":
				st.GitObservations = filterRows(st.GitObservations, remove[kind], func(r domain.GitObservation) string { return r.ID })
			case "merge_request_observations":
				st.MergeRequestObservations = filterRows(st.MergeRequestObservations, remove[kind], func(r domain.MergeRequestObservation) string { return r.ID })
			case "commit_status_observations":
				st.CommitStatusObservations = filterRows(st.CommitStatusObservations, remove[kind], func(r domain.CommitStatusObservation) string { return r.ID })
			case "jenkins_build_observations":
				st.JenkinsBuildObservations = filterRows(st.JenkinsBuildObservations, remove[kind], func(r domain.JenkinsBuildObservation) string { return r.ID })
			case "runtime_snapshots":
				st.RuntimeSnapshots = filterRows(st.RuntimeSnapshots, remove[kind], func(r domain.RuntimeSnapshot) string { return r.ID })
			}
		}
		st.Events = append(st.Events, domain.Event{ID: id(), Actor: "system/runtime-observer", Action: "prune_observation_history", At: now, Data: domain.Command{Data: map[string]any{"deleted": deleted, "cutoff": cutoff.Format(time.RFC3339Nano)}}})
		return nil
	})
	if errors.Is(err, errNoRuntimePrune) {
		return nil
	}
	return err
}

// prunableObservations leaves out the builds of a plugin that is off: they stay
// until it is on again and must not use up the limit of one pass.
func (s *Service) prunableObservations(st *domain.State, cutoff time.Time, limit int) map[string]map[string]bool {
	visible := *st
	visible.JenkinsBuildObservations = nil
	for _, row := range st.JenkinsBuildObservations {
		if s.Enabled(st, "jenkins", row.ProductID) {
			visible.JenkinsBuildObservations = append(visible.JenkinsBuildObservations, row)
		}
	}
	return domain.PrunableObservations(&visible, cutoff, limit)
}

func candidateCount(m map[string]map[string]bool) int {
	n := 0
	for _, ids := range m {
		n += len(ids)
	}
	return n
}

func boundObservationCandidates(m map[string]map[string]bool, limit int) {
	remaining := limit
	for _, kind := range []string{"runtime_observations", "git_observations", "merge_request_observations", "commit_status_observations", "jenkins_build_observations", "runtime_snapshots"} {
		ids := make([]string, 0, len(m[kind]))
		for id := range m[kind] {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if remaining <= 0 {
				delete(m[kind], id)
			} else {
				remaining--
			}
		}
	}
}
func filterRows[T any](rows []T, remove map[string]bool, id func(T) string) []T {
	out := rows[:0]
	for _, r := range rows {
		if !remove[id(r)] {
			out = append(out, r)
		}
	}
	return out
}

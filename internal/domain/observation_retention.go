package domain

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// PrunableObservations applies the shared latest-three plus age rule to the
// append-only observation collections. Results are bounded and keyed by ID.
func PrunableObservations(st *State, cutoff time.Time, limit int) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	prune := func(kind string, rows []observationRow, protected map[string]bool) {
		if limit <= 0 {
			return
		}
		groups := map[string][]observationRow{}
		for i, r := range rows {
			r.seq = i
			groups[r.key] = append(groups[r.key], r)
		}
		old := map[string]bool{}
		for _, group := range groups {
			sort.SliceStable(group, func(i, j int) bool {
				if group[i].at.Equal(group[j].at) {
					return group[i].seq > group[j].seq
				}
				return group[i].at.After(group[j].at)
			})
			if len(group) <= 3 {
				continue
			}
			for _, r := range group[3:] {
				old[r.id] = true
			}
		}
		out[kind] = map[string]bool{}
		for _, r := range rows {
			if len(out[kind]) >= limit {
				break
			}
			if old[r.id] && r.at.Before(cutoff) && !protected[r.id] {
				out[kind][r.id] = true
			}
		}
	}
	git := make([]observationRow, 0, len(st.GitObservations))
	for _, r := range st.GitObservations {
		git = append(git, observationRow{r.ID, strings.Join([]string{r.ProductID, r.IntegrationID, r.RepositoryID, r.Branch}, "\x00"), r.ObservedAt, 0})
	}
	prune("git_observations", git, nil)
	mr := make([]observationRow, 0, len(st.MergeRequestObservations))
	for _, r := range st.MergeRequestObservations {
		at := r.LastSeenAt
		if at.IsZero() {
			at = r.ObservedAt
		}
		mr = append(mr, observationRow{r.ID, strings.Join([]string{r.ProductID, r.IntegrationID, r.RepositoryID, r.RegisteredRepositoryID, r.ConnectionRef, r.ProviderBaseURL, itoa(r.IID)}, "\x00"), at, 0})
	}
	prune("merge_request_observations", mr, nil)
	cs := make([]observationRow, 0, len(st.CommitStatusObservations))
	for _, r := range st.CommitStatusObservations {
		at := r.LastSeenAt
		if at.IsZero() {
			at = r.ObservedAt
		}
		cs = append(cs, observationRow{r.ID, strings.Join([]string{r.ProductID, r.IntegrationID, r.RepositoryID, r.RegisteredRepositoryID, r.ConnectionRef, r.ProviderBaseURL, r.SHA}, "\x00"), at, 0})
	}
	prune("commit_status_observations", cs, nil)
	jenkinsGroups := map[string][]JenkinsBuildObservation{}
	for _, r := range st.JenkinsBuildObservations {
		key := strings.Join([]string{r.ProductID, r.ConnectionID, r.JobID, r.JobPath}, "\x00")
		jenkinsGroups[key] = append(jenkinsGroups[key], r)
	}
	out["jenkins_build_observations"] = map[string]bool{}
	for _, group := range jenkinsGroups {
		sort.SliceStable(group, func(i, j int) bool {
			if group[i].Number != group[j].Number {
				return group[i].Number > group[j].Number
			}
			return group[i].ID > group[j].ID
		})
		if len(group) <= 3 {
			continue
		}
		for _, r := range group[3:] {
			at := r.StartedAt
			if at.IsZero() {
				at = r.ObservedAt
			}
			if at.Before(cutoff) && len(out["jenkins_build_observations"]) < limit {
				out["jenkins_build_observations"][r.ID] = true
			}
		}
	}
	protected := runtimeSnapshotWitnesses(st)
	snaps := make([]observationRow, 0, len(st.RuntimeSnapshots))
	for _, r := range st.RuntimeSnapshots {
		x := r.Runtime
		ns, app := "", ""
		if x.ArgoCD != nil {
			ns = x.ArgoCD.Namespace
			app = x.ArgoCD.Application
		}
		snaps = append(snaps, observationRow{r.ID, strings.Join([]string{r.ProductID, r.EnvironmentID, r.ApplicationID, x.Context, x.Namespace, x.Deployment, x.Container, ns, app}, "\x00"), x.ObservedAt, 0})
	}
	prune("runtime_snapshots", snaps, protected)
	return out
}

type observationRow struct {
	id, key string
	at      time.Time
	seq     int
}

func itoa(i int) string { return strconv.Itoa(i) }

// Historical snapshots carry no references except Argo sync events; artifact
// retention reads only current evidence, and older snapshots there only block
// as stale, so they are safe to prune by the shared rule.
func runtimeSnapshotWitnesses(st *State) map[string]bool {
	keep := map[string]bool{}
	for _, event := range st.ArgoCDSyncEvents {
		if event.SnapshotID != "" {
			keep[event.SnapshotID] = true
		}
	}
	return keep
}

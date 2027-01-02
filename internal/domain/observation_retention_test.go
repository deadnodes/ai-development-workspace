package domain

import (
	"fmt"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

func TestObservationRetentionLatestThreeByScopeAndAge(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	cutoff := now.Add(-48 * time.Hour)
	st := EmptyState()
	for i := 0; i < 5; i++ {
		at := cutoff.Add(-time.Duration(5-i) * time.Hour)
		st.GitObservations = append(st.GitObservations, GitObservation{Meta: Meta{ID: fmt.Sprintf("g%d", i), ProductID: "p", CreatedAt: at}, IntegrationID: "i", RepositoryID: "r", Branch: "main", ObservedAt: at})
		st.MergeRequestObservations = append(st.MergeRequestObservations, MergeRequestObservation{Meta: Meta{ID: fmt.Sprintf("m%d", i), ProductID: "p", CreatedAt: at}, IntegrationID: "i", RepositoryID: "r", RegisteredRepositoryID: "provider-repo", ProviderBaseURL: "https://git.example", IID: 1, ObservedAt: at, LastSeenAt: at})
		st.CommitStatusObservations = append(st.CommitStatusObservations, CommitStatusObservation{Meta: Meta{ID: fmt.Sprintf("c%d", i), ProductID: "p", CreatedAt: at}, IntegrationID: "i", RepositoryID: "r", RegisteredRepositoryID: "provider-repo", ProviderBaseURL: "https://git.example", ObservedAt: at, LastSeenAt: at})
		st.RuntimeSnapshots = append(st.RuntimeSnapshots, RuntimeSnapshot{Meta: Meta{ID: fmt.Sprintf("s%d", i), ProductID: "p", CreatedAt: at}, EnvironmentID: "e", ApplicationID: "a", Runtime: delivery.RuntimeSnapshot{Context: "ctx", Namespace: "ns", Deployment: "d", Container: "c", ObservedAt: at}})
	}
	// A second key is independent, and another Product has identical local IDs.
	st.GitObservations = append(st.GitObservations, GitObservation{Meta: Meta{ID: "other", ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", Branch: "feature", ObservedAt: cutoff.Add(-time.Hour)})
	st.GitObservations = append(st.GitObservations, GitObservation{Meta: Meta{ID: "foreign", ProductID: "other"}, IntegrationID: "i", RepositoryID: "r", Branch: "main", ObservedAt: cutoff.Add(-time.Hour)})
	got := PrunableObservations(&st, cutoff, 5000)
	for _, id := range []string{"g0", "g1", "m0", "m1", "c0", "c1", "s0", "s1"} {
		kind := id[:1]
		name := map[string]string{"g": "git_observations", "m": "merge_request_observations", "c": "commit_status_observations", "s": "runtime_snapshots"}[kind]
		if !got[name][id] {
			t.Fatalf("expected old non-latest row pruned: %s", id)
		}
	}
	for _, id := range []string{"g2", "g3", "g4", "m2", "m3", "m4", "c2", "c3", "c4", "s2", "s3", "s4", "other", "foreign"} {
		if got[map[byte]string{'g': "git_observations", 'm': "merge_request_observations", 'c': "commit_status_observations", 's': "runtime_snapshots"}[id[0]]][id] {
			t.Fatalf("retained/new independent row pruned: %s", id)
		}
	}
	new := EmptyState()
	for i := 0; i < 5; i++ {
		at := now.Add(-time.Duration(i) * time.Hour)
		new.GitObservations = append(new.GitObservations, GitObservation{Meta: Meta{ID: fmt.Sprint(i), ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", Branch: "main", ObservedAt: at})
		new.MergeRequestObservations = append(new.MergeRequestObservations, MergeRequestObservation{Meta: Meta{ID: fmt.Sprintf("nm%d", i), ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", RegisteredRepositoryID: "provider-repo", ProviderBaseURL: "https://git.example", IID: 1, ObservedAt: at, LastSeenAt: at})
		new.CommitStatusObservations = append(new.CommitStatusObservations, CommitStatusObservation{Meta: Meta{ID: fmt.Sprintf("nc%d", i), ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", RegisteredRepositoryID: "provider-repo", ProviderBaseURL: "https://git.example", ObservedAt: at, LastSeenAt: at})
		new.RuntimeSnapshots = append(new.RuntimeSnapshots, RuntimeSnapshot{Meta: Meta{ID: fmt.Sprintf("ns%d", i), ProductID: "p"}, EnvironmentID: "e", ApplicationID: "a", Runtime: delivery.RuntimeSnapshot{Context: "ctx", Namespace: "ns", Deployment: "d", Container: "c", ObservedAt: at}})
	}
	newerCandidates := PrunableObservations(&new, cutoff, 5000)
	for _, kind := range []string{"git_observations", "merge_request_observations", "commit_status_observations", "runtime_snapshots"} {
		if len(newerCandidates[kind]) != 0 {
			t.Fatalf("newer than cutoff %s rows pruned", kind)
		}
	}
	// Same scopes but a different application/environment key remain isolated.
	for i := 0; i < 5; i++ {
		at := cutoff.Add(-time.Duration(5-i) * time.Hour)
		new.RuntimeSnapshots = append(new.RuntimeSnapshots, RuntimeSnapshot{Meta: Meta{ID: fmt.Sprintf("other-s%d", i), ProductID: "p"}, EnvironmentID: "e", ApplicationID: "other-app", Runtime: delivery.RuntimeSnapshot{Context: "ctx", Namespace: "ns", Deployment: "d", Container: "c", ObservedAt: at}})
	}
	otherSnapshotCandidates := PrunableObservations(&new, cutoff, 5000)["runtime_snapshots"]
	if !otherSnapshotCandidates["other-s0"] || !otherSnapshotCandidates["other-s1"] || otherSnapshotCandidates["ns4"] {
		t.Fatal("runtime snapshot keys were not pruned independently")
	}
}

func TestRuntimeSnapshotArgoWitnessProtectedBeyondLatestThree(t *testing.T) {
	now := time.Now().UTC()
	st := EmptyState()
	st.ArgoCDSyncEvents = []ArgoCDSyncEvent{{Meta: Meta{ID: "ev", ProductID: "p"}, SnapshotID: "s0"}}
	for i := 0; i < 5; i++ {
		id := fmt.Sprint("s", i)
		image := "image:latest"
		if i == 0 {
			image = "registry.example/app@sha256:abc"
		}
		st.RuntimeSnapshots = append(st.RuntimeSnapshots, RuntimeSnapshot{Meta: Meta{ID: id, ProductID: "p"}, EnvironmentID: "e", ApplicationID: "a", Runtime: delivery.RuntimeSnapshot{ObservedAt: now.Add(-100 * time.Hour), WorkloadImage: image}})
	}
	got := PrunableObservations(&st, now.Add(-48*time.Hour), 5000)["runtime_snapshots"]
	if got["s0"] {
		t.Fatal("snapshot referenced by an Argo sync event was pruned")
	}
	if !got["s1"] {
		t.Fatal("old unreferenced snapshot outside latest three was retained")
	}
}

func TestCommitStatusRetentionIsPerSHA(t *testing.T) {
	now := time.Now().UTC()
	st := EmptyState()
	for i := 0; i < 4; i++ {
		at := now.Add(-time.Duration(100+i) * time.Hour)
		st.CommitStatusObservations = append(st.CommitStatusObservations, CommitStatusObservation{Meta: Meta{ID: fmt.Sprint("new", i), ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", CommitStatusSummary: delivery.CommitStatusSummary{SHA: "newsha"}, ObservedAt: at, LastSeenAt: at})
	}
	old := now.Add(-500 * time.Hour)
	st.CommitStatusObservations = append(st.CommitStatusObservations, CommitStatusObservation{Meta: Meta{ID: "oldpr", ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", CommitStatusSummary: delivery.CommitStatusSummary{SHA: "oldsha"}, ObservedAt: old, LastSeenAt: old})
	got := PrunableObservations(&st, now.Add(-48*time.Hour), 5000)["commit_status_observations"]
	if got["oldpr"] {
		t.Fatal("only status of another commit was pruned")
	}
	if len(got) != 1 || !got["new3"] {
		t.Fatalf("expected only the oldest fourth row of newsha pruned: %v", got)
	}
}

func TestObservationRetentionIsPerConnection(t *testing.T) {
	now := time.Now().UTC()
	st := EmptyState()
	add := func(id, connection string, age time.Duration) {
		at := now.Add(-age)
		st.MergeRequestObservations = append(st.MergeRequestObservations, MergeRequestObservation{Meta: Meta{ID: id, ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", ConnectionRef: connection, IID: 1, ObservedAt: at, LastSeenAt: at})
		st.CommitStatusObservations = append(st.CommitStatusObservations, CommitStatusObservation{Meta: Meta{ID: id, ProductID: "p"}, IntegrationID: "i", RepositoryID: "r", ConnectionRef: connection, CommitStatusSummary: delivery.CommitStatusSummary{SHA: "sha"}, ObservedAt: at, LastSeenAt: at})
	}
	add("a", "conn-a", 500*time.Hour)
	for i := range 4 {
		add(fmt.Sprint("b", i), "conn-b", time.Duration(100+i)*time.Hour)
	}
	got := PrunableObservations(&st, now.Add(-48*time.Hour), 5000)
	for _, kind := range []string{"merge_request_observations", "commit_status_observations"} {
		if len(got[kind]) != 1 || !got[kind]["b3"] {
			t.Errorf("%s: expected only the fourth row of conn-b pruned: %v", kind, got[kind])
		}
	}
}

func TestJenkinsRetentionKeepsLatestThreeBuildNumbers(t *testing.T) {
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st := EmptyState()
	for i := 1; i <= 6; i++ {
		at := cutoff.Add(-time.Hour)
		if i == 6 {
			at = cutoff.Add(time.Hour)
		}
		st.JenkinsBuildObservations = append(st.JenkinsBuildObservations, JenkinsBuildObservation{Meta: Meta{ID: fmt.Sprintf("j%d", i), ProductID: "p"}, ConnectionID: "c", JobPath: "folder/app", Number: i, StartedAt: at, LastSeenAt: at})
	}
	got := PrunableObservations(&st, cutoff, 100)["jenkins_build_observations"]
	if len(got) != 3 || !got["j1"] || !got["j2"] || !got["j3"] {
		t.Fatalf("expected old builds 1, 2, and 3 pruned, got %v", got)
	}
}

func TestJenkinsRetentionSmallJobsAndRecentBuilds(t *testing.T) {
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st := EmptyState()
	old := cutoff.Add(-72 * time.Hour)
	st.JenkinsBuildObservations = append(st.JenkinsBuildObservations,
		JenkinsBuildObservation{Meta: Meta{ID: "s1", ProductID: "p"}, ConnectionID: "c", JobPath: "small", Number: 1, StartedAt: old},
		JenkinsBuildObservation{Meta: Meta{ID: "s2", ProductID: "p"}, ConnectionID: "c", JobPath: "small", Number: 2, StartedAt: old})
	for i := 1; i <= 5; i++ {
		st.JenkinsBuildObservations = append(st.JenkinsBuildObservations, JenkinsBuildObservation{Meta: Meta{ID: fmt.Sprintf("r%d", i), ProductID: "p"}, ConnectionID: "c", JobPath: "recent", Number: i, StartedAt: cutoff.Add(time.Hour), LastSeenAt: cutoff.Add(time.Hour)})
	}
	if got := PrunableObservations(&st, cutoff, 100)["jenkins_build_observations"]; len(got) != 0 {
		t.Fatalf("expected nothing pruned, got %v", got)
	}
}

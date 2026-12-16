package application

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"releasecontrol/internal/domain"
)

func TestStatusFeatureCatalogAndCompletionGuard(t *testing.T) {
	s, m := fixture(t)
	for _, status := range []string{"custom", "ready", "completed", "archived", "blocked"} {
		reject(t, s, domain.Command{Action: "create_feature", ProductID: "p", Data: map[string]any{"title": "Invalid initial state", "goal": "Goal", "status": status}})
	}
	for _, status := range []string{"custom", "ready", "released", ""} {
		reject(t, s, domain.Command{Action: "update_feature", FeatureID: "f", Data: map[string]any{"status": status}})
	}
	reject(t, s, domain.Command{Action: "update_feature", FeatureID: "f", Data: map[string]any{"status": "completed"}})
	exec(t, s, domain.Command{Action: "create_feature", ID: "empty", ProductID: "p", Data: map[string]any{"title": "Empty", "goal": "Goal"}})
	reject(t, s, domain.Command{Action: "update_feature", FeatureID: "empty", Data: map[string]any{"status": "completed"}})
	exec(t, s, domain.Command{Action: "start_integration", IntegrationID: "i"})
	exec(t, s, domain.Command{Action: "complete_integration", IntegrationID: "i"})
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "f", Data: map[string]any{"status": "completed"}})
	if feature(&m.state, "f").Status != "completed" {
		t.Fatal("valid completion not retained")
	}
	exec(t, s, domain.Command{Action: "update_integration", IntegrationID: "i", Data: map[string]any{"remaining": []string{"new requirement"}}})
	if feature(&m.state, "f").Status != "active" || integration(&m.state, "i").Status != "working" {
		t.Fatal("editing ready work must reopen feature and integration")
	}
}

func TestStatusIntegrationTransitionsAreExplicit(t *testing.T) {
	s, m := fixture(t)
	for _, status := range []string{"ready", "released", "planned", "working", "custom"} {
		reject(t, s, domain.Command{Action: "create_integration", FeatureID: "f", Data: map[string]any{"title": "Injected state", "objective": "Goal", "status": status}})
	}
	for _, status := range []string{"ready", "released", "working"} {
		reject(t, s, domain.Command{Action: "update_integration", IntegrationID: "i", Data: map[string]any{"status": status}})
	}
	reject(t, s, domain.Command{Action: "complete_integration", IntegrationID: "i"})
	reject(t, s, domain.Command{Action: "transition_integration", IntegrationID: "i", Data: map[string]any{"status": "ready"}})
	reject(t, s, domain.Command{Action: "transition_integration", IntegrationID: "i", Data: map[string]any{"status": "custom"}})
	for _, status := range []string{"working", "implemented", "verifying", "ready"} {
		exec(t, s, domain.Command{Action: "transition_integration", IntegrationID: "i", Data: map[string]any{"status": status}})
		if integration(&m.state, "i").Status != status {
			t.Fatal("legal transition not applied")
		}
	}
	reject(t, s, domain.Command{Action: "transition_integration", IntegrationID: "i", Data: map[string]any{"status": "planned"}})
	reject(t, s, domain.Command{Action: "transition_integration", IntegrationID: "i", Data: map[string]any{"status": "released"}})
	// Only release execution sets this terminal value; a persisted released record
	// must reject subsequent generic command attempts to reopen or edit it.
	integration(&m.state, "i").Status = "released"
	for _, status := range []string{"planned", "working", "ready", "released"} {
		reject(t, s, domain.Command{Action: "transition_integration", IntegrationID: "i", Data: map[string]any{"status": status}})
	}
	reject(t, s, domain.Command{Action: "start_integration", IntegrationID: "i"})
	reject(t, s, domain.Command{Action: "update_integration", IntegrationID: "i", Data: map[string]any{"title": "Rewrite history"}})
}

func TestStatusServerOwnedFieldsCannotBeInjected(t *testing.T) {
	commands := []domain.Command{
		{Action: "record_finding", FeatureID: "f", Data: map[string]any{"title": "Issue", "severity": "major", "status": "open"}},
		{Action: "add_blocker", FeatureID: "f", Data: map[string]any{"body": "Wait", "status": "open"}},
		{Action: "create_gate", FeatureID: "f", Data: map[string]any{"title": "Verify", "reason": "Risk", "status": "pending"}},
		{Action: "plan_release", ProductID: "p", Data: map[string]any{"name": "Release", "integration_ids": []string{"i"}, "status": "planned"}},
		{Action: "start_integration", IntegrationID: "i", Data: map[string]any{"status": "working"}},
		{Action: "complete_integration", IntegrationID: "i", Data: map[string]any{"status": "ready"}},
	}
	for _, c := range commands {
		t.Run(c.Action, func(t *testing.T) {
			s, m := fixture(t)
			before := len(m.state.Events)
			c.Actor = "agent"
			_, err := s.Execute(context.Background(), c)
			if err == nil || !strings.Contains(err.Error(), "status is server-managed") {
				t.Fatalf("expected explicit server-owned status rejection, got %v", err)
			}
			if len(m.state.Events) != before {
				t.Fatal("invalid payload persisted an audit event")
			}
		})
	}
}

func TestStatusPullRequestsUseCatalog(t *testing.T) {
	s, _ := fixture(t)
	exec(t, s, domain.Command{Action: "create_repository", ID: "repo", ProductID: "p", Data: map[string]any{"name": "Source", "url": "https://example.test/source"}})
	for _, status := range []string{"", "custom", "ready", "APPROVED"} {
		reject(t, s, domain.Command{Action: "update_integration", IntegrationID: "i", Data: map[string]any{"pull_requests": []domain.PullRequest{{RepositoryID: "repo", ID: "42", Status: status}}}})
	}
	exec(t, s, domain.Command{Action: "update_integration", IntegrationID: "i", Data: map[string]any{"pull_requests": []domain.PullRequest{{RepositoryID: "repo", ID: "42", Status: "open"}}}})
}

func TestJiraKeysLabelEditsAndAtomicValidation(t *testing.T) {
	s, m := fixture(t)
	createdFeature := exec(t, s, domain.Command{Action: "create_feature", ProductID: "p", Data: map[string]any{"title": "Jira feature", "goal": "Goal", "jira_keys": []string{"proj-1"}}}).(domain.Feature)
	integ := exec(t, s, domain.Command{Action: "create_integration", FeatureID: createdFeature.ID, Data: map[string]any{"title": "Jira integration", "objective": "Ship", "jira_keys": []string{"proj-2"}}}).(domain.Integration)
	if createdFeature.JiraKeys[0] != "PROJ-1" || integ.JiraKeys[0] != "PROJ-2" {
		t.Fatal("create did not normalize keys")
	}
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: createdFeature.ID, Data: map[string]any{"jira_keys": []string{"proj-3"}}})
	featureKeys := slicesClone(feature(&m.state, createdFeature.ID).JiraKeys)
	reject(t, s, domain.Command{Action: "update_feature", FeatureID: createdFeature.ID, Data: map[string]any{"jira_keys": []string{"CHANGED-8", "https://jira/x"}}})
	if !reflect.DeepEqual(feature(&m.state, createdFeature.ID).JiraKeys, featureKeys) {
		t.Fatal("rejected feature update mutated stored key slice")
	}
	exec(t, s, domain.Command{Action: "update_integration", IntegrationID: integ.ID, Data: map[string]any{"jira_keys": []string{"proj-4"}}})
	before := slicesClone(integration(&m.state, integ.ID).JiraKeys)
	reject(t, s, domain.Command{Action: "update_integration", IntegrationID: integ.ID, Data: map[string]any{"jira_keys": []string{"CHANGED-7", "link:https://jira/x"}}})
	if !reflect.DeepEqual(integration(&m.state, integ.ID).JiraKeys, before) {
		t.Fatal("rejected update mutated stored key slice")
	}

	ready := integration(&m.state, integ.ID)
	ready.Status = "ready"
	parent := feature(&m.state, createdFeature.ID)
	parent.Status, parent.CompletedAt = "completed", &parent.UpdatedAt
	exec(t, s, domain.Command{Action: "update_integration", IntegrationID: integ.ID, Data: map[string]any{"jira_keys": []string{"PROJ-5"}}})
	ready = integration(&m.state, integ.ID)
	parent = feature(&m.state, createdFeature.ID)
	if ready.Status != "ready" || parent.Status != "completed" || parent.CompletedAt == nil {
		t.Fatal("ready label edit changed lifecycle")
	}
	ready.Status = "released"
	exec(t, s, domain.Command{Action: "update_integration", IntegrationID: integ.ID, Data: map[string]any{"jira_keys": []string{"PROJ-6"}}})
	reject(t, s, domain.Command{Action: "update_integration", IntegrationID: integ.ID, Data: map[string]any{"title": "forbidden"}})
	ready = integration(&m.state, integ.ID)
	if ready.Status != "released" {
		t.Fatal("released mixed edit changed record")
	}

	integration(&m.state, integ.ID).Status = "planned" // Make completion readiness fail after the original completion.
	parent = feature(&m.state, createdFeature.ID)
	parent.Status, parent.CompletedAt = "completed", &parent.UpdatedAt
	completedAt := *parent.CompletedAt
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: createdFeature.ID, Data: map[string]any{"jira_keys": []string{"PROJ-7"}}})
	parent = feature(&m.state, createdFeature.ID)
	if parent.Status != "completed" || parent.CompletedAt == nil || !parent.CompletedAt.Equal(completedAt) {
		t.Fatal("completed feature label edit changed lifecycle")
	}
	parent.Status, parent.ArchivedFrom = "archived", "completed"
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: createdFeature.ID, Data: map[string]any{"jira_keys": []string{}}})
	parent = feature(&m.state, createdFeature.ID)
	if parent.Status != "archived" || parent.ArchivedFrom != "completed" {
		t.Fatal("archived feature label edit changed lifecycle")
	}
}

func slicesClone(in []string) []string { return append([]string(nil), in...) }

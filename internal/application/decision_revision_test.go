package application

import (
	"context"
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

// Coarse clocks (Windows) give consecutive edits the same UpdatedAt; approval
// staleness must follow the revision counter, never the timestamp.
func TestIdeaApprovalStaleOnEqualTimestamps(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	parent := &domain.Feature{Meta: domain.Meta{ID: "idea", UpdatedAt: at}, Status: "idea", Revision: 3}
	question := &domain.Memory{Meta: domain.Meta{ID: "q"}, Question: &domain.QuestionDetails{DecisionFor: "idea_promotion", DecisionAction: "ready_for_execution", DecisionRevision: 3}}
	if !decisionMatches(question, parent, nil) {
		t.Fatal("approval bound to the current revision must match")
	}
	parent.Revision++ // edited within the same clock tick
	if parent.UpdatedAt != at || decisionMatches(question, parent, nil) {
		t.Fatal("approval must be stale after a revision change with an identical timestamp")
	}
}

func TestIdeaRequestSurvivesAnEditWithoutChanges(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		work := ownerWorkReviewOnStore(t, store)
		work.idea("idea")
		work.run(work.agent, "update_feature", "p", "idea", "", "", map[string]any{"problem": "P", "context": "C", "owner": "team", "priority": 1, "requirements": []string{"R"}, "constraints": []string{"L"}})
		read := func() (domain.Feature, func(string) string) {
			st, err := store.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			return *feature(&st, "idea"), func(id string) string { return questionByID(&st, id).Status }
		}
		request := func() string {
			return work.run(work.agent, "request_idea_promotion", "p", "idea", "", "", map[string]any{"rationale": "Proceed"}).(domain.Memory).ID
		}
		open := request()
		idea, _ := read()
		work.run(work.agent, "update_feature", "p", "idea", "", "", map[string]any{
			"title": idea.Title, "problem": idea.Problem, "goal": idea.Goal, "context": idea.Context, "owner": idea.Owner, "status": idea.Status,
			"priority": *idea.Priority, "requirements": idea.Requirements, "constraints": idea.Constraints, "repositories": []string{}, "jira_keys": []string{"PROJ-1"},
		})
		if same, status := read(); same.Revision != idea.Revision || status(open) != "open" {
			t.Fatalf("an edit without changes withdrew the request: %d -> %d, %s", idea.Revision, same.Revision, status(open))
		}
		for field, value := range map[string]any{"title": "T2", "problem": "P2", "goal": "G2", "context": "C2", "owner": "team2", "priority": 2, "requirements": []string{"R2"}, "constraints": []string{"L2"}} {
			work.run(work.agent, "update_feature", "p", "idea", "", "", map[string]any{field: value})
			if _, status := read(); status(open) != "withdrawn" {
				t.Fatalf("changed %s left the request open", field)
			}
			open = request()
		}
		work.run(work.owner, "answer_questions", "p", "", "", "", reviewAnswer(open, "approve"))
		if promoted, _ := read(); promoted.Status != "ready_for_execution" {
			t.Fatal(promoted.Status)
		}
	})
}

func TestIdeaRequestFollowsTheProductOwnerOnMove(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		work := ownerWorkReviewOnStore(t, store)
		work.run(work.owner, "create_product", "", "", "", "same", map[string]any{"name": "Same owner"})
		work.run(work.bob, "create_product", "", "", "", "other", map[string]any{"name": "Another owner"})
		work.idea("idea")
		request := func(product string) string {
			return work.run(work.agent, "request_idea_promotion", product, "idea", "", "", map[string]any{"rationale": "Proceed"}).(domain.Memory).ID
		}
		question := func(id string) domain.Memory {
			st, err := store.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			return *questionByID(&st, id)
		}
		move := func(product string) {
			work.run(work.owner, "move_feature", product, "idea", "", "", map[string]any{"dry_run": false, "attach_repositories": false})
		}
		open := request("p")
		move("same")
		if q := question(open); q.Status != "open" || q.ProductID != "same" {
			t.Fatalf("a move within one owner changed the request: %s %s", q.Status, q.ProductID)
		}
		move("other")
		if q := question(open); q.Status != "withdrawn" || q.Question.WithdrawnReason != supersededIdeaReason {
			t.Fatalf("the previous owner still has the request: %s", q.Status)
		}
		_, err := work.apply(work.owner, "answer_questions", "other", "", "", "", reviewAnswer(open, "approve"))
		expectWorkError(t, err, "forbidden")
		next := request("other")
		if q := question(next); q.Question.AddressedTo != "bob" {
			t.Fatalf("new request addressed to %s", q.Question.AddressedTo)
		}
		work.run(work.bob, "answer_questions", "other", "", "", "", reviewAnswer(next, "approve"))
		st, err := store.Read(context.Background())
		if err != nil || feature(&st, "idea").Status != "ready_for_execution" {
			t.Fatal("the new owner could not promote the idea", err)
		}
	})
}

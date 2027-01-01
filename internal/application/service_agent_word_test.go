package application

import (
	"context"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func serviceAgentCtx(id, responsible string) context.Context {
	return auth.WithPrincipal(context.Background(), auth.Principal{ID: id, Kind: "agent", Owner: responsible, Service: true, Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}})
}

func TestServiceAgentDoesNotAnswerForPerson(t *testing.T) {
	for _, kind := range []string{"question", "conflict", "decision"} {
		work := ownerWorkReviewFixture(t)
		data := reviewQuestion(false)
		data["kind"], data["recommendation"] = kind, "Keep it"
		question := work.run(work.bobAgent, "ask_question", "p", "f", "", "", data).(domain.Memory)
		stored := questionByID(&work.store.state, question.ID)
		stored.Question.AddressedTo = "alice"
		before := len(work.store.state.Memories)
		_, err := work.apply(serviceAgentCtx("agent/robot", "alice"), "answer_questions", "p", "", "", "", reviewAnswer(question.ID, ""))
		expectWorkError(t, err, "PERSON_REQUIRED")
		if got := questionByID(&work.store.state, question.ID); got.Status != "open" || len(work.store.state.Memories) != before {
			t.Fatalf("%s: refusal changed the record", kind)
		}
		work.run(work.agent, "answer_questions", "p", "", "", "", reviewAnswer(question.ID, ""))
		answer := questionByID(&work.store.state, question.ID).Question.Answer
		if answer.AnsweredBy != "agent/alice" || answer.AnsweredByUser != "alice" {
			t.Fatalf("%s: personal agent relay changed: %+v", kind, answer)
		}
	}
}

func TestServiceAgentDoesNotRelayDecisions(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	robot := serviceAgentCtx("agent/robot", "alice")
	work.idea("idea")
	promotion := work.run(work.agent, "request_idea_promotion", "p", "idea", "", "", map[string]any{"rationale": "Proceed"}).(domain.Memory)
	edge := work.run(work.agent, "propose_dependency", "p", "", "", "", map[string]any{"from_feature_id": "idea", "to_feature_id": "f", "type": "relates", "rationale": "Related"}).(domain.FeatureDependency)
	dependency := work.run(work.agent, "request_dependency_decision", "p", "", "", "", map[string]any{"dependency_id": edge.ID}).(domain.Memory)
	for _, question := range []domain.Memory{promotion, dependency} {
		_, err := work.apply(robot, "answer_questions", "p", "", "", "", reviewAnswer(question.ID, "approve"))
		expectWorkError(t, err, "PERSON_REQUIRED")
	}
	_, err := work.apply(robot, "update_feature", "p", "idea", "", "", map[string]any{"status": "ready_for_execution"})
	expectWorkError(t, err, "OWNER_APPROVAL_REQUIRED")
	_, err = work.apply(robot, "decide_dependency", "p", "", "", "", map[string]any{"dependency_id": edge.ID, "decision": "accept"})
	expectWorkError(t, err, "OWNER_APPROVAL_REQUIRED")
	if feature(&work.store.state, "idea").Status != "idea" {
		t.Fatal("idea promoted by a service agent")
	}
	// Another personal agent of the owner still relays both.
	chat := userCtx("agent/alice-chat", "agent", "alice", "member")
	for _, question := range []domain.Memory{dependency, promotion} {
		work.run(chat, "answer_questions", "p", "", "", "", reviewAnswer(question.ID, "approve"))
	}
	// The owner's own setting covers every agent.
	work.idea("second")
	work.run(work.owner, "set_idea_promotion", "p", "", "", "", map[string]any{"idea_promotion": "agent_allowed"})
	work.run(robot, "update_feature", "p", "second", "", "", map[string]any{"status": "ready_for_execution"})
}

func TestServiceAgentClosesVerifiedOwnerActionInItsOwnName(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	robot := serviceAgentCtx("agent/robot", "alice")
	question := work.run(work.agent, "ask_question", "p", "f", "i", "", ownerActionData()).(domain.Memory)
	answer := func(verdict, note string) map[string]any {
		return map[string]any{"answers": []map[string]any{{"question_id": question.ID, "text": "checked", "override": true, "validation": map[string]any{"verdict": verdict, "note": note}}}}
	}
	for _, data := range []map[string]any{answer("consistent", ""), answer("unclear", "No access yet")} {
		_, err := work.apply(robot, "answer_questions", "p", "", "", "", data)
		expectWorkError(t, err, "verification result")
	}
	_, err := work.apply(serviceAgentCtx("agent/other", "bob"), "answer_questions", "p", "", "", "", answer("consistent", "Access works"))
	expectWorkError(t, err, "forbidden")
	work.run(robot, "answer_questions", "p", "", "", "", answer("consistent", "Access works"))
	got := questionByID(&work.store.state, question.ID)
	if got.Status != "answered" || got.Question.Answer.AnsweredBy != "agent/robot" || got.Question.Answer.AnsweredByUser != "" {
		t.Fatalf("owner action answer: %+v", got.Question.Answer)
	}
	decision := work.store.state.Memories[len(work.store.state.Memories)-1]
	if decision.Kind != "decision" || decision.DecidedBy != "agent/robot" || decision.Actor != "agent/robot" {
		t.Fatalf("decision speaks for a person: %+v", decision)
	}
}

func TestServiceAgentWithdrawsOnlyItsOwnQuestion(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	robot := serviceAgentCtx("agent/robot", "alice")
	own := work.run(robot, "ask_question", "p", "f", "", "", reviewQuestion(false)).(domain.Memory)
	if own.Question.AddressedTo != "alice" || own.Question.AskedBy != "agent/robot" {
		t.Fatalf("question of a service agent: %+v", own.Question)
	}
	for _, asker := range []context.Context{work.agent, work.owner, serviceAgentCtx("agent/second", "alice")} {
		foreign := work.run(asker, "ask_question", "p", "f", "", "", reviewQuestion(false)).(domain.Memory)
		_, err := work.apply(robot, "withdraw_question", "p", "", "", "", map[string]any{"question_id": foreign.ID, "reason": "Not needed"})
		expectWorkError(t, err, "PERSON_REQUIRED")
		if questionByID(&work.store.state, foreign.ID).Status != "open" {
			t.Fatal("foreign question withdrawn")
		}
		work.run(work.agent, "withdraw_question", "p", "", "", "", map[string]any{"question_id": foreign.ID, "reason": "Not needed"})
	}
	work.run(robot, "withdraw_question", "p", "", "", "", map[string]any{"question_id": own.ID, "reason": "Not needed"})
}

func TestServiceAgentDoesNotConfirmFeature(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	robot := serviceAgentCtx("agent/robot", "alice")
	work.run(work.owner, "create_feature", "p", "", "", "filled", map[string]any{"title": "Filled", "goal": "Goal"})
	work.run(robot, "review_feature", "", "filled", "", "", map[string]any{"reviewed": false})
	for _, data := range []map[string]any{{}, {"reviewed": true}} {
		_, err := work.apply(robot, "review_feature", "", "filled", "", "", data)
		expectWorkError(t, err, "PERSON_REQUIRED")
	}
	if !feature(&work.store.state, "filled").AwaitingReview() {
		t.Fatal("service agent confirmed the Feature")
	}
	work.run(work.agent, "review_feature", "", "filled", "", "", map[string]any{})
	if feature(&work.store.state, "filled").AwaitingReview() {
		t.Fatal("personal agent cannot relay the confirmation")
	}
}

func TestServiceAgentDecisionNamesNoPerson(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	robot := serviceAgentCtx("agent/robot", "alice")
	decision := func(by string) map[string]any {
		data := map[string]any{"title": "Use A", "reason": "Measured"}
		if by != "" {
			data["decided_by"] = by
		}
		return data
	}
	for _, by := range []string{"alice", "Alice Example", "agent/alice"} {
		_, err := work.apply(robot, "record_decision", "p", "f", "", "", decision(by))
		expectWorkError(t, err, "PERSON_REQUIRED")
	}
	for _, by := range []string{"", "agent/robot"} {
		if got := work.run(robot, "record_decision", "p", "f", "", "", decision(by)).(domain.Memory); got.DecidedBy != by {
			t.Fatalf("decided_by %q became %q", by, got.DecidedBy)
		}
	}
	work.run(work.agent, "record_decision", "p", "f", "", "", decision("alice"))
}

// Archiving a Feature where others work is the Product owner's authority.
func TestServiceAgentHasNoProductOwnerAuthorityOverForeignWork(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	work.run(work.bob, "assign_integration", "p", "", "i", "", map[string]any{"assignee": "bob"})
	_, err := work.apply(serviceAgentCtx("agent/robot", "alice"), "update_feature", "p", "f", "", "", map[string]any{"status": "archived"})
	expectWorkError(t, err, "NOT_ASSIGNEE")
	work.run(work.agent, "update_feature", "p", "f", "", "", map[string]any{"status": "archived"})
}

// Membership lets a service agent see a private Product, not show it to others.
func TestServiceAgentDoesNotMoveFeatureOutOfPrivateProduct(t *testing.T) {
	work := ownerWorkReviewFixture(t)
	work.run(work.owner, "create_product", "", "", "", "secret", map[string]any{"name": "Secret", "visibility": "private"})
	work.run(work.owner, "add_product_member", "secret", "", "", "", map[string]any{"user_id": "agent/robot"})
	work.run(work.owner, "create_feature", "secret", "", "", "hidden", map[string]any{"title": "Hidden", "goal": "Goal"})
	robot := serviceAgentCtx("agent/robot", "alice")
	data := map[string]any{"dry_run": false, "attach_repositories": false}
	work.run(robot, "record_progress", "secret", "hidden", "", "", map[string]any{"title": "Visible to the agent"})
	_, err := work.apply(robot, "move_feature", "p", "hidden", "", "", data)
	expectWorkError(t, err, "not found")
	if feature(&work.store.state, "hidden").ProductID != "secret" {
		t.Fatal("private Feature moved")
	}
	work.run(work.agent, "move_feature", "p", "hidden", "", "", data)
}

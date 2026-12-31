package application

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func TestDecisionRecordReplacementAndBounds(t *testing.T) {
	s, store := fixture(t)
	write := func(data map[string]any) domain.Memory {
		t.Helper()
		return exec(t, s, domain.Command{Action: "record_decision", FeatureID: "f", Data: data}).(domain.Memory)
	}
	first := write(map[string]any{"title": "Use Caddy", "reason": "Automatic certificates", "rejected": []map[string]any{{"option": "nginx", "reason": "Separate certificate setup"}}, "forced_by": "Certificate renewal", "decided_by": "Owner", "paths": []string{"deploy//Caddyfile"}, "merge_request": "group/project!12"})
	if len(first.Paths) != 1 || first.Paths[0] != "deploy/Caddyfile" {
		t.Fatalf("path: %+v", first.Paths)
	}
	// Ordinary creation IDs keep the existing collision rule; no replay is inferred.
	reject(t, s, domain.Command{Action: "record_decision", ID: first.ID, FeatureID: "f", Data: map[string]any{"title": "Retry", "reason": "Same ID"}})
	second := write(map[string]any{"title": "Keep Caddy", "reason": "Still simpler", "replaces": first.ID})
	answer, err := New(&decisionSearchStore{state: store.state}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "f"})
	if err != nil || len(answer.Decisions) != 2 || answer.Decisions[0].ID != second.ID || answer.Decisions[1].ID != first.ID || answer.Decisions[1].ReplacedBy != second.ID {
		t.Fatalf("replacement order: %+v %v", answer, err)
	}
	third := write(map[string]any{"title": "Use another gateway", "reason": "New requirement", "replaces": second.ID})
	if old := decisionMemory(&store.state, first.ID); old == nil || old.Status != "replaced" || old.ReplacedBy != second.ID {
		t.Fatalf("first: %+v", old)
	}
	if old := decisionMemory(&store.state, second.ID); old == nil || old.ReplacedBy != third.ID {
		t.Fatalf("second: %+v", old)
	}
	_, err = s.Execute(context.Background(), domain.Command{Action: "record_decision", Actor: "agent", FeatureID: "f", Data: map[string]any{"title": "Wrong", "reason": "Wrong", "replaces": first.ID}})
	if err == nil || !strings.Contains(err.Error(), third.ID) {
		t.Fatalf("chain error: %v", err)
	}
	for _, bad := range []map[string]any{
		{"rejected": []map[string]any{{"option": "x"}}},
		{"rejected": make([]string, 9)},
		{"rejected": []map[string]any{{"option": strings.Repeat("x", 201), "reason": "r"}}},
		{"rejected": []map[string]any{{"option": "x", "reason": strings.Repeat("r", 401)}}},
		{"forced_by": strings.Repeat("x", 1001)},
		{"decided_by": strings.Repeat("x", 201)},
		{"paths": func() []string {
			p := make([]string, 21)
			for i := range p {
				p[i] = strings.Repeat("x", i+1)
			}
			return p
		}()},
		{"paths": []string{strings.Repeat("x", 513)}},
		{"paths": []string{"../secret"}},
		{"paths": []string{"a\nb"}},
		{"merge_request": "plain"},
		{"merge_request": "https://example.com/" + strings.Repeat("x", 500)},
	} {
		bad["title"], bad["reason"] = "Invalid", "reason"
		reject(t, s, domain.Command{Action: "record_decision", FeatureID: "f", Data: bad})
	}
	accepted := write(map[string]any{"title": "Allowed bounds", "reason": "Measured", "rejected": []map[string]any{{"option": strings.Repeat("x", 200), "reason": strings.Repeat("r", 400)}}, "forced_by": strings.Repeat("f", 1000), "decided_by": strings.Repeat("d", 200), "paths": []string{strings.Repeat("p", 512)}, "merge_request": "https://example.com/" + strings.Repeat("x", 512-len("https://example.com/"))})
	if len(accepted.Paths) != 1 || len(accepted.Rejected) != 1 {
		t.Fatalf("bounds: %+v", accepted)
	}
	maxPaths := make([]string, 20)
	maxRejected := make([]map[string]any, 8)
	for i := range maxPaths {
		maxPaths[i] = strings.Repeat("p", i+1)
	}
	for i := range maxRejected {
		maxRejected[i] = map[string]any{"option": "option", "reason": "reason"}
	}
	write(map[string]any{"title": "Maximum counts", "reason": "Measured", "paths": maxPaths, "rejected": maxRejected})
	normalized := write(map[string]any{"title": "Normalized paths", "reason": "Same file", "paths": []string{"./deploy//Caddyfile", "/deploy/Caddyfile", "deploy/Caddyfile"}})
	if len(normalized.Paths) != 1 || normalized.Paths[0] != "deploy/Caddyfile" {
		t.Fatalf("normalized paths: %+v", normalized.Paths)
	}
	duplicates := make([]string, 20)
	for i := range duplicates {
		duplicates[i] = "./deploy/Caddyfile"
	}
	if got := write(map[string]any{"title": "Duplicate paths", "reason": "Same file", "paths": duplicates}); len(got.Paths) != 1 {
		t.Fatalf("duplicate paths: %+v", got.Paths)
	}
	for _, tc := range []struct {
		data         map[string]any
		field, limit string
	}{
		{map[string]any{"rejected": make([]map[string]any, 9)}, "rejected", "8"},
		{map[string]any{"rejected": []map[string]any{{"option": strings.Repeat("x", 201), "reason": "r"}}}, "rejected[0].option", "200"},
		{map[string]any{"rejected": []map[string]any{{"option": "x", "reason": strings.Repeat("r", 401)}}}, "rejected[0].reason", "400"},
		{map[string]any{"forced_by": strings.Repeat("x", 1001)}, "forced_by", "1000"},
		{map[string]any{"decided_by": strings.Repeat("x", 201)}, "decided_by", "200"},
		{map[string]any{"paths": func() []string {
			out := make([]string, 21)
			for i := range out {
				out[i] = fmt.Sprintf("path-%d", i)
			}
			return out
		}()}, "paths", "20"},
		{map[string]any{"paths": []string{"a", "b", "../c"}}, "paths[2]", "512"},
		{map[string]any{"merge_request": strings.Repeat("x", 513)}, "merge_request", "512"},
	} {
		tc.data["title"], tc.data["reason"] = "Invalid", "reason"
		_, err := s.Execute(context.Background(), domain.Command{Action: "record_decision", Actor: "agent", FeatureID: "f", Data: tc.data})
		if err == nil || !strings.Contains(err.Error(), tc.field) || !strings.Contains(err.Error(), tc.limit) {
			t.Fatalf("%s limit %s: %v", tc.field, tc.limit, err)
		}
	}
	for _, action := range []string{"record_progress", "record_discovery", "handoff", "add_blocker"} {
		reject(t, s, domain.Command{Action: action, FeatureID: "f", Data: map[string]any{"title": "x", "rejected": []string{}}})
	}
	reject(t, s, domain.Command{Action: "record_decision", FeatureID: "f", Data: map[string]any{"title": "x", "reason": "y", "replaces": "unknown"}})
	store.state.Products = append(store.state.Products, domain.Product{Meta: domain.Meta{ID: "q"}, Name: "Other"})
	store.state.Memories = append(store.state.Memories, domain.Memory{Meta: domain.Meta{ID: "foreign", ProductID: "q"}, Kind: "decision", Title: "Other"}, domain.Memory{Meta: domain.Meta{ID: "question", ProductID: "p"}, Kind: "question", Title: "Question", Status: "open", Question: &domain.QuestionDetails{AddressedTo: "owner", AskedBy: "agent"}})
	for _, id := range []string{"foreign", "question", "unknown"} {
		_, err := s.Execute(context.Background(), domain.Command{Action: "record_decision", Actor: "agent", FeatureID: "f", Data: map[string]any{"title": "x", "reason": "y", "replaces": id}})
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("replace %s: %v", id, err)
		}
	}
}

func TestDecisionContextReferencesAndFeatures(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Product"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Gateway", Goal: "Renew certificates", Problem: "Manual renewal"}}
	st.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, Name: "Repository"}}
	st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "p", FeatureID: "f"}, Title: "Gateway change", Commits: []domain.Commit{{RepositoryID: "repo", SHA: "beefabc1234567890"}}}}
	st.IntegrationRevisions = []domain.IntegrationRevision{{Meta: domain.Meta{ID: "revision", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "repo", BaseCommit: "badcafe1234567890", HeadCommit: "feedabc1234567890"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "d", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Caddy на входе", Reason: "Automatic certificates", Rejected: []domain.RejectedOption{{Option: "nginx", Reason: "Separate setup"}}, ForcedBy: "Renewal requirement", DecidedBy: "Owner", Paths: []string{"deploy/Caddyfile"}, Commit: "abcdef1234567890", MergeRequest: "group/project!12"}}
	store := &decisionSearchStore{state: st}
	s := New(store)
	base, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: "badcafe1234567890"})
	if err != nil || len(base.Decisions) != 0 || len(base.Features) != 0 {
		t.Fatalf("revision base linked to Feature: %+v %v", base, err)
	}
	for _, q := range []domain.ContextSearchRequest{{ProductID: "p", FeatureID: "f", Query: "почему так сделано"}, {ProductID: "p", Path: "./deploy", Query: "почему так сделано"}, {ProductID: "p", Commit: "abcdef1", Query: "почему так сделано"}, {ProductID: "p", MergeRequest: "group/project#12", Query: "почему так сделано"}} {
		answer, err := s.SearchContext(context.Background(), q)
		if err != nil || len(answer.Decisions) != 1 || answer.Decisions[0].ID != "d" || len(answer.Items) != 0 {
			t.Fatalf("ignored words %+v: %+v %v", q, answer, err)
		}
	}
	if _, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "f", Query: strings.Repeat("why ", 70)}); err == nil || !strings.Contains(err.Error(), "256") {
		t.Fatalf("long stop-word query: %v", err)
	}
	for _, q := range []domain.ContextSearchRequest{{ProductID: "p", Query: "почему не nginx"}, {ProductID: "p", FeatureID: "f"}, {ProductID: "p", Path: "deploy/Caddyfile"}, {ProductID: "p", Path: "deploy"}, {ProductID: "p", Commit: "abcdef1"}, {ProductID: "p", Commit: "abcdef1234567890"}, {ProductID: "p", MergeRequest: "group/project#12"}, {ProductID: "p", MergeRequest: "https://example.com/group/project/-/merge_requests/12"}} {
		out, err := s.SearchContext(context.Background(), q)
		if err != nil || len(out.Decisions) != 1 || out.Decisions[0].ID != "d" || len(out.Features) != 1 || out.Features[0].Goal != "Renew certificates" {
			t.Fatalf("%+v: %+v %v", q, out, err)
		}
		if q.Query == "" && len(out.Items) != 0 {
			t.Fatalf("reference searched database: %+v", out)
		}
	}
	for _, sha := range []string{"feedabc", "beefabc"} {
		out, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
		if err != nil || len(out.Decisions) != 0 || len(out.Features) != 1 || !strings.Contains(out.DecisionsNote, "1 other decisions") {
			t.Fatalf("linked commit without decision: %+v %v", out, err)
		}
	}
	store.state.Products = append(store.state.Products, domain.Product{Meta: domain.Meta{ID: "q"}, Name: "Q"})
	store.state.Features = append(store.state.Features, domain.Feature{Meta: domain.Meta{ID: "foreign", ProductID: "q"}, Title: "Other"})
	for _, featureID := range []string{"unknown", "foreign"} {
		for _, reference := range []domain.ContextSearchRequest{{ProductID: "p", FeatureID: featureID, Commit: "feedabc"}, {ProductID: "p", FeatureID: featureID, MergeRequest: "group/project!12"}} {
			out, err := s.SearchContext(context.Background(), reference)
			if err != nil || len(out.Decisions) != 0 || len(out.Features) != 0 {
				t.Fatalf("feature scope %+v: %+v %v", reference, out, err)
			}
		}
	}
	out, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "src/unrecorded.go"})
	if err != nil || out.DecisionsNote != "No decision names this path; ask again with the commit from git blame."+askDecisionReason {
		t.Fatalf("path note: %+v %v", out, err)
	}
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "src/unrecorded.go", Query: "nginx"})
	if err != nil || len(out.Decisions) != 1 || !strings.Contains(out.DecisionsNote, "No decision names this path; ask again with the commit from git blame.") || strings.Count(out.DecisionsNote, askDecisionReason) != 1 {
		t.Fatalf("path with words: %+v %v", out, err)
	}
	store.state.Features = append(store.state.Features, domain.Feature{Meta: domain.Meta{ID: "empty", ProductID: "p"}, Title: "Empty", Goal: "Goal", Problem: "Problem"})
	missing, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "empty"})
	if err != nil || missing.DecisionsNote != "No decision is recorded for this Feature; its goal and problem are in features."+askDecisionReason {
		t.Fatalf("Feature note: %+v %v", missing, err)
	}
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: "почему redis"})
	if err != nil || len(out.Decisions) != 0 {
		t.Fatalf("unrelated: %+v %v", out, err)
	}
}

func TestDecisionReferenceScopeAndSplitLinks(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}, {Meta: domain.Meta{ID: "q"}, Name: "Q", Visibility: "private", Owner: "owner"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Public"}, {Meta: domain.Meta{ID: "foreign", ProductID: "q"}, Title: "Private"}}
	st.Memories = []domain.Memory{
		{Meta: domain.Meta{ID: "public", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Gateway", Reason: "Reason", ReplacedBy: "private"},
		{Meta: domain.Meta{ID: "private", ProductID: "q", FeatureID: "foreign"}, Kind: "decision", Title: "Other", Reason: "Reason", Replaces: "public", Commit: "abcdef1234567890", MergeRequest: "group/private!12"},
	}
	s := New(&decisionSearchStore{state: st})
	ctx := userCtx("reader", "human", "", "member")
	baseline, _ := s.SearchContext(ctx, domain.ContextSearchRequest{ProductID: "p", Commit: "1234567"})
	baselineJSON, _ := json.Marshal(baseline)
	_, privateErr := s.SearchContext(ctx, domain.ContextSearchRequest{ProductID: "q", Query: "other"})
	_, unknownErr := s.SearchContext(ctx, domain.ContextSearchRequest{ProductID: "missing", Query: "other"})
	if privateErr == nil || unknownErr == nil || strings.ReplaceAll(privateErr.Error(), "q", "missing") != unknownErr.Error() {
		t.Fatalf("private product differs from unknown: %v / %v", privateErr, unknownErr)
	}
	for _, q := range []domain.ContextSearchRequest{{ProductID: "p", Commit: "abcdef1"}, {ProductID: "p", MergeRequest: "group/private!12"}, {ProductID: "p", FeatureID: "foreign"}} {
		got, err := s.SearchContext(ctx, q)
		data, _ := json.Marshal(got)
		if err != nil || string(data) != string(baselineJSON) {
			t.Fatalf("scope %+v: %s vs %s, %v", q, data, baselineJSON, err)
		}
	}
	got, err := s.SearchContext(ctx, domain.ContextSearchRequest{ProductID: "p", Query: "gateway"})
	if err != nil || len(got.Decisions) != 1 || got.Decisions[0].ReplacedBy != "" {
		t.Fatalf("split link: %+v %v", got, err)
	}
}

func TestDecisionLinksAfterMoveFeature(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	svc := New(store)
	exec(t, svc, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	exec(t, svc, domain.Command{Action: "create_product", ID: "q", Data: map[string]any{"name": "Q"}})
	exec(t, svc, domain.Command{Action: "create_feature", ID: "old-feature", ProductID: "p", Data: map[string]any{"title": "Old", "goal": "G"}})
	exec(t, svc, domain.Command{Action: "create_feature", ID: "new-feature", ProductID: "p", Data: map[string]any{"title": "New", "goal": "G"}})
	old := exec(t, svc, domain.Command{Action: "record_decision", FeatureID: "old-feature", Data: map[string]any{"title": "Old choice", "reason": "Earlier need"}}).(domain.Memory)
	current := exec(t, svc, domain.Command{Action: "record_decision", FeatureID: "new-feature", Data: map[string]any{"title": "New choice", "reason": "Current need", "replaces": old.ID}}).(domain.Memory)
	reader := userCtx("reader", "human", "", "member")
	for _, featureID := range []string{"old-feature", "new-feature"} {
		v, e := svc.ResumeSummary(reader, featureID)
		raw, _ := json.Marshal(v)
		if e != nil || !strings.Contains(string(raw), old.ID) || !strings.Contains(string(raw), current.ID) {
			t.Fatalf("same-Product bounded link %s: %s %v", featureID, raw, e)
		}
	}
	preview := exec(t, svc, domain.Command{Action: "move_feature", FeatureID: "old-feature", ProductID: "q", Data: map[string]any{"dry_run": true, "attach_repositories": false}}).(domain.MoveFeatureResult)
	foundCount := false
	for _, move := range preview.Moves {
		if move.Kind == "Decision links cleared" && move.Count == 2 {
			foundCount = true
		}
	}
	if !foundCount {
		t.Fatalf("preview omitted link count: %+v", preview.Moves)
	}
	exec(t, svc, domain.Command{Action: "move_feature", FeatureID: "old-feature", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": false}})
	search := New(&decisionSearchStore{state: store.state})
	for _, tc := range []struct{ product, feature, id string }{{"p", "new-feature", current.ID}, {"q", "old-feature", old.ID}} {
		out, err := search.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: tc.product, FeatureID: tc.feature})
		if err != nil || len(out.Decisions) != 1 || out.Decisions[0].ID != tc.id || out.Decisions[0].Replaces != "" || out.Decisions[0].ReplacedBy != "" {
			t.Fatalf("split %+v: %+v %v", tc, out, err)
		}
	}
	exec(t, svc, domain.Command{Action: "create_feature", ID: "later-feature", ProductID: "q", Data: map[string]any{"title": "Later", "goal": "G"}})
	later := exec(t, svc, domain.Command{Action: "record_decision", Actor: "agent", FeatureID: "later-feature", Data: map[string]any{"title": "Later choice", "reason": "New need", "replaces": old.ID}}).(domain.Memory)
	if later.Replaces != old.ID {
		t.Fatalf("new chain: %+v", later)
	}
	exec(t, svc, domain.Command{Action: "record_decision", Actor: "agent", FeatureID: "new-feature", Data: map[string]any{"title": "Unrelated choice", "reason": "Other need"}})
	store.state.Products[1].Visibility, store.state.Products[1].Owner = "private", "owner"
	for name, read := range map[string]func() (any, error){
		"state":          func() (any, error) { return svc.State(reader) },
		"resume":         func() (any, error) { return svc.Resume(reader, "new-feature") },
		"bounded resume": func() (any, error) { return svc.ResumeSummary(reader, "new-feature") },
	} {
		v, e := read()
		raw, _ := json.Marshal(v)
		if e != nil || strings.Contains(string(raw), old.ID) {
			t.Fatalf("%s leaked hidden decision %s: %v", name, raw, e)
		}
	}
	if oldRecord := decisionMemory(&store.state, old.ID); oldRecord == nil || oldRecord.ReplacedBy != later.ID || oldRecord.Status != "replaced" {
		t.Fatalf("stored link changed: %+v", oldRecord)
	}
	if currentRecord := decisionMemory(&store.state, current.ID); currentRecord == nil || currentRecord.Replaces != "" {
		t.Fatalf("stored successor changed: %+v", currentRecord)
	}
}

func TestDecisionLinksMoveTogether(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	svc := New(store)
	exec(t, svc, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	exec(t, svc, domain.Command{Action: "create_product", ID: "q", Data: map[string]any{"name": "Q"}})
	exec(t, svc, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "F", "goal": "G"}})
	old := exec(t, svc, domain.Command{Action: "record_decision", FeatureID: "f", Data: map[string]any{"title": "First", "reason": "R"}}).(domain.Memory)
	current := exec(t, svc, domain.Command{Action: "record_decision", FeatureID: "f", Data: map[string]any{"title": "Second", "reason": "R", "replaces": old.ID}}).(domain.Memory)
	preview := exec(t, svc, domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": true}}).(domain.MoveFeatureResult)
	for _, item := range preview.Moves {
		if item.Kind == "Decision links cleared" {
			t.Fatalf("same Feature links marked for clearing: %+v", preview.Moves)
		}
	}
	exec(t, svc, domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false}})
	if decisionMemory(&store.state, old.ID).ReplacedBy != current.ID || decisionMemory(&store.state, current.ID).Replaces != old.ID {
		t.Fatalf("moved chain broken: %+v", store.state.Memories)
	}
}

func TestDecisionEventLinkTracksStoredMemory(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "F"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "current", ProductID: "p", FeatureID: "f"}, Kind: "decision", Replaces: "older"}}
	st.Events = []domain.Event{{ID: "event", Action: "record_decision", ProductID: "p", FeatureID: "f", EntityID: "current", Data: domain.Command{Action: "record_decision", Data: map[string]any{"replaces": "older"}}}}
	reader := userCtx("reader", "human", "", "member")
	view, err := scopedState(reader, st)
	if err != nil || view.Events[0].Data.Data["replaces"] != "older" {
		t.Fatalf("valid bounded event link removed: %+v %v", view.Events, err)
	}
	st.Memories[0].Replaces = ""
	view, err = scopedState(reader, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := view.Events[0].Data.Data["replaces"]; ok {
		t.Fatalf("stale event link kept: %+v", view.Events[0])
	}
	if st.Events[0].Data.Data["replaces"] != "older" {
		t.Fatal("stored event was changed")
	}
}

func TestDecisionContextUsesMergeRequestHistoryLink(t *testing.T) {
	_, m := linkFixture(t)
	m.state.Memories = append(m.state.Memories, domain.Memory{Meta: domain.Meta{ID: "history-decision", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Gateway choice", Reason: "Certificate renewal"})
	addMR(m, 9, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs = []string{"alpha"}
		r.URL = "https://example.com/owner/source/-/merge_requests/9"
		r.HeadSHA = "acacaca1234567890"
	})
	search := New(&historySearchStore{memoryStore: m})
	name := historyRepositoryNames(&m.state, "p")["source"]
	for _, q := range []domain.ContextSearchRequest{{ProductID: "p", MergeRequest: name + "!9"}, {ProductID: "p", MergeRequest: "https://example.com/owner/source/-/merge_requests/9"}, {ProductID: "p", Commit: "acacaca"}} {
		out, err := search.SearchContext(context.Background(), q)
		if err != nil || len(out.Decisions) != 0 || len(out.Features) != 1 || !strings.Contains(out.DecisionsNote, "1 other decisions") {
			t.Fatalf("history %+v: %+v %v", q, out, err)
		}
	}
	foreignHost, err := search.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: "https://other.example/owner/source/-/merge_requests/9"})
	if err != nil || len(foreignHost.Decisions) != 0 {
		t.Fatalf("foreign host matched by repository name: %+v %v", foreignHost, err)
	}
	m.state.MergeRequestObservations[0].URL = ""
	withoutURL, err := search.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: "https://other.example/owner/source/-/merge_requests/9"})
	if err != nil || len(withoutURL.Decisions) != 0 || len(withoutURL.Features) != 1 {
		t.Fatalf("URL-free observation lost name fallback: %+v %v", withoutURL, err)
	}
}

func TestDecisionMergeRequestHostsAndShortForms(t *testing.T) {
	a := "https://git.example/owner/repo/-/merge_requests/12"
	b := "https://other.example/owner/repo/-/merge_requests/12"
	if sameDecisionMR(a, b) || !sameDecisionMR(a, "owner/repo!12") || !sameDecisionMR("owner/repo#12", b) || !sameDecisionMR(a, "https://GIT.EXAMPLE/owner/repo/-/merge_requests/12/?view=1") {
		t.Fatal("merge request host or short form comparison")
	}
}

func TestDecisionCommitManualLinkWinsOverMergeRequest(t *testing.T) {
	_, m := linkFixture(t)
	const sha = "abcdef1234567890"
	m.state.Memories = append(m.state.Memories, domain.Memory{Meta: domain.Meta{ID: "alpha-decision", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Alpha", Reason: "R"}, domain.Memory{Meta: domain.Meta{ID: "beta-decision", ProductID: "p", FeatureID: "beta"}, Kind: "decision", Title: "Beta", Reason: "R"})
	addMR(m, 91, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs = []string{"alpha"}
		r.Commits = []delivery.CommitInfo{{SHA: sha}}
	})
	m.state.Integrations = append(m.state.Integrations, domain.Integration{Meta: domain.Meta{ID: "beta-work", ProductID: "p", FeatureID: "beta"}, Commits: []domain.Commit{{RepositoryID: "source", SHA: sha}}})
	named, err := New(&historySearchStore{memoryStore: m}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
	if err != nil || len(named.Decisions) != 0 || len(named.Features) != 1 || named.Features[0].ID != "alpha" {
		t.Fatalf("merge request over Integration commit: %+v %v", named, err)
	}
	m.state.HistoryLinks = []domain.HistoryLink{{Meta: domain.Meta{ID: "manual", ProductID: "p", FeatureID: "beta"}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), Commit: sha}}
	search := New(&historySearchStore{memoryStore: m})
	got, err := search.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
	if err != nil || len(got.Decisions) != 0 || len(got.Features) != 1 || got.Features[0].ID != "beta" {
		t.Fatalf("manual link: %+v %v", got, err)
	}
	m.state.HistoryLinks[0].FeatureID = ""
	got, err = search.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
	if err != nil || len(got.Decisions) != 0 {
		t.Fatalf("manual unlink: %+v %v", got, err)
	}
}

func TestDecisionReferenceRankingEdges(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Gateway"}}
	st.Memories = []domain.Memory{
		{Meta: domain.Meta{ID: "z-exact", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Exact", Reason: "Reason", Paths: []string{"deploy", "deploy/Caddyfile"}, Commit: "abcdef1234567890"},
		{Meta: domain.Meta{ID: "a-folder", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Folder", Reason: "Reason", Paths: []string{"deploy"}, Commit: "abcdef1999999999"},
	}
	s := New(&decisionSearchStore{state: st})
	path, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "deploy/Caddyfile"})
	if err != nil || len(path.Decisions) != 2 || path.Decisions[0].ID != "z-exact" {
		t.Fatalf("exact path: %+v %v", path, err)
	}
	commit, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: "abcdef1"})
	if err != nil || len(commit.Decisions) != 2 || strings.Contains(commit.DecisionsNote, "Several Features") {
		t.Fatalf("one Feature, two SHAs: %+v %v", commit, err)
	}
}

func TestDecisionCommitAmbiguityIsAboutDifferentSHAs(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "One"}, {Meta: domain.Meta{ID: "g", ProductID: "p"}, Title: "Two"}}
	const sha = "abcdef1234567890"
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "one", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Choice one", Reason: "Reason", Commit: sha}, {Meta: domain.Meta{ID: "two", ProductID: "p", FeatureID: "g"}, Kind: "decision", Title: "Choice two", Reason: "Reason", Commit: sha}}
	s := New(&decisionSearchStore{state: st})
	shared, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: "abcdef1"})
	if err != nil || len(shared.Decisions) != 2 || shared.Decisions[0].MatchedBy != "commit" || shared.Decisions[1].MatchedBy != "commit" {
		t.Fatalf("one SHA on two Features: %+v %v", shared, err)
	}
	st.Memories[1].Commit = "abcdef1999999999"
	s = New(&decisionSearchStore{state: st})
	divergent, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: "abcdef1"})
	if err != nil || len(divergent.Decisions) != 0 || !strings.Contains(divergent.DecisionsNote, "give the full SHA") {
		t.Fatalf("different SHAs: %+v %v", divergent, err)
	}
	scoped, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "f", Commit: "abcdef1"})
	if err != nil || len(scoped.Decisions) != 1 || scoped.Decisions[0].ID != "one" {
		t.Fatalf("Feature scope must resolve short SHA: %+v %v", scoped, err)
	}

	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "one", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Choice one", Reason: "Reason"}, {Meta: domain.Meta{ID: "two", ProductID: "p", FeatureID: "g"}, Kind: "decision", Title: "Choice two", Reason: "Reason"}}
	st.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, Name: "Repository"}}
	st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "if", ProductID: "p", FeatureID: "f"}, Commits: []domain.Commit{{RepositoryID: "repo", SHA: sha}}}, {Meta: domain.Meta{ID: "ig", ProductID: "p", FeatureID: "g"}, Commits: []domain.Commit{{RepositoryID: "repo", SHA: sha}}}}
	linked, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
	if err != nil || len(linked.Decisions) != 0 || !strings.Contains(linked.DecisionsNote, "This commit is linked to several Features; ask with feature_id.") {
		t.Fatalf("shared history link: %+v %v", linked, err)
	}
}

func TestDecisionShortSHACombinesHistoryAndDecisionCandidates(t *testing.T) {
	_, m := linkFixture(t)
	addMR(m, 92, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs = []string{"alpha"}
		r.HeadSHA = "abcdef1234567890"
	})
	m.state.Memories = append(m.state.Memories, domain.Memory{Meta: domain.Meta{ID: "beta-choice", ProductID: "p", FeatureID: "beta"}, Kind: "decision", Title: "Beta choice", Reason: "Reason", Commit: "abcdef1999999999"})
	got, err := New(&historySearchStore{memoryStore: m}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: "abcdef1"})
	if err != nil || len(got.Decisions) != 0 || !strings.Contains(got.DecisionsNote, "give the full SHA") {
		t.Fatalf("combined candidates: %+v %v", got, err)
	}
}

func TestDecisionReplacementCurrentSurvivesLimit(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "F"}}
	for i := 0; i < 9; i++ {
		st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: fmt.Sprintf("exact-%d", i), ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Exact", Reason: "Reason", Paths: []string{"deploy/Caddyfile"}})
	}
	st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: "old", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Old", Reason: "Reason", Status: "replaced", ReplacedBy: "new", Paths: []string{"deploy"}}, domain.Memory{Meta: domain.Meta{ID: "new", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "New", Reason: "Reason", Replaces: "old"})
	result, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "deploy/Caddyfile"})
	if err != nil || result.DecisionsTotal != 11 || len(result.Decisions) != 10 || result.Decisions[9].ID != "new" {
		t.Fatalf("current at limit: %+v %v", result, err)
	}
	for _, d := range result.Decisions {
		if d.ID == "old" {
			t.Fatalf("replaced decision survived without room: %+v", result.Decisions)
		}
	}
	st.Memories = st.Memories[9:]
	for i := range st.Memories {
		if st.Memories[i].ID == "new" {
			st.Memories[i].Title = "New gateway"
		}
	}
	ordered, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "deploy", Query: "gateway"})
	if err != nil || len(ordered.Decisions) < 2 || ordered.Decisions[0].ID != "new" || ordered.Decisions[1].ID != "old" || ordered.Decisions[0].MatchedBy != "words" {
		t.Fatalf("direct current after old: %+v %v", ordered, err)
	}
	st.Memories[1].Paths = []string{"deploy"}
	top, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "deploy"})
	if err != nil || len(top.Decisions) != 2 || top.Decisions[0].ID != "new" || top.Decisions[1].ID != "old" {
		t.Fatalf("current moved from top: %+v %v", top, err)
	}
}

func TestDecisionChainAddsCurrentOnce(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "F"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "old", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Old", Status: "replaced", ReplacedBy: "middle", Paths: []string{"deploy"}}, {Meta: domain.Meta{ID: "middle", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Middle", Status: "replaced", Replaces: "old", ReplacedBy: "current", Paths: []string{"deploy"}}, {Meta: domain.Meta{ID: "current", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Current", Replaces: "middle"}}
	out, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Path: "deploy"})
	if err != nil || len(out.Decisions) != 3 || out.Decisions[0].ID != "current" || out.Decisions[1].ID != "middle" || out.Decisions[2].ID != "old" || out.DecisionsTotal != 3 {
		t.Fatalf("chain order: %+v %v", out, err)
	}
}

func TestDecisionReplacementCurrentAcrossFeatures(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "old-feature", ProductID: "p"}, Title: "Old Feature"}, {Meta: domain.Meta{ID: "new-feature", ProductID: "p"}, Title: "New Feature"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "old", ProductID: "p", FeatureID: "old-feature"}, Kind: "decision", Title: "Old", Reason: "Reason", Status: "replaced", ReplacedBy: "new", Paths: []string{"deploy/Caddyfile"}}, {Meta: domain.Meta{ID: "new", ProductID: "p", FeatureID: "new-feature"}, Kind: "decision", Title: "New", Reason: "Reason", Replaces: "old"}}
	out, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "old-feature", Path: "deploy/Caddyfile"})
	if err != nil || len(out.Decisions) != 2 || out.Decisions[0].ID != "new" || out.Decisions[0].MatchedBy != "replaces" || out.Decisions[1].ID != "old" {
		t.Fatalf("current across Feature: %+v %v", out, err)
	}
	if out.Decisions[0].MatchedWords == nil || out.Decisions[0].MatchedIn == nil || len(out.Decisions[0].MatchedWords) != 0 || len(out.Decisions[0].MatchedIn) != 0 {
		t.Fatalf("replacement arrays: %+v", out.Decisions[0])
	}
	encoded, _ := json.Marshal(out.Decisions[0])
	if !strings.Contains(string(encoded), `"matched_words":[]`) || !strings.Contains(string(encoded), `"matched_in":[]`) {
		t.Fatalf("replacement JSON arrays: %s", encoded)
	}
}

func TestDecisionTruncationKeepsResolvedFeature(t *testing.T) {
	const sha = "abcdef1234567890abcdef1234567890abcdef12"
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "resolved", ProductID: "p"}, Title: "Resolved", Goal: "The reason"}}
	st.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, Name: "Repository"}}
	st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "p", FeatureID: "resolved"}, Title: "Linked"}}
	st.IntegrationRevisions = []domain.IntegrationRevision{{Meta: domain.Meta{ID: "r", ProductID: "p", FeatureID: "resolved"}, IntegrationID: "i", RepositoryID: "repo", HeadCommit: sha}}
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("other-%02d", i)
		st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: id, ProductID: "p"}, Title: id})
		st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: "d-" + id, ProductID: "p", FeatureID: id}, Kind: "decision", Title: "Other", Reason: "Other", Commit: sha})
	}
	out, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
	if err != nil || !out.DecisionsTruncated || len(out.Decisions) != 10 || len(out.Features) == 0 || out.Features[0].ID != "resolved" {
		t.Fatalf("resolved feature: %+v %v", out, err)
	}
}

func TestDecisionChangeOrderAndOtherNames(t *testing.T) {
	_, m := linkFixture(t)
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const merged = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const member = "cccccccccccccccccccccccccccccccccccccccc"
	const url = "https://example.com/owner/source/-/merge_requests/93"
	addMR(m, 93, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs, r.URL, r.Title = []string{"alpha"}, url, "Rotate gateway certificates"
		r.HeadSHA, r.MergeSHA = head, merged
		r.Commits = []delivery.CommitInfo{{SHA: member, Message: "Rotate gateway certificates\nDetails"}}
	})
	m.state.Memories = append(m.state.Memories,
		domain.Memory{Meta: domain.Meta{ID: "named", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Direct choice", MergeRequest: url},
		domain.Memory{Meta: domain.Meta{ID: "two-words", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Gateway certificates", Reason: "Because"},
		domain.Memory{Meta: domain.Meta{ID: "one-word", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Different subject", Rejected: []domain.RejectedOption{{Option: "gateway", Reason: "Reason"}}},
	)
	for i := 0; i < 9; i++ {
		m.state.Memories = append(m.state.Memories, domain.Memory{Meta: domain.Meta{ID: fmt.Sprintf("unrelated-%02d", i), ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Unrelated subject", Reason: "Separate rationale"})
	}
	s := New(&historySearchStore{memoryStore: m})
	for _, q := range []domain.ContextSearchRequest{
		{ProductID: "p", MergeRequest: url}, {ProductID: "p", Commit: head},
		{ProductID: "p", Commit: merged}, {ProductID: "p", Commit: member},
		{ProductID: "p", FeatureID: "alpha", MergeRequest: url},
	} {
		out, err := s.SearchContext(context.Background(), q)
		if err != nil || out.DecisionsTotal != 3 || len(out.Decisions) != 3 || out.Decisions[0].ID != "named" || out.Decisions[0].MatchedBy != "merge_request" || out.Decisions[1].ID != "two-words" || out.Decisions[1].MatchedBy != "change_title" || out.Decisions[2].ID != "one-word" || !strings.Contains(out.DecisionsNote, "9 other decisions belong to Feature alpha") {
			t.Fatalf("change order %+v: %+v %v", q, out, err)
		}
		if !slices.Equal(out.Decisions[1].MatchedWords, []string{"gateway", "certificates"}) || !slices.Equal(out.Decisions[1].MatchedIn, []string{"title"}) || !slices.Equal(out.Decisions[2].MatchedIn, []string{"rejected"}) {
			t.Fatalf("title evidence: %+v", out.Decisions)
		}
	}
	limited, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: url, Limit: 1, Query: "absent"})
	if err != nil || limited.DecisionsTotal != 3 || len(limited.Decisions) != 1 || !limited.DecisionsTruncated || !slices.Equal(limited.DecisionsMissingWords, []string{"absent"}) || !strings.Contains(limited.DecisionsNote, "9 other decisions") {
		t.Fatalf("limit and query words: %+v %v", limited, err)
	}
	byFeature, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "alpha"})
	if err != nil || byFeature.DecisionsTotal != 12 {
		t.Fatalf("feature-only changed: %+v %v", byFeature, err)
	}
	m.state.Memories = m.state.Memories[:1]
	onlyOtherName, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: member})
	if err != nil || onlyOtherName.DecisionsTotal != 1 || onlyOtherName.Decisions[0].ID != "named" || onlyOtherName.Decisions[0].MatchedBy != "merge_request" {
		t.Fatalf("only MR name: %+v %v", onlyOtherName, err)
	}
}

func TestDecisionChangeCommitNameAndTitleOnly(t *testing.T) {
	_, m := linkFixture(t)
	const head = "dddddddddddddddddddddddddddddddddddddddd"
	const url = "https://example.com/owner/source/-/merge_requests/94"
	addMR(m, 94, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs, r.URL, r.Title, r.HeadSHA = []string{"alpha"}, url, "Fix gateway", head
	})
	m.state.Memories = []domain.Memory{
		{Meta: domain.Meta{ID: "commit-name", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Direct", Commit: head},
		{Meta: domain.Meta{ID: "title-only", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Gateway rationale"},
		{Meta: domain.Meta{ID: "noise-only", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Fixes update"},
	}
	s := New(&historySearchStore{memoryStore: m})
	out, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: url})
	if err != nil || out.DecisionsTotal != 2 || out.Decisions[0].ID != "commit-name" || out.Decisions[0].MatchedBy != "commit" || out.Decisions[1].ID != "title-only" || out.Decisions[1].MatchedBy != "change_title" || !strings.Contains(out.DecisionsNote, "1 other decisions") {
		t.Fatalf("MR finds commit name: %+v %v", out, err)
	}
	m.state.HistoryLinks = append(m.state.HistoryLinks, domain.HistoryLink{Meta: domain.Meta{ID: "unlink-head", ProductID: "p"}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), Commit: head})
	unlinked, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: url})
	if err != nil || unlinked.DecisionsTotal != 1 || unlinked.Decisions[0].ID != "title-only" || unlinked.Decisions[0].MatchedBy != "change_title" {
		t.Fatalf("unlinked commit counted as MR name: %+v %v", unlinked, err)
	}
	m.state.HistoryLinks = nil
	m.state.Memories = m.state.Memories[:1]
	onlyCommitName, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: url})
	if err != nil || onlyCommitName.DecisionsTotal != 1 || onlyCommitName.Decisions[0].MatchedBy != "commit" {
		t.Fatalf("only commit name: %+v %v", onlyCommitName, err)
	}
	m.state.Memories = append(m.state.Memories,
		domain.Memory{Meta: domain.Meta{ID: "title-only", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Gateway rationale"},
		domain.Memory{Meta: domain.Meta{ID: "noise-only", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Fixes update"},
	)
	m.state.Memories = m.state.Memories[1:]
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: head})
	if err != nil || out.DecisionsTotal != 1 || out.Decisions[0].MatchedBy != "change_title" || !strings.Contains(out.DecisionsNote, "None of these decisions names the change") {
		t.Fatalf("title only: %+v %v", out, err)
	}
	m.state.MergeRequestObservations[0].Title = "Fixes updates refactor docs"
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: head, Query: "rationale"})
	if err != nil || out.DecisionsTotal != 1 || out.Decisions[0].MatchedBy != "words" || !strings.Contains(out.DecisionsNote, "None of these decisions names the change") {
		t.Fatalf("query words only: %+v %v", out, err)
	}
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: head})
	if err != nil || out.DecisionsTotal != 0 || !strings.Contains(out.DecisionsNote, "No recorded decision explains this change") || !strings.Contains(out.DecisionsNote, "2 other decisions") {
		t.Fatalf("change words only: %+v %v", out, err)
	}
	m.state.Memories = nil
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: head})
	if err != nil || out.DecisionsTotal != 0 || out.DecisionsNote != "No decision is recorded for this Feature; its goal and problem are in features."+askDecisionReason {
		t.Fatalf("zero decisions: %+v %v", out, err)
	}
}

func TestDecisionChangeRussianReplacementAndVisibility(t *testing.T) {
	_, m := linkFixture(t)
	const head = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	const url = "https://example.com/owner/source/-/merge_requests/95"
	addMR(m, 95, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs, r.URL, r.Title, r.HeadSHA = []string{"alpha"}, url, "Обновить сертификаты шлюза", head
	})
	m.state.Memories = []domain.Memory{
		{Meta: domain.Meta{ID: "old", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Сертификаты", Status: "replaced", ReplacedBy: "current"},
		{Meta: domain.Meta{ID: "current", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Другое", Replaces: "old"},
		{Meta: domain.Meta{ID: "unrelated", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Иное"},
	}
	s := New(&historySearchStore{memoryStore: m})
	out, err := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: url})
	if err != nil || out.DecisionsTotal != 2 || out.Decisions[0].ID != "current" || out.Decisions[0].MatchedBy != "replaces" || out.Decisions[1].ID != "old" || out.Decisions[1].MatchedBy != "change_title" || !strings.Contains(out.DecisionsNote, "1 other decisions") {
		t.Fatalf("Russian replacement: %+v %v", out, err)
	}
	m.state.MergeRequestObservations[0].FeatureRefs = []string{"foreign"}
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: url})
	if err != nil || out.DecisionsTotal != 0 || len(out.Features) != 0 || strings.Contains(out.DecisionsNote, "other decisions") {
		t.Fatalf("foreign link leaked: %+v %v", out, err)
	}
	m.state.MergeRequestObservations[0].FeatureRefs = []string{"alpha"}
	out, err = s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: "https://other.example/owner/source/-/merge_requests/95"})
	if err != nil || out.DecisionsTotal != 0 || len(out.Features) != 0 {
		t.Fatalf("foreign host leaked: %+v %v", out, err)
	}
}

func TestDecisionChangeUsesCommitMessageWithoutMergeRequest(t *testing.T) {
	_, m := linkFixture(t)
	const sha = "ffffffffffffffffffffffffffffffffffffffff"
	m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{
		Meta: domain.Meta{ID: "base-only"}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), Branch: "main",
		CommitInfo: delivery.CommitInfo{SHA: sha, Message: "Update gateway certificates\nLonger details"}, FeatureRefs: []string{"alpha"},
	})
	m.state.Memories = append(m.state.Memories, domain.Memory{Meta: domain.Meta{ID: "choice", ProductID: "p", FeatureID: "alpha"}, Kind: "decision", Title: "Gateway choice"})
	out, err := New(&historySearchStore{memoryStore: m}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Commit: sha})
	if err != nil || out.DecisionsTotal != 1 || out.Decisions[0].MatchedBy != "change_title" || !slices.Equal(out.Decisions[0].MatchedWords, []string{"gateway"}) {
		t.Fatalf("commit message title: %+v %v", out, err)
	}
}

func TestDecisionChangeTitleTieBreak(t *testing.T) {
	_, m := linkFixture(t)
	addMR(m, 96, func(r *domain.MergeRequestObservation) {
		r.FeatureRefs, r.URL, r.Title = []string{"alpha"}, "https://example.com/owner/source/-/merge_requests/96", "Gateway certificates"
	})
	m.state.Memories = []domain.Memory{
		{Meta: domain.Meta{ID: "split", ProductID: "p", FeatureID: "alpha", CreatedAt: historyNow}, Kind: "decision", Title: "Gateway", Reason: "Certificates"},
		{Meta: domain.Meta{ID: "title", ProductID: "p", FeatureID: "alpha", CreatedAt: historyNow.Add(-time.Hour)}, Kind: "decision", Title: "Gateway certificates"},
	}
	out, err := New(&historySearchStore{memoryStore: m}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", MergeRequest: "https://example.com/owner/source/-/merge_requests/96"})
	if err != nil || out.DecisionsTotal != 2 || out.Decisions[0].ID != "title" || out.Decisions[1].ID != "split" {
		t.Fatalf("title tie-break: %+v %v", out, err)
	}
}

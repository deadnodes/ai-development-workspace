package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
)

func TestSQLiteDeadnodesBuiltinAgentRoleMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Update(ctx, func(st *domain.State) error {
		st.Products = []domain.Product{
			{Meta: domain.Meta{ID: "deadnodes"}, Name: "Deadnodes", AgentRoles: &domain.AgentRoles{OrchestratorSkill: "deadnodes-orchestrator-role", WorkerSkill: "deadnodes-worker-role"}},
			{Meta: domain.Meta{ID: "unrelated"}, Name: "No product skill"},
		}
		st.ProductAgentSkills = []domain.ProductAgentSkill{
			{Meta: domain.Meta{ID: "deadnodes-orchestrator", ProductID: "deadnodes"}, AgentSkillInput: domain.AgentSkillInput{Name: "deadnodes-orchestrator-role", Description: "old role", Body: "old"}},
			{Meta: domain.Meta{ID: "deadnodes-worker", ProductID: "deadnodes"}, AgentSkillInput: domain.AgentSkillInput{Name: "deadnodes-worker-role", Description: "old role", Body: "old"}},
			{Meta: domain.Meta{ID: "unrelated-skill", ProductID: "unrelated"}, AgentSkillInput: domain.AgentSkillInput{Name: "unrelated-guide", Description: "keep", Body: "keep"}},
		}
		return nil
	}); err != nil {
		t.Fatal("seed pre-migration state:", err)
	}
	var previousRevision int64
	if err = store.db.QueryRowContext(ctx, "SELECT revision FROM control_revision WHERE id=1").Scan(&previousRevision); err != nil {
		t.Fatal("read pre-migration revision:", err)
	}
	// Rewind only the schema marker to model an installation opened before v5.
	if _, err = store.db.ExecContext(ctx, "PRAGMA user_version=4"); err != nil {
		t.Fatal("rewind SQLite migration marker:", err)
	}
	store.Close()

	store, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal("apply role migration:", err)
	}
	defer store.Close()
	var migratedRevision int64
	if err = store.db.QueryRowContext(ctx, "SELECT revision FROM control_revision WHERE id=1").Scan(&migratedRevision); err != nil || migratedRevision != previousRevision+1 {
		t.Fatalf("migration did not advance control revision: before=%d after=%d err=%v", previousRevision, migratedRevision, err)
	}
	// The SQL itself is safe to replay: it changes neither records nor revision.
	migration, err := sqliteMigrations.ReadFile("sqlite_migrations/005_deadnodes_builtin_agent_roles.sql")
	if err != nil {
		t.Fatal("read role migration:", err)
	}
	if _, err = store.db.ExecContext(ctx, string(migration)); err != nil {
		t.Fatal("replay role migration:", err)
	}
	var replayedRevision int64
	if err = store.db.QueryRowContext(ctx, "SELECT revision FROM control_revision WHERE id=1").Scan(&replayedRevision); err != nil || replayedRevision != migratedRevision {
		t.Fatalf("idempotent replay changed control revision: before=%d after=%d err=%v", migratedRevision, replayedRevision, err)
	}

	state, err := store.Read(ctx)
	if err != nil {
		t.Fatal("read migrated state:", err)
	}
	if len(state.Products) != 2 || state.Products[0].AgentRoles == nil || state.Products[0].AgentRoles.OrchestratorSkill != "rcp-orchestrator" || state.Products[0].AgentRoles.WorkerSkill != "rcp-worker" {
		t.Fatalf("unexpected migrated products: %#v", state.Products)
	}
	if len(state.ProductAgentSkills) != 1 || state.ProductAgentSkills[0].ProductID != "unrelated" || state.ProductAgentSkills[0].Name != "unrelated-guide" {
		t.Fatalf("migration removed or retained wrong product skills: %#v", state.ProductAgentSkills)
	}

	service := application.New(store)
	kit, err := service.AgentKit(ctx, "deadnodes")
	if err != nil || kit.AgentRoles == nil || kit.AgentRoles.OrchestratorSkill != "rcp-orchestrator" || kit.AgentRoles.WorkerSkill != "rcp-worker" {
		t.Fatalf("migrated roles missing from agent kit: %#v, %v", kit.AgentRoles, err)
	}
	for _, name := range []string{"rcp-orchestrator", "rcp-worker"} {
		skill, e := service.AgentSkill(ctx, "deadnodes", name)
		builtIn, ok := skill.(agentguide.Skill)
		if e != nil || !ok || builtIn.Name != name || builtIn.Content == "" {
			t.Errorf("get_agent_skill(%q, deadnodes) = %#v, %v", name, skill, e)
		}
	}
	if _, err = service.AgentKit(ctx, "unrelated"); err != nil {
		t.Fatalf("product without a product role skill failed to load kit: %v", err)
	}
}

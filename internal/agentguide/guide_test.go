package agentguide

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestInstructionsSeparateGeneralDevPolicyFromRestoration(t *testing.T) {
	general, restoration, ok := strings.Cut(Instructions, "For candidate Dev restoration ")
	if !ok {
		t.Fatal("missing restoration protocol")
	}
	for _, guard := range []string{"conditional Dev Flux exception", "actual owner instruction", "complete allowed Dev scope", "independent tests and fresh critic review of the current full head", "explicit squash with a server-side SHA lock", "retrieve rcp-delivery for the complete conditions", "Production, mixed, shared and unknown-scope Flux merges remain human-only", "no additional configuration, CI security, native-path adoption, authentication or permission rights"} {
		if !strings.Contains(general, guard) {
			t.Fatalf("missing current Dev policy guard %q", guard)
		}
	}
	if strings.Contains(general, "human-only reviewed Flux") || strings.Contains(general, "including Dev") || strings.Contains(general, "until an explicit scoped cutover") {
		t.Fatal("obsolete blanket Dev merge restriction")
	}
	const originalRestoration = "use request_candidate_dev_restoration, inspect the complete dev_restoration_plan.hash and PR heads, then separate confirm_candidate_dev_restoration. ATTRIBUTED_CONTROL_CONFIRMATION is attribution only, not authenticated human text/voice approval. External human-only reviewed Flux merge precedes verify_candidate_dev_restoration for all original components and roles, then explicit release_candidate_dev_after_restoration. Use the current recovery selection after request advances epoch/generation; never infer TTL unlock, renewed candidate rights, functional acceptance or Prod permission. See docs/DEV_RESTORATION.md; source changes are not a live installation or stage08 trust cutover. Re-run the host connect command after an instruction-kit update."
	protocol, _, _ := strings.Cut(restoration, " The local release-control doctor command")
	if protocol != originalRestoration {
		t.Fatal("source-specific Dev restoration protocol changed")
	}
}

func TestCanonicalSkillProvenance(t *testing.T) {
	raw, err := files.ReadFile("skills/provenance.json")
	if err != nil {
		t.Fatal(err)
	}
	var sources []struct {
		Name, Commit, Path, SHA256 string
		LocalAmendments            string `json:"local_amendments"`
	}
	if json.Unmarshal(raw, &sources) != nil || len(sources) != 7 {
		t.Fatal("invalid skill provenance")
	}
	expected := map[string]bool{SkillName: true, DeliverySkillName: true, ExecutionSkillName: true, OrchestratorSkillName: true, WorkerSkillName: true, OwnerQuestionsSkillName: true, FillFeaturesSkillName: true}
	for _, source := range sources {
		_, ok := expected[source.Name]
		if !ok {
			t.Fatal("unknown/duplicate skill provenance")
		}
		delete(expected, source.Name)
		if source.Commit != "local-amendment" || source.Path != "internal/agentguide/skills/"+source.Name+"/SKILL.md" || source.SHA256 == "" || source.LocalAmendments == "" {
			t.Fatalf("invalid local skill provenance for %q", source.Name)
		}
		skill, ok := Lookup(source.Name)
		if !ok {
			t.Fatal("missing canonical skill")
		}
		h := sha256.Sum256([]byte(skill.Content))
		actual := hex.EncodeToString(h[:])
		if skill.SHA256 != actual || actual != source.SHA256 {
			t.Fatalf("served bytes differ from local provenance for %q", source.Name)
		}
	}
	if len(expected) != 0 {
		t.Fatal("missing skill provenance")
	}
	for _, name := range []string{"", "../rcp-delivery", "RCP-HANDOFF", "rcp-handoff/SKILL.md", "other"} {
		if _, ok := Lookup(name); ok {
			t.Fatal("unknown skill accepted")
		}
	}
	for _, guard := range []string{"human-only reviewed Flux", "ATTRIBUTED_CONTROL_CONFIRMATION", "request_candidate_dev_restoration", "confirm_candidate_dev_restoration", "all original components and roles", "epoch/generation", "TTL unlock", "update owner", "rcp-delivery", "bounded get_state"} {
		if !strings.Contains(Instructions, guard) {
			t.Fatalf("missing instruction guard %q", guard)
		}
	}
	if strings.Contains(Instructions, "get_product_state") || strings.Contains(Instructions, "proactively offer") {
		t.Fatal("unbounded or implicit adoption guidance")
	}
}

func TestBuiltInSkillsContainNoInstallationSpecificText(t *testing.T) {
	for _, skill := range Get().AllSkills() {
		for _, forbidden := range []string{"DeadNodes", "deadnodes", "RCP_LOCAL_HOOKS", ".workspace/", "platform-dev", "ГОТОВО", "15.0.11"} {
			if strings.Contains(skill.Content, forbidden) {
				t.Errorf("built-in skill %q contains installation-specific text %q", skill.Name, forbidden)
			}
		}
	}
}

func TestBuiltInRoleSkillsAreRegistered(t *testing.T) {
	for _, name := range []string{OrchestratorSkillName, WorkerSkillName, OwnerQuestionsSkillName} {
		skill, ok := Lookup(name)
		if !ok || skill.Content == "" || !BuiltInSkill(name) || !strings.Contains(skill.Content, "name: "+name) {
			t.Fatalf("missing built-in skill %q", name)
		}
	}
	if len(Get().Skills) != 7 || len(Get().AllSkills()) != 7 {
		t.Fatal("built-in kit is incomplete")
	}
}

func TestFillFeaturesSkillAndServerInstruction(t *testing.T) {
	skill, ok := Lookup(FillFeaturesSkillName)
	if !ok {
		t.Fatal("missing rcp-fill-features")
	}
	for _, rule := range []string{"completed_at", "rejected issue whose merge requests were closed without merging", "only when the person asks for it"} {
		if !strings.Contains(skill.Content, rule) {
			t.Fatalf("fill features skill missing %q", rule)
		}
	}
	ownerRule := workflowInstructions[:strings.Index(workflowInstructions, "wakes the orchestrator once")+len("wakes the orchestrator once")]
	if !strings.HasPrefix(Instructions, DecisionInstructions) || !strings.Contains(Instructions[:4096], ownerRule) {
		t.Fatal("decision and owner questions instructions must fit the client window")
	}
}

func TestDeliveryCloseDeploymentGuidance(t *testing.T) {
	skill, ok := Lookup(DeliverySkillName)
	if !ok {
		t.Fatal("missing delivery skill")
	}
	for _, text := range []string{"close_deployment", "DEPLOYMENT_IN_PROGRESS", "PENDING_CHECKS", "VERIFYING_ROLLOUT"} {
		if !strings.Contains(skill.Content, text) {
			t.Fatalf("missing close deployment guidance %q", text)
		}
	}
}

// Package agentconnect installs an explicitly requested project-local agent kit.
package agentconnect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/domain"
)

const configStart = "# BEGIN release-control managed MCP"
const configEnd = "# END release-control managed MCP"
const agentsStart = "<!-- BEGIN release-control managed agent instructions -->"
const agentsEnd = "<!-- END release-control managed agent instructions -->"
const skillMarker = "<!-- release-control managed skill -->\n"

type Options struct {
	URL, Workspace, ProductID, TokenEnv, Name, Profile, Executable, Harness, DataPath string
	CodexNotify                                                                       bool
	CodexAutoApprove                                                                  bool
}
type Binding struct {
	URL        string             `json:"url"`
	ProductID  string             `json:"product_id"`
	ServerName string             `json:"server_name"`
	TokenEnv   string             `json:"token_env,omitempty"`
	Profile    string             `json:"credential_profile,omitempty"`
	AgentRoles *domain.AgentRoles `json:"-"`
}
type kit = agentguide.Kit

func installPaths() []string {
	paths := []string{".codex/config.toml", ".agents/skills/rcp-handoff/SKILL.md", "AGENTS.md", ".release-control.json", ".agents/skills/rcp-delivery/SKILL.md", ".claude/skills/rcp-handoff/SKILL.md", ".claude/skills/rcp-delivery/SKILL.md", ".agents/skills/rcp-execution/SKILL.md", ".claude/skills/rcp-execution/SKILL.md", ".mcp.json", ".claude/settings.json", "CLAUDE.md"}
	for _, dir := range []string{".agents", ".claude"} {
		for _, name := range []string{agentguide.OrchestratorSkillName, agentguide.WorkerSkillName, agentguide.OwnerQuestionsSkillName, agentguide.FillFeaturesSkillName} {
			paths = append(paths, path.Join(dir, "skills", name, "SKILL.md"))
		}
	}
	return paths
}

func Run(ctx context.Context, args []string, out io.Writer) error {
	var o Options
	flags := flag.NewFlagSet("release-control connect", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.StringVar(&o.DataPath, "data", "", "local SQLite file (instead of --url)")
	flags.StringVar(&o.URL, "url", "", "Control Plane base URL")
	flags.StringVar(&o.Workspace, "workspace", "", "project directory")
	flags.StringVar(&o.ProductID, "product-id", "", "Product ID (optional only when server has one Product)")
	flags.StringVar(&o.TokenEnv, "token-env", "", "environment variable containing bearer token; only its name is saved")
	flags.StringVar(&o.Profile, "profile", "", "saved agent credential profile (default if available)")
	flags.StringVar(&o.Executable, "executable", "", "absolute release-control executable for the MCP subprocess (defaults to this executable)")
	flags.StringVar(&o.Name, "name", "release-control", "project MCP server name")
	flags.StringVar(&o.Harness, "harness", "both", "install for codex, claude, or both")
	flags.BoolVar(&o.CodexNotify, "codex-notify", false, "wire the Codex turn-end hook in project config")
	flags.BoolVar(&o.CodexAutoApprove, "codex-auto-approve", false, "allow Codex MCP tools under approval policy never")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if o.Harness == "" {
		o.Harness = "both"
	}
	binding, err := Install(ctx, o)
	if err != nil {
		return err
	}
	if o.DataPath != "" {
		_, err = fmt.Fprintf(out, "Installed local SQLite MCP configuration for %s. No server or token is needed.\n%s\n", o.Harness, agentguide.RoleInstructions)
		return err
	}
	_, err = fmt.Fprintf(out, "Connected project to Product %s at %s.\nInstalled MCP configuration, all six built-in skills, turn-end hook wiring, and agent instructions for %s.\n%s\n%s\n", binding.ProductID, binding.URL, o.Harness, agentguide.RoleInstructions, roleCalls(binding))
	if err == nil && (o.Harness == "codex" || o.Harness == "both") {
		_, err = fmt.Fprintf(out, "Codex turn-end hook line: %s\n", codexNotifyLine(o))
	}
	return err
}

func roleCalls(binding Binding) string {
	roles := binding.AgentRoles
	if roles == nil || !domain.ValidAgentRoleProductID(binding.ProductID) || !domain.ValidAgentSkillName(roles.OrchestratorSkill) || !domain.ValidAgentSkillName(roles.WorkerSkill) {
		return "No Product role skills are currently configured."
	}
	return fmt.Sprintf("Orchestrator: read get_agent_skill(name=%q, product_id=%q).\nWorker: read get_agent_skill(name=%q, product_id=%q).", roles.OrchestratorSkill, binding.ProductID, roles.WorkerSkill, binding.ProductID)
}

func Install(ctx context.Context, o Options) (Binding, error) {
	var binding Binding
	if o.DataPath != "" {
		return installLocal(ctx, o)
	}
	endpoint, err := secureEndpoint(o.URL)
	if err != nil {
		return binding, err
	}
	if o.Workspace == "" {
		return binding, errors.New("--workspace is required")
	}
	if o.Name == "" {
		o.Name = "release-control"
	}
	if o.Harness == "" {
		o.Harness = "both"
	}
	if o.Harness != "codex" && o.Harness != "claude" && o.Harness != "both" {
		return binding, errors.New("--harness must be codex, claude, or both")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(o.Name) {
		return binding, errors.New("MCP name must contain only letters, digits, underscore or hyphen")
	}
	if o.Harness != "claude" {
		if err := userCodexConflict(o.Name); err != nil {
			return binding, err
		}
	}
	token := ""
	if o.TokenEnv != "" && o.Profile != "" {
		return binding, errors.New("choose --profile or --token-env")
	}
	if o.TokenEnv != "" {
		token, err = ResolveCredential(endpoint, "", o.TokenEnv)
	} else {
		profile := o.Profile
		if profile == "" {
			profile = "default"
		}
		token, err = loadCredential(endpoint, profile)
		if err == nil {
			o.Profile = profile
		} else if errors.Is(err, os.ErrNotExist) && o.Profile == "" {
			err = nil
		}
	}
	if err != nil {
		return binding, err
	}
	if o.Executable == "" {
		o.Executable, err = os.Executable()
		if err != nil {
			return binding, err
		}
	}
	if !filepath.IsAbs(o.Executable) || strings.ContainsAny(o.Executable, "\r\n") {
		return binding, errors.New("MCP executable must be an absolute path")
	}
	info, statErr := os.Stat(o.Executable)
	if statErr != nil || !executableFile(info) {
		return binding, errors.New("MCP executable must be an existing executable file")
	}
	absolute, err := filepath.Abs(o.Workspace)
	if err != nil {
		return binding, err
	}
	root, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return binding, err
	}
	info, err = os.Stat(root)
	if err != nil || !info.IsDir() {
		return binding, errors.New("workspace must be an existing directory")
	}
	rootFS, err := os.OpenRoot(root)
	if err != nil {
		return binding, err
	}
	defer rootFS.Close()
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, out any) error {
		request, err := http.NewRequestWithContext(ctx, "GET", endpoint+path, nil)
		if err != nil {
			return errors.New("invalid server request")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(request)
		if err != nil {
			return errors.New("Control Plane request failed")
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			profile := o.Profile
			if o.TokenEnv != "" {
				profile = ""
			}
			if message := unauthorizedMessage(response, profile, token); message != "" {
				return errors.New(message)
			}
			return fmt.Errorf("Control Plane %s returned HTTP %d", path, response.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20+1))
		if err != nil || len(data) > 2<<20 {
			return errors.New("server response unreadable or oversized")
		}
		if err = decodeUniqueJSON(data, out); err != nil {
			return errors.New("server returned invalid JSON")
		}
		return nil
	}
	var kitJSON json.RawMessage
	if err = get("/api/agent-kit", &kitJSON); err != nil {
		return binding, err
	}
	var agentKit kit
	if err = decodeUniqueJSON(kitJSON, &agentKit); err != nil {
		return binding, errors.New("invalid agent kit JSON")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(kitJSON, &fields) != nil {
		return binding, errors.New("invalid agent kit fields")
	}
	// A server without the Delivery plugin sends no delivery skill.
	roles := []string{"skill", "execution_skill", "orchestrator_skill", "worker_skill", "owner_questions_skill", "fill_features_skill"}
	_, hasDelivery := fields["delivery_skill"]
	if hasDelivery {
		roles = append(roles, "delivery_skill")
	}
	if !exactFields(fields, append([]string{"instructions", "skills"}, roles...)...) {
		return binding, errors.New("invalid agent kit fields")
	}
	for _, role := range roles {
		var identity map[string]json.RawMessage
		if json.Unmarshal(fields[role], &identity) != nil || !exactFields(identity, "name", "content", "sha256") {
			return binding, errors.New("invalid agent skill fields")
		}
	}
	for index, skill := range agentKit.AllSkills() {
		known := agentguide.Get().AllSkills()[index].Name
		if known == agentguide.DeliverySkillName && !hasDelivery {
			continue
		}
		if skill.Name != known {
			return binding, errors.New("agent kit skill identity is invalid")
		}
		digest := sha256.Sum256([]byte(skill.Content))
		if skill.Name == "" || skill.Content == "" || skill.SHA256 != hex.EncodeToString(digest[:]) {
			return binding, errors.New("agent kit identity or checksum is invalid")
		}
		front, ok := strings.CutPrefix(skillLF(skill.Content), "---\n")
		front, _, closed := strings.Cut(front, "\n---\n")
		var identity struct {
			Name string `yaml:"name"`
		}
		if !ok || !closed || yaml.Unmarshal([]byte(front), &identity) != nil || identity.Name != skill.Name {
			return binding, errors.New("agent skill frontmatter identity is invalid")
		}
	}
	if agentKit.Instructions == "" {
		return binding, errors.New("agent kit instructions missing")
	}
	if strings.Contains(agentKit.Instructions, agentsStart) || strings.Contains(agentKit.Instructions, agentsEnd) {
		return binding, errors.New("agent kit contains reserved installation markers")
	}
	if o.ProductID == "" {
		profile := o.Profile
		if o.TokenEnv != "" {
			profile = ""
		}
		o.ProductID, err = discoverProduct(ctx, endpoint, token, profile)
		if err != nil {
			return binding, err
		}
	}
	if !validProductID(o.ProductID) {
		return binding, errors.New("invalid Product ID")
	}
	var productContext struct {
		Product struct {
			ID         string             `json:"id"`
			AgentRoles *domain.AgentRoles `json:"agent_roles"`
		} `json:"product"`
	}
	if err = get("/api/products/"+url.PathEscape(o.ProductID)+"/context", &productContext); err != nil {
		return binding, err
	}
	if productContext.Product.ID != o.ProductID {
		return binding, errors.New("Product context identity mismatch; provide --product-id")
	}
	binding = Binding{URL: endpoint, ProductID: o.ProductID, ServerName: o.Name, TokenEnv: o.TokenEnv, Profile: o.Profile, AgentRoles: productContext.Product.AgentRoles}
	paths := installPaths()
	plans := make([]filePlan, 0, len(paths))
	var outside string
	for _, path := range paths {
		plan, err := readPlan(rootFS, path)
		if err != nil {
			return Binding{}, err
		}
		plans = append(plans, plan)
	}
	plans[0].after = plans[0].before
	if o.Harness != "claude" {
		outside, err = stripBlock(string(plans[0].before), configStart, configEnd)
		if err != nil {
			return Binding{}, err
		}
		var parsed map[string]any
		if err = toml.Unmarshal([]byte(outside), &parsed); err != nil {
			return Binding{}, errors.New("existing project TOML is invalid; no files changed")
		}
		if servers, exists := parsed["mcp_servers"]; exists {
			table, ok := servers.(map[string]any)
			if !ok {
				return Binding{}, errors.New("existing mcp_servers is not a TOML table")
			}
			if _, exists = table[o.Name]; exists {
				return Binding{}, errors.New("unmanaged MCP server already uses requested name")
			}
		}
		args := "\"mcp\", \"--url\", " + strconv.Quote(endpoint)
		if o.Profile != "" {
			args += ", \"--profile\", " + strconv.Quote(o.Profile)
		}
		if o.TokenEnv != "" {
			args += ", \"--token-env\", " + strconv.Quote(o.TokenEnv)
		}
		entry := "[mcp_servers." + strconv.Quote(o.Name) + "]\ncommand = " + strconv.Quote(o.Executable) + "\nargs = [" + args + "]\n"
		if o.TokenEnv != "" {
			// Codex reads the env token itself; a direct URL entry keeps
			// default_tools_approval_mode effective in `codex exec`, which
			// ignores it for stdio servers (verified with codex-cli 0.167).
			entry = "[mcp_servers." + strconv.Quote(o.Name) + "]\nurl = " + strconv.Quote(endpoint+"/mcp") + "\nbearer_token_env_var = " + strconv.Quote(o.TokenEnv) + "\n"
		}
		if o.CodexAutoApprove {
			entry += "default_tools_approval_mode = \"approve\"\n"
		}
		plans[0].after = []byte(appendBlock(outside, configStart, configEnd, entry))
		if err = toml.Unmarshal(plans[0].after, &parsed); err != nil {
			return Binding{}, errors.New("managed MCP entry conflicts with existing TOML")
		}
		if o.CodexNotify {
			parsed["notify"] = []string{filepath.Join(homeDir(), ".local/share/release-control/hooks/rcp-turn-end.sh"), "--config", hookConfigPath(o.ProductID)}
			plans[0].after, err = toml.Marshal(parsed)
			if err != nil {
				return Binding{}, errors.New("could not merge Codex notify setting")
			}
		}
	}
	for _, skill := range agentKit.AllSkills() {
		if skill.Name == "" {
			continue
		}
		for _, target := range []string{path.Join(".agents", "skills", skill.Name, "SKILL.md"), path.Join(".claude", "skills", skill.Name, "SKILL.md")} {
			pathIndex := -1
			for i, path := range installPaths() {
				if path == target {
					pathIndex = i
					break
				}
			}
			if pathIndex < 0 {
				return Binding{}, errors.New("agent skill install path missing")
			}
			plan := &plans[pathIndex]
			existing := skillLF(string(plan.before))
			if plan.exists && !strings.HasSuffix(existing, skillMarker) && existing != skillLF(skill.Content) {
				return Binding{}, fmt.Errorf("unmanaged %s skill exists; no files changed", skill.Name)
			}
			plan.after = installedSkill(skill.Content)
			if plan.exists && existing == string(plan.after) {
				plan.after = plan.before
			}
		}
	}
	// Claude Code reads project MCP servers from .mcp.json. Decode and merge the
	// JSON object so unrelated servers and settings survive reconnects.
	plans[9].after = plans[9].before
	if o.Harness != "codex" {
		claudeMCP, err := mergeClaudeMCP(plans[9].before, o, endpoint)
		if err != nil {
			return Binding{}, err
		}
		plans[9].after = claudeMCP
	}
	plans[10].after = plans[10].before
	if o.Harness != "codex" {
		claudeSettings, err := mergeStopHook(plans[10].before, o, endpoint)
		if err != nil {
			return Binding{}, err
		}
		plans[10].after = claudeSettings
	}
	outside, err = stripBlock(string(plans[2].before), agentsStart, agentsEnd)
	if err != nil {
		return Binding{}, err
	}
	instructions := fmt.Sprintf("Control Plane: %s\nProduct ID: %s\nMCP server: %s\nBinding: `.release-control.json`.\n\n%s\n\nUse the installed `rcp-handoff` skill for checkpoints, pause and context transfer, and `rcp-delivery` for Feature delivery within existing policy and authority, and `rcp-fill-features` when reviewing unlinked Jira and GitLab work. Record work checkpoints in the Control Plane through MCP; resume the Product/Feature before changing code.\n", endpoint, o.ProductID, o.Name, agentKit.Instructions)
	if !hasDelivery {
		instructions = strings.Replace(instructions, ", and `rcp-delivery` for Feature delivery within existing policy and authority", "", 1)
	}
	instructions += "\n" + roleCalls(binding) + "\n"
	plans[2].after = []byte(appendBlock(outside, agentsStart, agentsEnd, instructions))
	plans[11].after = plans[11].before
	if o.Harness != "codex" {
		outside, err = stripBlock(string(plans[11].before), agentsStart, agentsEnd)
		if err != nil {
			return Binding{}, err
		}
		plans[11].after = []byte(appendBlock(outside, agentsStart, agentsEnd, instructions))
	}
	if plans[3].exists {
		var prior Binding
		decoder := json.NewDecoder(bytes.NewReader(plans[3].before))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&prior); err != nil || prior.URL == "" || prior.ProductID == "" || prior.ServerName == "" {
			return Binding{}, errors.New("unmanaged or invalid .release-control.json exists")
		}
		if decoder.Decode(new(any)) != io.EOF {
			return Binding{}, errors.New("invalid trailing binding content")
		}
	}
	plans[3].after, err = json.MarshalIndent(binding, "", "  ")
	if err != nil {
		return Binding{}, err
	}
	plans[3].after = append(plans[3].after, '\n')
	if !hasDelivery {
		// Nothing to install; a copy from an earlier connect stays as it is.
		plans = slices.DeleteFunc(plans, func(p filePlan) bool {
			return strings.Contains(filepath.ToSlash(p.relative), "/"+agentguide.DeliverySkillName+"/")
		})
	}
	hookSnapshot, hookErr := installHookFiles(ctx, o, endpoint)
	if hookErr != nil {
		return Binding{}, hookErr
	}
	if err = commitPlans(ctx, rootFS, plans); err != nil {
		if rollbackErr := rollbackHookFiles(context.Background(), hookSnapshot); rollbackErr != nil {
			return Binding{}, fmt.Errorf("connect failed and hook rollback was incomplete: %w", errors.Join(err, rollbackErr))
		}
		return Binding{}, err
	}
	return binding, nil
}

func exactFields(fields map[string]json.RawMessage, names ...string) bool {
	if len(fields) != len(names) {
		return false
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return false
		}
	}
	return true
}

func stripBlock(content, start, end string) (string, error) {
	starts, ends := strings.Count(content, start), strings.Count(content, end)
	if starts == 0 && ends == 0 {
		return content, nil
	}
	if starts != 1 || ends != 1 {
		return "", errors.New("ambiguous managed block markers")
	}
	i, j := strings.Index(content, start), strings.Index(content, end)
	if j < i || (i > 0 && content[i-1] != '\n') {
		return "", errors.New("invalid managed block boundaries")
	}
	j += len(end)
	if j < len(content) && content[j] != '\n' && content[j] != '\r' {
		return "", errors.New("invalid managed block end")
	}
	if j < len(content) && content[j] == '\r' {
		j++
	}
	if j < len(content) && content[j] == '\n' {
		j++
	}
	return content[:i] + content[j:], nil
}
func appendBlock(content, start, end, body string) string {
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + start + "\n" + strings.TrimRight(body, "\n") + "\n" + end + "\n"
}

func skillLF(content string) string { return strings.ReplaceAll(content, "\r\n", "\n") }

func installedSkill(content string) []byte {
	return []byte(strings.TrimRight(skillLF(content), "\n") + "\n\n" + skillMarker)
}

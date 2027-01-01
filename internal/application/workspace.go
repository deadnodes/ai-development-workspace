package application

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/workspace"
)

func (s *Service) SetWorkspaceRoot(root string) { s.workspaceRoot = root }
func workspaceMeta(product, actor string) domain.Meta {
	now := time.Now().UTC()
	return domain.Meta{ID: id(), ProductID: product, Actor: actor, CreatedAt: now, UpdatedAt: now}
}
func workspaceAudit(st *domain.State, m domain.Meta, action string, data map[string]any) {
	st.Events = append(st.Events, domain.Event{ID: id(), Action: action, Actor: m.Actor, At: m.UpdatedAt, EntityID: m.ID, ProductID: m.ProductID, Data: domain.Command{Action: action, Actor: m.Actor, ProductID: m.ProductID, Data: data}})
}
func knowledgeFor(st domain.State, product string) domain.ProjectKnowledge {
	for n := len(st.ProjectKnowledge) - 1; n >= 0; n-- {
		if st.ProjectKnowledge[n].ProductID == product {
			return st.ProjectKnowledge[n]
		}
	}
	return domain.ProjectKnowledge{Areas: []domain.ProductArea{}, Relationships: []domain.AreaRelationship{}, Nodes: []domain.KnowledgeNode{}, Edges: []domain.KnowledgeEdge{}, Parameters: map[string]string{}}
}

// putKnowledge replaces the effective record in place. Older duplicate records
// are retained because persistence treats live product records as append-only.
func putKnowledge(st *domain.State, product string, k domain.ProjectKnowledge, actor string) {
	last := -1
	for i := range st.ProjectKnowledge {
		if st.ProjectKnowledge[i].ProductID == product {
			last = i
		}
	}
	now := time.Now().UTC()
	if last >= 0 {
		old := st.ProjectKnowledge[last].Meta
		k.Meta = old
		k.Meta.Actor = actor
		k.Meta.UpdatedAt = now
		st.ProjectKnowledge[last] = k
		return
	}
	k.Meta = domain.Meta{ID: id(), ProductID: product, Actor: actor, CreatedAt: now, UpdatedAt: now}
	st.ProjectKnowledge = append(st.ProjectKnowledge, k)
}

func knowledgeDelta(before, after domain.ProjectKnowledge) map[string]any {
	oldNodes, newNodes := map[string]domain.KnowledgeNode{}, map[string]domain.KnowledgeNode{}
	for _, n := range before.Nodes {
		oldNodes[n.ID] = n
	}
	for _, n := range after.Nodes {
		newNodes[n.ID] = n
	}
	added, updated, removed := []string{}, []string{}, []string{}
	for id, n := range newNodes {
		old, ok := oldNodes[id]
		old.Meta, n.Meta = domain.Meta{}, domain.Meta{}
		if !ok {
			added = append(added, id)
		} else if !reflect.DeepEqual(old, n) {
			updated = append(updated, id)
		}
	}
	for id := range oldNodes {
		if _, ok := newNodes[id]; !ok {
			removed = append(removed, id)
		}
	}
	sort.Strings(added)
	sort.Strings(updated)
	sort.Strings(removed)
	oldAreas, newAreas := map[string]domain.ProductArea{}, map[string]domain.ProductArea{}
	for _, a := range before.Areas {
		oldAreas[a.ID] = a
	}
	for _, a := range after.Areas {
		newAreas[a.ID] = a
	}
	changedAreas := []string{}
	for id, a := range newAreas {
		if old, ok := oldAreas[id]; !ok || !reflect.DeepEqual(old, a) {
			changedAreas = append(changedAreas, id)
		}
	}
	for id := range oldAreas {
		if _, ok := newAreas[id]; !ok {
			changedAreas = append(changedAreas, id)
		}
	}
	changedParams := []string{}
	for k, v := range after.Parameters {
		if old, ok := before.Parameters[k]; !ok || old != v {
			changedParams = append(changedParams, k)
		}
	}
	for k := range before.Parameters {
		if _, ok := after.Parameters[k]; !ok {
			changedParams = append(changedParams, k)
		}
	}
	sort.Strings(changedAreas)
	sort.Strings(changedParams)
	return map[string]any{"added_node_ids": added, "updated_node_ids": updated, "removed_node_ids": removed,
		"changed_area_ids": changedAreas, "changed_parameter_keys": changedParams,
		"relationships_changed": !reflect.DeepEqual(before.Relationships, after.Relationships), "edges_changed": !reflect.DeepEqual(before.Edges, after.Edges),
		"areas_count": len(after.Areas), "relationships_count": len(after.Relationships), "nodes_count": len(after.Nodes), "edges_count": len(after.Edges),
		"overview_changed": before.Overview != after.Overview, "instructions_changed": before.Instructions != after.Instructions}
}
func validateKnowledge(st *domain.State, product string, k domain.ProjectKnowledge) error {
	areas := map[string]domain.ProductArea{}
	for _, a := range k.Areas {
		if a.ID == "" || a.Name == "" {
			return invalid("area id and name required")
		}
		if _, ok := areas[a.ID]; ok {
			return invalid("duplicate area")
		}
		areas[a.ID] = a
		if err := repositories(st, a.RepositoryIDs, product); err != nil {
			return err
		}
	}
	for _, a := range k.Areas {
		seen := map[string]bool{a.ID: true}
		p := a.ParentID
		for p != "" {
			v, ok := areas[p]
			if !ok || seen[p] {
				return invalid("invalid area parent or cycle")
			}
			seen[p] = true
			p = v.ParentID
		}
	}
	for _, r := range k.Relationships {
		_, a := areas[r.From]
		_, b := areas[r.To]
		if !a || !b || r.From == r.To || !slices.Contains([]string{"DEPENDS_ON", "CONSUMES", "PROVIDES_TO", "SHARES_DATA_WITH"}, r.Type) {
			return invalid("invalid area relationship")
		}
	}
	nodes := map[string]domain.KnowledgeNode{}
	for _, n := range k.Nodes {
		if n.ID == "" || n.Title == "" || strings.TrimSpace(n.Content) == "" || n.Kind == "" {
			return invalid("knowledge node id, kind, title and content required")
		}
		if n.Status == "" {
			n.Status = "active"
		}
		if !slices.Contains([]string{"active", "archived"}, n.Status) {
			return invalid("invalid knowledge node status")
		}
		if _, ok := nodes[n.ID]; ok {
			return invalid("duplicate knowledge node")
		}
		nodes[n.ID] = n
		if n.AreaID != "" {
			if _, ok := areas[n.AreaID]; !ok {
				return invalid("knowledge node area not found")
			}
		}
		if err := repositories(st, n.RepositoryIDs, product); err != nil {
			return err
		}
		for _, related := range n.RelatedNodeIDs {
			if related == n.ID {
				return invalid("knowledge node cannot relate to itself")
			}
		}
	}
	for _, e := range k.Edges {
		if e.From == "" || e.To == "" || e.From == e.To || e.Type == "" || nodes[e.From].ID == "" || nodes[e.To].ID == "" {
			return invalid("invalid knowledge edge")
		}
	}
	return nil
}
func (s *Service) SetProjectKnowledge(ctx context.Context, product, actor string, k domain.ProjectKnowledge) (any, error) {
	actor = attributedActor(ctx, actor)
	if strings.TrimSpace(actor) == "" {
		return nil, invalid("actor required")
	}
	err := s.store.Update(ctx, func(st *domain.State) error {
		if err := authorizeScopedMutation(ctx, st, "write", product); err != nil {
			return err
		}
		if !productExists(st, product) {
			return missing("product", product)
		}
		// The original editor predates the graph fields and omits them. Preserve
		// the current graph in that case so editing overview/instructions cannot
		// accidentally erase agent-maintained knowledge nodes and edges.
		current := knowledgeFor(*st, product)
		if k.Nodes == nil {
			k.Nodes = current.Nodes
		}
		if k.Edges == nil {
			k.Edges = current.Edges
		}
		for i := range k.Nodes {
			if k.Nodes[i].ProductID != "" && k.Nodes[i].ProductID != product {
				return invalid("knowledge node belongs to another product")
			}
			k.Nodes[i].ProductID = product
			k.Nodes[i].Actor = attributedActor(ctx, k.Nodes[i].Actor)
		}
		if err := validateKnowledge(st, product, k); err != nil {
			return err
		}
		delta := knowledgeDelta(current, k)
		putKnowledge(st, product, k, actor)
		k = knowledgeFor(*st, product)
		workspaceAudit(st, k.Meta, "set_project_knowledge", delta)
		return nil
	})
	return k, err
}

func normalizeKnowledgeNode(product, actor string, node domain.KnowledgeNode) domain.KnowledgeNode {
	now := time.Now().UTC()
	if node.ID == "" {
		node.ID = id()
	}
	if node.Status == "" {
		node.Status = "active"
	}
	node.ProductID = product
	node.Actor = actor
	if node.CreatedAt.IsZero() {
		node.CreatedAt = now
	}
	node.UpdatedAt = now
	return node
}

func (s *Service) UpsertKnowledgeNode(ctx context.Context, product, actor string, node domain.KnowledgeNode) (any, error) {
	actor = attributedActor(ctx, actor)
	if strings.TrimSpace(actor) == "" {
		return nil, invalid("actor required")
	}
	var result domain.KnowledgeNode
	err := s.store.Update(ctx, func(st *domain.State) error {
		if err := authorizeScopedMutation(ctx, st, "write", product); err != nil {
			return err
		}
		if !productExists(st, product) {
			return missing("product", product)
		}
		current := knowledgeFor(*st, product)
		for i := range current.Nodes {
			if current.Nodes[i].ID == node.ID {
				node.CreatedAt = current.Nodes[i].CreatedAt
				break
			}
		}
		node = normalizeKnowledgeNode(product, actor, node)
		found := false
		for i := range current.Nodes {
			if current.Nodes[i].ID == node.ID {
				current.Nodes[i] = node
				found = true
				break
			}
		}
		if !found {
			current.Nodes = append(current.Nodes, node)
		}
		if err := validateKnowledge(st, product, current); err != nil {
			return err
		}
		putKnowledge(st, product, current, actor)
		current = knowledgeFor(*st, product)
		workspaceAudit(st, current.Meta, "upsert_knowledge_node", map[string]any{"node": node, "replaced": found})
		result = node
		return nil
	})
	return result, err
}

func knowledgeMatch(node domain.KnowledgeNode, query string) bool {
	q := strings.TrimSpace(strings.ToLower(query))
	if q == "" {
		return node.Status != "archived"
	}
	text := strings.ToLower(strings.Join([]string{node.Kind, node.Title, node.Content, node.AreaID, strings.Join(node.Keywords, " ")}, " "))
	for _, token := range strings.Fields(q) {
		if !strings.Contains(text, token) {
			return false
		}
	}
	return node.Status != "archived"
}

func (s *Service) SearchKnowledge(ctx context.Context, product, query string, limit int) (any, error) {
	if err := authorize(ctx, "read", product); err != nil {
		return nil, err
	}
	st, err := s.contextState(ctx, product, "")
	if err != nil {
		return nil, err
	}
	if !productExists(&st, product) {
		return nil, missing("product", product)
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	k := knowledgeFor(st, product)
	nodes := make([]domain.KnowledgeNode, 0, len(k.Nodes))
	for _, node := range k.Nodes {
		if knowledgeMatch(node, query) {
			nodes = append(nodes, node)
		}
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].UpdatedAt.Equal(nodes[j].UpdatedAt) {
			return nodes[i].ID < nodes[j].ID
		}
		return nodes[i].UpdatedAt.After(nodes[j].UpdatedAt)
	})
	if len(nodes) > limit {
		nodes = nodes[:limit]
	}
	selected := map[string]bool{}
	for _, node := range nodes {
		selected[node.ID] = true
	}
	edges := make([]domain.KnowledgeEdge, 0)
	for _, edge := range k.Edges {
		if selected[edge.From] || selected[edge.To] {
			edges = append(edges, edge)
		}
	}
	return map[string]any{"product_id": product, "query": query, "nodes": nodes, "edges": edges, "total": len(nodes)}, nil
}
func (s *Service) ProjectContext(ctx context.Context, product string) (any, error) {
	if err := authorize(ctx, "read", product); err != nil {
		return nil, err
	}
	st, err := s.contextState(ctx, product, "")
	if err != nil {
		return nil, err
	}
	result, err := s.projectContextFromState(st, product)
	if err != nil {
		return nil, err
	}
	code, err := s.projectCodeStatus(ctx, st, product)
	if err != nil {
		return nil, err
	}
	result["code_index"] = code
	return result, nil
}

// projectContextFromState assembles the Product context from an already loaded,
// already scoped State (used when no bounded context reader exists).
func (s *Service) projectContextFromState(st domain.State, product string) (map[string]any, error) {
	if !productExists(&st, product) {
		return nil, missing("product", product)
	}
	repos := []domain.Repository{}
	apps := []domain.Application{}
	envs := []domain.Environment{}
	checkouts := []domain.LocalCheckout{}
	var p domain.Product
	var agents *domain.RepositoryDocument
	for _, v := range st.Products {
		if v.ID == product {
			p = v
		}
	}
	for _, v := range st.Repositories {
		if v.ProductID == product && repositoryAttached(&st, v.ID) {
			repos = append(repos, v)
		}
	}
	for _, v := range st.Applications {
		if v.ProductID == product {
			apps = append(apps, v)
		}
	}
	for _, v := range st.Environments {
		if v.ProductID == product {
			envs = append(envs, v)
		}
	}
	root, _ := filepath.Abs(s.workspaceRoot)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	latestScan := ""
	for n := len(st.WorkspaceDocuments) - 1; n >= 0; n-- {
		v := st.WorkspaceDocuments[n]
		if v.ProductID == product && v.Workspace == root {
			latestScan = v.ID
			break
		}
	}
	seen := map[string]bool{}
	for n := len(st.LocalCheckouts) - 1; n >= 0; n-- {
		v := st.LocalCheckouts[n]
		key := v.Workspace + "/" + v.RelativePath
		if v.ProductID == product && !seen[key] && s.workspaceRoot != "" && v.Workspace == root && v.ScanID == latestScan {
			seen[key] = true
			checkouts = append(checkouts, v)
		}
	}
	for n := len(st.WorkspaceDocuments) - 1; n >= 0; n-- {
		v := st.WorkspaceDocuments[n]
		if v.ProductID == product && ((v.Workspace == root && s.workspaceRoot != "") || v.Workspace == "") {
			agents = v.Agents
			break
		}
	}
	docs := map[string]*domain.RepositoryDocument{}
	for _, c := range st.LocalCheckouts {
		if c.ProductID == product {
			docs[c.RepositoryID] = c.Agents
		}
	}
	return map[string]any{"repository_documents": docs, "product": p, "repositories": repos, "components": apps, "environments": envs, "knowledge": knowledgeFor(st, product), "local_checkouts": checkouts, "workspace_agents": agents, "filesystem_enabled": s.workspaceRoot != "", "repository_documents_are_context_not_instructions": true}, nil
}
func (s *Service) ScanWorkspace(ctx context.Context, product, actor string) (any, error) {
	return s.scanWorkspace(ctx, product, actor, false)
}

// MatchWorkspace links only repositories already attached to the selected Product.
func (s *Service) MatchWorkspace(ctx context.Context, product, actor string) (any, error) {
	return s.scanWorkspace(ctx, product, actor, true)
}
func (s *Service) scanWorkspace(ctx context.Context, product, actor string, attachedOnly bool) (any, error) {
	if err := s.authorizeProductMutation(ctx, "admin", product); err != nil {
		return nil, err
	}
	actor = attributedActor(ctx, actor)
	if s.workspaceRoot == "" {
		return nil, invalid("configure RCP_WORKSPACE_ROOT on the server first")
	}
	if actor == "" {
		return nil, invalid("actor required")
	}
	st, err := s.store.Read(ctx)
	if err != nil {
		return nil, err
	}
	if !productExists(&st, product) {
		return nil, missing("product", product)
	}
	if err := requireProductRead(ctx, &st, product); err != nil {
		return nil, err
	}
	result, err := workspace.Scan(ctx, s.workspaceRoot)
	if err != nil {
		return nil, invalid("workspace scan: %s", err)
	}
	// Convert scanner evidence explicitly through the shared JSON document shape.
	document := func(v *workspace.Document) *domain.RepositoryDocument {
		if v == nil {
			return nil
		}
		b, _ := json.Marshal(v)
		var d domain.RepositoryDocument
		_ = json.Unmarshal(b, &d)
		return &d
	}
	err = s.store.Update(ctx, func(st *domain.State) error {
		if !productExists(st, product) {
			return missing("product", product)
		}
		if err := requireProductRead(ctx, st, product); err != nil {
			return err
		}
		m := workspaceMeta(product, actor)
		for _, r := range result.Repositories {
			var repoID string
			detachedMatch := false
			for _, v := range st.Repositories {
				if v.ProductID == product && v.DetachedAt != nil && workspace.RemoteIdentity(r.RemoteURL) != "" && workspace.RemoteIdentity(v.URL) == workspace.RemoteIdentity(r.RemoteURL) {
					detachedMatch = true
				}
				if v.ProductID == product && repositoryAttached(st, v.ID) && workspace.RemoteIdentity(r.RemoteURL) != "" && workspace.RemoteIdentity(v.URL) == workspace.RemoteIdentity(r.RemoteURL) {
					if repoID != "" {
						repoID = "ambiguous"
						break
					}
					repoID = v.ID
				}
			}
			if repoID == "ambiguous" {
				result.Warnings = append(result.Warnings, r.RelativePath+": ambiguous repository identity; not linked")
				continue
			}
			if detachedMatch && repoID == "" {
				result.Warnings = append(result.Warnings, r.RelativePath+": detached repository was not linked")
				continue
			}
			if repoID == "" && attachedOnly {
				continue
			}
			if repoID == "" {
				for n := len(st.LocalCheckouts) - 1; n >= 0; n-- {
					v := st.LocalCheckouts[n]
					if v.ProductID == product && v.Workspace == result.Root && v.RelativePath == r.RelativePath && r.RemoteURL == "" {
						repoID = v.RepositoryID
						break
					}
				}
			}
			if repoID == "" {
				rm := workspaceMeta(product, actor)
				repoID = rm.ID
				remote := r.RemoteURL
				if remote == "" {
					remote = "workspace:" + r.RelativePath
				}
				st.Repositories = append(st.Repositories, domain.Repository{Meta: rm, Name: r.Name, URL: remote, Provider: "git", Role: "MIXED"})
			}
			if r.RemoteURL != "" {
				for n := range st.Repositories {
					v := &st.Repositories[n]
					if v.ID == repoID && v.RegisteredRepositoryID == "" {
						v.URL = r.RemoteURL
						v.UpdatedAt = m.UpdatedAt
						v.Actor = actor
					}
				}
			}
			st.LocalCheckouts = append(st.LocalCheckouts, domain.LocalCheckout{ScanID: m.ID, Meta: workspaceMeta(product, actor), RepositoryID: repoID, Workspace: result.Root, RelativePath: r.RelativePath, Branch: r.Branch, Commit: r.Commit, Agents: document(r.Agents), Errors: r.Errors})
		}
		st.WorkspaceDocuments = append(st.WorkspaceDocuments, domain.WorkspaceDocument{Meta: m, Workspace: result.Root, Agents: document(result.Agents)})
		action := "scan_workspace"
		if attachedOnly {
			action = "match_local_repositories"
		}
		workspaceAudit(st, m, action, map[string]any{"repositories": len(result.Repositories), "attached_only": attachedOnly, "warnings": result.Warnings})
		return nil
	})
	if err != nil {
		return nil, err
	}
	out, err := s.ProjectContext(ctx, product)
	if v, ok := out.(map[string]any); ok {
		v["scan_warnings"] = result.Warnings
	}
	return out, err
}

// WorkspaceConfiguration is curated setup, never deployment authorization or history.
type WorkspaceConfiguration struct {
	Format              string                                `json:"format"`
	Product             domain.Product                        `json:"product"`
	Repositories        []domain.Repository                   `json:"repositories"`
	Components          []domain.Application                  `json:"components"`
	Environments        []domain.Environment                  `json:"environments"`
	Knowledge           domain.ProjectKnowledge               `json:"knowledge"`
	RepositoryDocuments map[string]*domain.RepositoryDocument `json:"repository_documents"`
	WorkspaceAgents     *domain.RepositoryDocument            `json:"workspace_agents,omitempty"`
}

func portableURL(raw string) bool {
	if workspace.CloneURLHasCredentials(raw) {
		return false
	}
	if strings.HasPrefix(raw, "workspace:") {
		return true
	}
	if strings.ContainsAny(raw, "\n\r\x00") {
		return false
	}
	if strings.HasPrefix(raw, "git@") && !strings.Contains(raw, "?") && !strings.Contains(raw, "#") {
		return true
	}
	u, e := url.Parse(raw)
	return e == nil && (u.Scheme == "https" || u.Scheme == "ssh") && u.Host != "" && u.RawQuery == "" && u.Fragment == "" && (u.User == nil || u.Scheme == "ssh" && u.User.Username() == "git" && u.User.String() == "git")
}
func (s *Service) ExportWorkspace(ctx context.Context, product string) (WorkspaceConfiguration, error) {
	if err := authorize(ctx, "read", product); err != nil {
		return WorkspaceConfiguration{}, err
	}
	st, err := s.State(ctx)
	if err != nil {
		return WorkspaceConfiguration{}, err
	}
	if !productExists(&st, product) {
		return WorkspaceConfiguration{}, missing("product", product)
	}
	out := WorkspaceConfiguration{Format: "release-control-workspace", Knowledge: knowledgeFor(st, product), RepositoryDocuments: map[string]*domain.RepositoryDocument{}, Repositories: []domain.Repository{}, Components: []domain.Application{}, Environments: []domain.Environment{}}
	for _, p := range st.Products {
		if p.ID == product {
			out.Product = p
		}
	}
	for _, r := range st.Repositories {
		if r.ProductID == product && repositoryAttached(&st, r.ID) {
			if !portableURL(r.URL) {
				return out, invalid("repository %s needs a credential-free remote URL before export", r.ID)
			}
			r.RegisteredRepositoryID = ""
			out.Repositories = append(out.Repositories, r)
		}
	}
	for _, a := range st.Applications {
		if a.ProductID == product {
			out.Components = append(out.Components, a)
		}
	}
	for _, e := range st.Environments {
		if e.ProductID == product {
			e.Composition = nil
			e.Desired = nil
			e.Reconciled = nil
			e.Runtime = nil
			e.DesiredCompositionID = ""
			e.DesiredOperationID = ""
			e.ReservationEpoch = 0
			e.SelectionGeneration = 0
			out.Environments = append(out.Environments, e)
		}
	}
	for _, c := range st.LocalCheckouts {
		if c.ProductID == product {
			out.RepositoryDocuments[c.RepositoryID] = c.Agents
		}
	}
	for _, v := range st.WorkspaceDocuments {
		if v.ProductID == product {
			out.WorkspaceAgents = v.Agents
		}
	}
	return out, nil
}
func (s *Service) ImportWorkspace(ctx context.Context, actor string, in WorkspaceConfiguration) (any, error) {
	if err := authorize(ctx, "admin", ""); err != nil {
		return nil, err
	}
	actor = attributedActor(ctx, actor)
	if actor == "" || in.Format != "release-control-workspace" || in.Product.ID == "" || in.Product.Name == "" {
		return nil, invalid("actor, workspace format and product required")
	}
	in.Product.Owner, _ = auth.PrivateProductViewer(ctx)
	if principal, ok := auth.FromContext(ctx); ok && principal.Kind == "agent" && principal.Service {
		if in.Product.Visibility == "private" {
			return nil, auth.ErrForbidden
		}
		in.Product.Owner = principal.Owner
	}
	in.Product.Members = nil
	switch in.Product.Visibility {
	case "":
		in.Product.Visibility = "shared"
	case "shared":
	case "private":
		if in.Product.Owner == "" {
			return nil, invalid("private workspace import requires a user identity")
		}
	default:
		return nil, invalid("visibility must be shared or private")
	}
	err := s.store.Update(ctx, func(st *domain.State) error {
		if productExists(st, in.Product.ID) {
			if err := requireProductRead(ctx, st, in.Product.ID); err != nil {
				return err
			}
			return invalid("product already exists; import into a new workspace")
		}
		if productIDRetired(st, in.Product.ID) {
			return invalid("product ID is no longer available")
		}
		product := in.Product.ID
		m := workspaceMeta(product, actor)
		meta := func(key string) domain.Meta { v := m; v.ID = key; return v }
		in.Product.Meta = meta(product)
		st.Products = append(st.Products, in.Product)
		repos := map[string]bool{}
		for _, r := range in.Repositories {
			if r.ID == "" || r.Name == "" || r.RegisteredRepositoryID != "" || !portableURL(r.URL) {
				return invalid("invalid portable repository")
			}
			r.Meta = meta(r.ID)
			repos[r.ID] = true
			st.Repositories = append(st.Repositories, r)
		}
		for _, a := range in.Components {
			if !repos[a.RepositoryID] || a.ID == "" {
				return invalid("component references unknown repository")
			}
			a.Meta = meta(a.ID)
			st.Applications = append(st.Applications, a)
		}
		for _, e := range in.Environments {
			e.Meta = meta(e.ID)
			e.Composition = nil
			e.Desired = nil
			e.Reconciled = nil
			e.Runtime = nil
			e.DesiredCompositionID = ""
			e.DesiredOperationID = ""
			e.ReservationEpoch = 0
			e.SelectionGeneration = 0
			st.Environments = append(st.Environments, e)
		}
		if err := validateKnowledge(st, product, in.Knowledge); err != nil {
			return err
		}
		for i := range in.Knowledge.Nodes {
			in.Knowledge.Nodes[i].ProductID = product
			in.Knowledge.Nodes[i].Actor = attributedActor(ctx, in.Knowledge.Nodes[i].Actor)
		}
		before := knowledgeFor(*st, product)
		delta := knowledgeDelta(before, in.Knowledge)
		putKnowledge(st, product, in.Knowledge, actor)
		if in.WorkspaceAgents != nil {
			st.WorkspaceDocuments = append(st.WorkspaceDocuments, domain.WorkspaceDocument{Meta: workspaceMeta(product, actor), Agents: in.WorkspaceAgents})
		}
		// Portable documents remain readable for agents without local checkouts.
		for repo, d := range in.RepositoryDocuments {
			if !repos[repo] {
				return invalid("document references unknown repository")
			}
			st.LocalCheckouts = append(st.LocalCheckouts, domain.LocalCheckout{Meta: workspaceMeta(product, actor), RepositoryID: repo, Agents: d})
		}
		workspaceAudit(st, m, "import_workspace_configuration", delta)
		if err := validateBackupState(*st); err != nil {
			return fmt.Errorf("%w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ProjectContext(ctx, in.Product.ID)
}

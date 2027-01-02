package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

// A context without a principal is reserved for the trusted local application and
// internally constructed worker contexts. Authenticated transports fail closed
// before calling this layer when no principal is available.
func attributedActor(ctx context.Context, actor string) string {
	if p, ok := auth.FromContext(ctx); ok {
		return p.ID
	}
	return actor
}
func instanceAdmin(p auth.Principal) bool {
	return (p.Kind == "human" || (p.Kind == "service" && p.ID == "service/bootstrap")) && p.Role == "admin" && slices.Contains(p.Permissions, "admin") && slices.Contains(p.Products, "*")
}

func maySetProductVisibility(ctx context.Context, product *domain.Product) bool {
	if principal, ok := auth.FromContext(ctx); ok && principal.Kind == "agent" && principal.Service {
		return false
	}
	if bootstrapPrincipal(ctx) {
		return true
	}
	if auth.IsLocalAdmin(ctx) {
		return true
	}
	if _, authenticated := auth.FromContext(ctx); !authenticated {
		return false
	}
	return workUserMatches(ctx, product.Owner)
}

// workUserMatches compares stored human ownership with the current effective
// person and any account ID attached to that person. New writes still use the
// effective ID returned by principalUser/workUser.
func workUserMatches(ctx context.Context, storedID string) bool {
	if storedID == "" {
		return false
	}
	if _, authenticated := auth.FromContext(ctx); authenticated {
		return auth.PersonIDMatches(ctx, storedID)
	}
	return storedID == "local"
}

// principalUser identifies the human whose work an authenticated agent may take.
// Missing principals are trusted local mode; services and admins are instance-wide.
func principalUser(ctx context.Context) (user string, enforced bool) {
	p, ok := auth.FromContext(ctx)
	if !ok || p.Kind == "service" || p.Kind == "human" && p.Role == "admin" && slices.Contains(p.Permissions, "admin") {
		return "", false
	}
	if p.Kind == "agent" {
		if p.Owner == "" {
			return "", true
		}
		return p.Owner, true
	}
	if p.Kind == "human" {
		return p.ID, true
	}
	return "", false
}
func allowedProduct(p auth.Principal, product string) bool {
	return product != "" && (slices.Contains(p.Products, "*") || slices.Contains(p.Products, product))
}
func bootstrapPrincipal(ctx context.Context) bool {
	p, ok := auth.FromContext(ctx)
	return ok && p.Kind == "service" && p.ID == "service/bootstrap"
}
func productVisibleTo(ctx context.Context, product *domain.Product) bool {
	return product == nil || auth.ProductVisible(ctx, product.Visibility, product.Owner, product.Members)
}
func productByID(st domain.State, id string) *domain.Product {
	for i := range st.Products {
		if st.Products[i].ID == id {
			return &st.Products[i]
		}
	}
	return nil
}
func authorize(ctx context.Context, permission, product string) error {
	p, ok := auth.FromContext(ctx)
	if !ok {
		return nil
	}
	if instanceAdmin(p) {
		return nil
	}
	if permission == "admin" || !slices.Contains(p.Permissions, permission) || (product != "" && !allowedProduct(p, product)) {
		return auth.ErrForbidden
	}
	return nil
}
func stateRows(st domain.State) (map[string][]map[string]any, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	var rows map[string][]map[string]any
	err = json.Unmarshal(b, &rows)
	return rows, err
}
func rowProduct(kind string, row map[string]any) string {
	if kind == "products" {
		id, _ := row["id"].(string)
		return id
	}
	p, _ := row["product_id"].(string)
	return p
}

// Every state collection is projected using its persisted ownership. Global
// provider/registry records are visible only to an explicit instance admin.
func scopedState(ctx context.Context, st domain.State) (domain.State, error) {
	if err := authorize(ctx, "read", ""); err != nil {
		return domain.State{}, err
	}
	p, ok := auth.FromContext(ctx)
	if !ok || bootstrapPrincipal(ctx) && instanceAdmin(p) {
		return st, nil
	}
	return filterScopedStateForContext(ctx, st, p)
}

// filterScopedState shallow-copies each collection before filtering so its
// returned slices never alias Store's cached state. State currently consists
// only of collections. The former JSON decode into map[string][] rejected any
// encoded non-null non-array field; omitted/null fields decoded as zero. Keep
// that behavior for future fields rather than silently exposing them.
func filterScopedState(st domain.State, p auth.Principal) (domain.State, error) {
	return filterScopedStateForContext(auth.WithPrincipal(context.Background(), p), st, p)
}
func filterScopedStateForContext(ctx context.Context, st domain.State, p auth.Principal) (domain.State, error) {
	out := st
	sv := reflect.ValueOf(st)
	ov := reflect.ValueOf(&out).Elem()
	visibleProducts := map[string]bool{}
	for i := range st.Products {
		pr := &st.Products[i]
		if (allowedProduct(p, pr.ID) || instanceAdmin(p)) && productVisibleTo(ctx, pr) {
			visibleProducts[pr.ID] = true
		}
	}
	featureProducts := map[string]string{}
	for _, feature := range st.Features {
		featureProducts[feature.ID] = feature.ProductID
	}
	visibleEdges := map[string]bool{}
	for _, edge := range st.FeatureDependencies {
		visibleEdges[edge.ID] = visibleProducts[featureProducts[edge.FromFeatureID]] && visibleProducts[featureProducts[edge.ToFeatureID]]
	}
	workEventOwners := map[string]string{}
	hiddenIdleEvents := map[string]bool{}
	for _, event := range st.ExecutionEvents {
		if event.Type == "work_available" {
			workEventOwners[event.ID] = event.Owner
		}
		if domain.IsGroupIdleEvent(event.Type) && !groupIdleOwnerVisible(ctx, event.Owner) {
			hiddenIdleEvents[event.ID] = true
		}
	}
	for i := 0; i < sv.NumField(); i++ {
		field := sv.Field(i)
		dst := ov.Field(i)
		if field.Kind() != reflect.Slice {
			meta := sv.Type().Field(i)
			jsonTag := strings.Split(meta.Tag.Get("json"), ",")
			if jsonTag[0] == "-" || (slices.Contains(jsonTag[1:], "omitempty") && field.IsZero()) {
				continue
			}
			b, err := json.Marshal(field.Interface())
			if err != nil {
				return domain.State{}, err
			}
			if string(b) != "null" {
				return domain.State{}, fmt.Errorf("json: cannot unmarshal value into Go struct field State.%s of type []map[string]interface {}", meta.Name)
			}
			continue
		}
		// Two passes: size the result by matching rows only, so a reader of a small
		// Product never holds an array sized for the whole instance journal.
		isProducts := sv.Type().Field(i).Name == "Products"
		isEvents := sv.Type().Field(i).Name == "Events"
		productPath := productFieldPath(field.Type().Elem(), isProducts)
		keep := func(row reflect.Value) bool {
			product, found := productAt(row, productPath)
			// The address: the row itself would be copied for every record.
			switch item := row.Addr().Interface().(type) {
			case *domain.FeatureDependency:
				return visibleEdges[item.ID]
			case *domain.UserOrchestrator:
				return false
			case *domain.ExecutionEvent:
				if hiddenIdleEvents[item.ID] || item.Type == "work_available" && !workUserMatches(ctx, item.Owner) {
					return false
				}
			case *domain.Event:
				// A move opens nothing: old events need the Product they were written in
				// as well as the current Product of the Feature.
				for _, written := range []string{item.ProductID, eventText(*item, "from_product_id")} {
					if written != "" && !visibleProducts[written] {
						return false
					}
				}
				if item.FeatureID != "" || item.Action == "approve_idea_promotion" {
					featureID := item.FeatureID
					if featureID == "" {
						featureID = item.EntityID
					}
					product, found = featureProducts[featureID]
					if !found {
						product, found = item.ProductID, item.ProductID != ""
					}
				}
				if hiddenIdleEvents[item.EntityID] {
					return false
				}
				if item.Action == "propose_dependency" || item.Action == "decide_dependency" {
					return visibleEdges[item.EntityID]
				}
				if owner := workEventOwners[item.EntityID]; owner != "" && !workUserMatches(ctx, owner) {
					return false
				}
			}
			if !found {
				return false
			}
			if product == "" && instanceAdmin(p) {
				return !isEvents || !row.Addr().Interface().(*domain.Event).HasUnscopedProductEvidence()
			}
			return visibleProducts[product]
		}
		matches := 0
		for j := 0; j < field.Len(); j++ {
			if keep(field.Index(j)) {
				matches++
			}
		}
		filtered := reflect.MakeSlice(field.Type(), 0, matches)
		for j := 0; j < field.Len() && filtered.Len() < matches; j++ {
			if row := field.Index(j); keep(row) {
				filtered = reflect.Append(filtered, row)
			}
		}
		dst.Set(filtered)
	}
	hideStaleDecisionEventLinks(&out)
	return out, nil
}

func hideStaleDecisionEventLinks(st *domain.State) {
	decisions := make(map[string]string, len(st.Memories))
	for _, m := range st.Memories {
		if m.Kind == "decision" {
			decisions[m.ID] = m.Replaces
		}
	}
	for i := range st.Events {
		e := &st.Events[i]
		if e.Action != "record_decision" || e.Data.Data == nil {
			continue
		}
		id, _ := e.Data.Data["replaces"].(string)
		if id == "" || decisions[e.EntityID] == id {
			continue
		}
		data := make(map[string]any, len(e.Data.Data))
		for key, value := range e.Data.Data {
			if key != "replaces" {
				data[key] = value
			}
		}
		e.Data.Data = data
	}
}

func eventText(event domain.Event, field string) string {
	text, _ := event.Data.Data[field].(string)
	return text
}

func stateRowProduct(row reflect.Value, products bool) (string, bool) {
	for row.Kind() == reflect.Pointer || row.Kind() == reflect.Interface {
		if row.IsNil() {
			return "", false
		}
		row = row.Elem()
	}
	return productAt(row, productFieldPath(row.Type(), products))
}

// productFieldPath finds the field that holds the Product of a row, or nil: the
// row then has no Product and stays hidden. The path depends on the type only, so
// a nil embedded pointer on the way hides the row too.
func productFieldPath(t reflect.Type, products bool) []int {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	for n := 0; n < t.NumField(); n++ {
		meta := t.Field(n)
		tag := strings.Split(meta.Tag.Get("json"), ",")[0]
		if (products && tag == "id") || (!products && tag == "product_id") {
			if meta.Type.Kind() == reflect.String {
				return []int{n}
			}
			return nil
		}
		if meta.Anonymous {
			if path := productFieldPath(meta.Type, products); path != nil {
				return append([]int{n}, path...)
			}
		}
	}
	return nil
}

func productAt(row reflect.Value, path []int) (string, bool) {
	if path == nil {
		return "", false
	}
	for depth := 0; ; depth++ {
		for row.Kind() == reflect.Pointer {
			if row.IsNil() {
				return "", false
			}
			row = row.Elem()
		}
		if depth == len(path) {
			return row.String(), true
		}
		row = row.Field(path[depth])
	}
}

// This allowlist deliberately fails closed for newly introduced commands.
var memberWriteActions = []string{
	"upsert_agent_skill", "delete_agent_skill", "set_product_agent_roles",
	"create_product", "adopt_product_ownership", "set_product_visibility", "set_product_plugin", "add_product_member", "remove_product_member",
	"claim_execution", "heartbeat_execution", "report_execution", "release_execution", "takeover_execution", "set_desired_state", "create_execution_group", "add_execution_group_member", "remove_execution_group_member", "set_execution_group_harness", "set_product_stalled_timeout", "set_product_idle_policy", "report_turn_end", "report_turn_start", "claim_execution_event_delivery", "ack_execution_event", "resolve_execution_event", "raise_unstaffed_feature_events", "assign_integration", "unassign_integration",
	"queue_intelligence_task", "cancel_intelligence_task",
	"create_integration_branch", "protect_integration_revision", "claim_composition_conflict", "record_conflict_resolution", "verify_conflict_resolution",
	"record_package_artifact", "create_hotfix", "create_test_scenario", "revise_test_scenario", "record_scenario_run",
	"link_repository_history", "unlink_repository_history",
	"refresh_integration_git", "refresh_repository_git", "refresh_environment_runtime", "record_runtime_observation",
	"record_integration_revision", "plan_composition", "select_composition", "create_feature", "update_feature", "move_feature", "create_integration", "update_integration", "start_integration", "transition_integration", "complete_integration", "record_progress", "record_decision", "record_discovery", "add_blocker", "resolve_blocker", "handoff", "create_gate", "add_check", "record_check_result", "record_finding", "resolve_finding",
}
var memberDeployActions = []string{"deploy_integration", "deploy_existing_artifact", "assemble_environment", "reconcile_composition"}

func targetMayReadNonReaders(ctx context.Context, st domain.State, source, target *domain.Product) bool {
	if target.Visibility != "private" {
		return true
	}
	readers := map[string]bool{source.Owner: true}
	for _, member := range source.Members {
		readers[member] = true
	}
	if !readers[target.Owner] {
		return true
	}
	for _, member := range target.Members {
		if !readers[member] {
			return true
		}
	}
	return false
}

func authorizeCommand(ctx context.Context, st domain.State, c domain.Command, fullSnapshot bool) error {
	if slices.Contains(domain.WorkActions, c.Action) {
		return nil
	}
	if c.Action == "move_feature" {
		feature := feature(&st, c.FeatureID)
		if feature == nil || requireProductRead(ctx, &st, feature.ProductID) != nil || authorize(ctx, "write", feature.ProductID) != nil || requireProductRead(ctx, &st, c.ProductID) != nil || authorize(ctx, "write", c.ProductID) != nil {
			return missing("feature", c.FeatureID)
		}
		if source, target := productByID(st, feature.ProductID), productByID(st, c.ProductID); source != nil && target != nil && source.Visibility == "private" && targetMayReadNonReaders(ctx, st, source, target) {
			if p, ok := auth.FromContext(ctx); ok {
				caller := p.ID
				if p.Kind == "agent" && !p.Service {
					caller = p.Owner
				}
				// Showing a private Feature to more people is the owner's decision.
				if caller != source.Owner && (p.Service || !workUserMatches(ctx, source.Owner)) {
					return missing("feature", c.FeatureID)
				}
			}
		}
		var input domain.MoveFeatureRequest
		if err := decode(c.Data, &input); err != nil {
			return err
		}
		plan, err := planMoveFeature(st, c.FeatureID, c.ProductID, input.AttachRepositories)
		if err != nil {
			return err
		}
		if input.AttachRepositories && len(plan.attach) > 0 {
			if err := authorize(ctx, "admin", c.ProductID); err != nil {
				return missing("product", c.ProductID)
			}
		}
		return nil
	}
	p, ok := auth.FromContext(ctx)
	if !ok {
		return nil
	}
	// Resolve the command's product scope before permission checks so an
	// invisible private Product is indistinguishable from a missing one.
	productID := commandProduct(&st, c)
	if pr := productByID(st, productID); pr != nil && !productVisibleTo(ctx, pr) {
		return ErrNotFound
	}
	if c.Action == "create_product" {
		if p.Kind == "agent" && p.Service {
			if visibility, _ := c.Data["visibility"].(string); visibility == "private" {
				return auth.ErrForbidden
			}
		}
		if pr := productByID(st, c.ID); pr != nil && !productVisibleTo(ctx, pr) {
			return ErrNotFound
		}
		if !slices.Contains(p.Products, "*") && !allowedProduct(p, c.ID) {
			return auth.ErrForbidden
		}
	}
	operatorOnly := slices.Contains([]string{"prepare_release_candidate", "promote_release_candidate", "plan_release", "record_release"}, c.Action)
	if bootstrapPrincipal(ctx) && instanceAdmin(p) {
		if operatorOnly {
			return auth.ErrForbidden
		}
		return nil
	}
	if c.Action == "link_repository_history" || c.Action == "unlink_repository_history" {
		if id, _ := c.Data["repository_id"].(string); registeredRepositoryByID(&st, id) != nil && repositoryByID(&st, id) == nil {
			return fmt.Errorf("%w: repository %q is not attached to a Product; use repository_id from list_merge_requests or list_commits", ErrNotFound, id)
		}
	}
	refs, restrictedFields, err := commandAuthorizationInputs(c)
	if err != nil {
		return err
	}
	projected, needed := projectReferences(st, refs)
	if fullSnapshot {
		if err := requireVisibleReferences(ctx, st, projected, needed); err != nil {
			return err
		}
	}
	if p.Kind != "human" && operatorOnly {
		return auth.ErrForbidden
	}
	if instanceAdmin(p) {
		return nil
	}
	if restrictedFields {
		return auth.ErrForbidden
	}
	permission := "admin"
	if slices.Contains(memberWriteActions, c.Action) {
		permission = "write"
	}
	if slices.Contains(memberDeployActions, c.Action) {
		permission = "deploy"
	}
	if err := authorize(ctx, permission, c.ProductID); err != nil {
		return err
	}
	rows, err := stateRows(projected)
	if err != nil {
		return err
	}
	owners := map[string]string{}
	entities := map[string]map[string]any{}
	production := map[string]bool{}
	for kind, group := range rows {
		for _, row := range group {
			key, _ := row["id"].(string)
			if key == "" {
				continue
			}
			owners[key] = rowProduct(kind, row)
			entities[key] = row
			if kind == "environments" {
				purpose, _ := row["kind"].(string)
				production[key] = production[key] || strings.EqualFold(purpose, "PROD") || strings.EqualFold(purpose, "production")
			}
			if kind == "environment_bindings" && row["purpose"] == "PROD" {
				env, _ := row["environment_id"].(string)
				production[env] = true
			}
		}
	}
	// Resolve every persisted reference, including nested arrays/objects. Checking
	// only Command.ProductID permits IDs in data to bypass ownership checks.
	matched := c.Action == "create_product" || c.ProductID != "" && allowedProduct(p, c.ProductID)
	for _, ref := range []string{c.ID, c.FeatureID, c.IntegrationID, c.GateID, c.CheckID, c.ResultID} {
		if owner, exists := owners[ref]; exists && allowedProduct(p, owner) {
			matched = true
		}
	}
	visited := map[string]bool{}
	var inspect func(string) error
	inspect = func(ref string) error {
		if owner, found := owners[ref]; found && !visited[ref] {
			if !allowedProduct(p, owner) || production[ref] {
				return auth.ErrForbidden
			}
			visited[ref] = true
			for _, key := range []string{"environment_id", "composition_id", "candidate_operation_id", "operation_id", "parent_id"} {
				if target, ok := entities[ref][key].(string); ok && target != "" {
					if err := inspect(target); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	for _, ref := range refs {
		if err = inspect(ref); err != nil {
			return err
		}
	}
	if !matched {
		return auth.ErrForbidden
	}
	return nil
}

func (s *Service) authorizeReferences(ctx context.Context, permission string, ids ...string) error {
	p, ok := auth.FromContext(ctx)
	if !ok || bootstrapPrincipal(ctx) {
		return authorize(ctx, permission, "")
	}
	var st domain.State
	var err error
	if reader, ok := s.store.(referenceReader); ok {
		st, err = reader.ReadReferences(ctx, ids)
	} else {
		err = s.view(ctx, func(raw *domain.State) error {
			var needed map[string]bool
			st, needed = projectReferences(*raw, ids)
			return requireVisibleReferences(ctx, *raw, st, needed)
		})
	}
	if errors.Is(err, domain.ErrReadScopeNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := authorize(ctx, permission, ""); err != nil {
		return err
	}
	rows, err := stateRows(st)
	if err != nil {
		return err
	}
	for _, id := range ids {
		found := false
		for kind, group := range rows {
			for _, row := range group {
				if row["id"] == id {
					found = true
					if !instanceAdmin(p) && !allowedProduct(p, rowProduct(kind, row)) {
						return auth.ErrForbidden
					}
				}
			}
		}
		if !found {
			return ErrNotFound
		}
	}
	return nil
}

func requireVisibleReferences(ctx context.Context, raw, projected domain.State, needed map[string]bool) error {
	value := reflect.ValueOf(projected)
	for index, path := range stateIDPaths {
		rows := value.Field(index)
		name := value.Type().Field(index).Name
		for rowIndex := 0; rowIndex < rows.Len(); rowIndex++ {
			row := rows.Index(rowIndex)
			if !needed[row.FieldByIndex(path).String()] {
				continue
			}
			if name == "Events" && row.Interface().(domain.Event).HasUnscopedProductEvidence() {
				return ErrNotFound
			}
			if product, _ := stateRowProduct(row, name == "Products"); product != "" {
				if err := requireProductRead(ctx, &raw, product); err != nil {
					return ErrNotFound
				}
			}
		}
	}
	return nil
}

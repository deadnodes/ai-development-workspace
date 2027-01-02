package application

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func oldScopedState(ctx context.Context, st domain.State) (domain.State, error) {
	if err := authorize(ctx, "read", ""); err != nil {
		return domain.State{}, err
	}
	p, ok := auth.FromContext(ctx)
	if !ok || bootstrapPrincipal(ctx) && instanceAdmin(p) {
		return st, nil
	}
	return oldFilterScopedStateForContext(ctx, st, p)
}

// Former per-row filter and lookup are retained as independent references.
func oldFilterScopedStateForContext(ctx context.Context, st domain.State, p auth.Principal) (domain.State, error) {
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
		keep := func(row reflect.Value) bool {
			product, found := oldStateRowProduct(row, isProducts)
			switch item := row.Interface().(type) {
			case domain.FeatureDependency:
				return visibleEdges[item.ID]
			case domain.UserOrchestrator:
				return false
			case domain.ExecutionEvent:
				if hiddenIdleEvents[item.ID] || item.Type == "work_available" && !workUserMatches(ctx, item.Owner) {
					return false
				}
			case domain.Event:
				// A move opens nothing: old events need the Product they were written in
				// as well as the current Product of the Feature.
				for _, written := range []string{item.ProductID, eventText(item, "from_product_id")} {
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
				return !isEvents || !row.Interface().(domain.Event).HasUnscopedProductEvidence()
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

func oldStateRowProduct(row reflect.Value, products bool) (string, bool) {
	for row.Kind() == reflect.Pointer || row.Kind() == reflect.Interface {
		if row.IsNil() {
			return "", false
		}
		row = row.Elem()
	}
	if row.Kind() != reflect.Struct {
		return "", false
	}
	var find func(reflect.Value) (string, bool)
	find = func(v reflect.Value) (string, bool) {
		for n := 0; n < v.NumField(); n++ {
			f := v.Field(n)
			meta := v.Type().Field(n)
			tag := strings.Split(meta.Tag.Get("json"), ",")[0]
			if (products && tag == "id") || (!products && tag == "product_id") {
				if f.Kind() == reflect.String {
					return f.String(), true
				}
				return "", false
			}
			if meta.Anonymous {
				for f.Kind() == reflect.Pointer {
					if f.IsNil() {
						break
					}
					f = f.Elem()
				}
				if f.Kind() == reflect.Struct {
					if value, ok := find(f); ok {
						return value, true
					}
				}
			}
		}
		return "", false
	}
	return find(row)
}

func setProductTagForTest(v reflect.Value, tag, value string) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		field, meta := v.Field(i), v.Type().Field(i)
		if strings.Split(meta.Tag.Get("json"), ",")[0] == tag && field.Kind() == reflect.String && field.CanSet() {
			field.SetString(value)
		}
		if meta.Anonymous && field.CanSet() && (field.Kind() == reflect.Struct || field.Kind() == reflect.Pointer) {
			setProductTagForTest(field, tag, value)
		}
	}
}

func assertProductLookupParity(t *testing.T, label string, row reflect.Value, products bool) {
	t.Helper()
	oldValue, oldFound := oldStateRowProduct(row, products)
	newValue, newFound := stateRowProduct(row, products)
	pathValue, pathFound := productAt(row, productFieldPath(row.Type(), products))
	if oldValue != newValue || oldFound != newFound || newValue != pathValue || newFound != pathFound {
		t.Fatalf("%s products=%t: old %q,%t new %q,%t path %q,%t", label, products, oldValue, oldFound, newValue, newFound, pathValue, pathFound)
	}
}

func hasEmbeddedPointerForTest(typ reflect.Type) bool {
	if typ.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.Anonymous {
			continue
		}
		if field.Type.Kind() == reflect.Pointer || hasEmbeddedPointerForTest(field.Type) {
			return true
		}
	}
	return false
}

func TestProductPathEveryStateCollection(t *testing.T) {
	typ := reflect.TypeOf(domain.State{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Type.Kind() != reflect.Slice {
			continue
		}
		elem := field.Type.Elem()
		// An embedded pointer with a later tagged fallback would need a value-specific path.
		structType := elem
		for structType.Kind() == reflect.Pointer {
			structType = structType.Elem()
		}
		if hasEmbeddedPointerForTest(structType) {
			t.Fatalf("%s has an embedded pointer", field.Name)
		}
		for _, products := range []bool{false, true} {
			zero := reflect.New(elem).Elem()
			assertProductLookupParity(t, field.Name+" zero", zero, products)
			filled := reflect.New(elem).Elem()
			tag := "product_id"
			if products {
				tag = "id"
			}
			setProductTagForTest(filled, tag, "sample")
			assertProductLookupParity(t, field.Name+" filled", filled, products)
			if elem.Kind() == reflect.Pointer {
				assertProductLookupParity(t, field.Name+" nil", reflect.Zero(elem), products)
			}
		}
	}
}

type ProductPathEmbed struct {
	ProductID string `json:"product_id"`
	ID        string `json:"id"`
}
type productPathEmbedded struct{ ProductPathEmbed }
type productPathPointer struct{ *ProductPathEmbed }
type ProductPathWrongType struct {
	ProductID int    `json:"product_id"`
	Later     string `json:"later"`
}
type productPathMissing struct {
	Name string `json:"name"`
}

func TestProductPathInventedTypes(t *testing.T) {
	values := []any{
		productPathEmbedded{ProductPathEmbed{"p", "product"}},
		productPathPointer{&ProductPathEmbed{"p", "product"}},
		ProductPathWrongType{ProductID: 1, Later: "should-not-win"},
		productPathMissing{Name: "missing"},
		productPathPointer{},
	}
	for _, value := range values {
		for _, products := range []bool{false, true} {
			assertProductLookupParity(t, fmt.Sprintf("%T", value), reflect.ValueOf(value), products)
		}
	}
	wrongEmbeddedType := reflect.StructOf([]reflect.StructField{
		{Name: "ProductPathWrongType", Type: reflect.TypeFor[ProductPathWrongType](), Anonymous: true},
		{Name: "ProductID", Type: reflect.TypeFor[string](), Tag: `json:"product_id"`},
	})
	wrongEmbedded := reflect.New(wrongEmbeddedType).Elem()
	wrongEmbedded.Field(0).FieldByName("ProductID").SetInt(1)
	wrongEmbedded.Field(1).SetString("fallback")
	assertProductLookupParity(t, "wrong embedded field", wrongEmbedded, false)

	ambiguousType := reflect.StructOf([]reflect.StructField{
		{Name: "ProductPathEmbed", Type: reflect.TypeFor[*ProductPathEmbed](), Anonymous: true},
		{Name: "Later", Type: reflect.TypeFor[string](), Tag: `json:"product_id"`},
	})
	ambiguous := reflect.New(ambiguousType).Elem()
	ambiguous.Field(1).SetString("fallback")
	if old, found := oldStateRowProduct(ambiguous, false); !found || old != "fallback" {
		t.Fatalf("old fallback changed: %q,%t", old, found)
	}
	if value, found := stateRowProduct(ambiguous, false); found || value != "" {
		t.Fatalf("ambiguous pointer must hide: %q,%t", value, found)
	}
	pointed := &productPathEmbedded{ProductPathEmbed{"p", "product"}}
	var wrapped any = pointed
	for _, row := range []reflect.Value{reflect.ValueOf(pointed), reflect.ValueOf(&wrapped).Elem(), reflect.Zero(reflect.TypeOf(pointed)), reflect.Zero(reflect.TypeOf(&wrapped).Elem())} {
		for _, products := range []bool{false, true} {
			oldValue, oldFound := oldStateRowProduct(row, products)
			newValue, newFound := stateRowProduct(row, products)
			if oldValue != newValue || oldFound != newFound {
				t.Fatalf("pointer/interface parity: %q,%t != %q,%t", oldValue, oldFound, newValue, newFound)
			}
		}
	}
}

func TestFilterScopedStateSpecialBranchesMatchOldFilter(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}, {Meta: domain.Meta{ID: "private"}, Visibility: "private", Owner: "owner"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "public-feature", ProductID: "p"}}, {Meta: domain.Meta{ID: "moved-feature", ProductID: "private"}}}
	st.FeatureDependencies = []domain.FeatureDependency{
		{Meta: domain.Meta{ID: "visible-edge", ProductID: "p"}, FromFeatureID: "public-feature", ToFeatureID: "public-feature", Status: "accepted"},
		{Meta: domain.Meta{ID: "hidden-edge", ProductID: "p"}, FromFeatureID: "public-feature", ToFeatureID: "moved-feature", Status: "proposed"},
	}
	st.UserOrchestrators = []domain.UserOrchestrator{{Meta: domain.Meta{ID: "registration", ProductID: "p"}}}
	st.ExecutionEvents = []domain.ExecutionEvent{
		{ID: "another-user-work", ProductID: "p", Type: "work_available", Owner: "other"},
		{ID: "owner-work", ProductID: "p", Type: "work_available", Owner: "owner"},
		{ID: "hidden-idle", ProductID: "p", Type: domain.EventGroupIdle, Owner: "other"},
	}
	st.Events = []domain.Event{
		{ID: "moved", ProductID: "p", FeatureID: "moved-feature", Data: domain.Command{Data: map[string]any{"from_product_id": "p"}}},
		{ID: "from-hidden", ProductID: "private", FeatureID: "public-feature", Data: domain.Command{Data: map[string]any{"from_product_id": "private"}}},
		{ID: "work", ProductID: "p", EntityID: "another-user-work"},
		{ID: "idle", ProductID: "p", EntityID: "hidden-idle"},
		{ID: "dependency-visible", ProductID: "p", Action: "propose_dependency", EntityID: "visible-edge"},
		{ID: "dependency-hidden", ProductID: "p", Action: "decide_dependency", EntityID: "hidden-edge"},
		{ID: "promotion", ProductID: "p", Action: "approve_idea_promotion", EntityID: "public-feature"},
		{ID: "unscoped", Action: "create_product", EntityID: "orphan", Data: domain.Command{ProductID: "p"}},
	}
	for caller, ctx := range workQueryContexts() {
		p, ok := auth.FromContext(ctx)
		if !ok {
			continue
		}
		got, gotErr := filterScopedStateForContext(ctx, st, p)
		want, wantErr := oldFilterScopedStateForContext(ctx, st, p)
		if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("%s: error got %v, want %v", caller, gotErr, wantErr)
		}
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("%s: filter mismatch got %s want %s", caller, gotJSON, wantJSON)
		}
	}
}

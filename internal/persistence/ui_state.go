package persistence

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"slices"
)

const uiCollectionLimit = 1000
const uiHistoryLimit = 100

const uiCompactIntegrationSQL = `jsonb_build_object('id',id,'product_id',product_id,'feature_id',feature_id,'title',document->'title','status',document->'status','position',document->'position','kind',coalesce(document->>'kind','')) || CASE WHEN jsonb_array_length(coalesce(nullif(document->'branches','null'::jsonb),'[]'::jsonb))>0 THEN jsonb_build_object('branches',jsonb_build_array(document->'branches'->0)) WHEN jsonb_array_length(coalesce(nullif(document->'pull_requests','null'::jsonb),'[]'::jsonb))>0 THEN jsonb_build_object('pull_requests',jsonb_build_array(document->'pull_requests'->0)) WHEN jsonb_array_length(coalesce(nullif(document->'commits','null'::jsonb),'[]'::jsonb))>0 THEN jsonb_build_object('commits',jsonb_build_array(document->'commits'->0)) WHEN jsonb_array_length(coalesce(nullif(document->'repositories','null'::jsonb),'[]'::jsonb))>0 THEN jsonb_build_object('repositories',jsonb_build_array(document->'repositories'->0)) ELSE '{}'::jsonb END`

var uiOmitted = []string{"plugin_choices", "runtime_observations", "project_knowledge", "local_checkouts", "workspace_documents", "worker_jobs", "worker_attempts", "operation_steps", "memories", "events", "execution_events", "git_observations", "merge_request_observations", "commit_status_observations", "repository_history_syncs", "base_commits", "history_links", "jenkins_build_observations", "argocd_sync_events", "runtime_snapshots", "builds", "deployments", "build_receipts", "feature_dependencies", "user_orchestrators", "product_agent_skills", "integration_executions", "execution_groups", "artifact_signatures", "deployment_receipts", "registry_inventories", "artifact_pins", "native_quarantines", "review_syncs", "delivery_build_runs", "jenkins_jobs"}

func uiProjection(q domain.UIStateRequest) domain.UIProjection {
	return domain.UIProjection{Kind: "bounded_browser", ProductID: q.ProductID, FeatureID: q.FeatureID, CollectionLimit: uiCollectionLimit, HistoryLimit: uiHistoryLimit, Truncated: []string{}, Guidance: "Browser view only. Collections show at most 1000 recent records; the open Feature and its Integrations are loaded separately. Selected feature memories show at most 100 per kind and events show at most 100. Only selected background refresh results are included. Full history remains in operator snapshots/backups and scoped context queries."}
}
func (s *Store) ReadUIState(ctx context.Context, q domain.UIStateRequest) (domain.UIState, error) {
	out := domain.UIState{State: domain.EmptyState()}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	hidden, err := hiddenProducts(ctx, tx)
	if err != nil {
		return out, err
	}
	if q.ProductID != "" {
		visible, err := visibleProductIn(ctx, tx, q.ProductID, hidden)
		if err != nil {
			return out, err
		}
		if !visible || q.RestrictProducts && !slices.Contains(q.AllowedProductIDs, q.ProductID) {
			return out, domain.ErrReadScopeNotFound
		}
	}
	// Resolve deep links before selecting product-owned rows. Unauthorized features cannot select a scope.
	if q.FeatureID != "" {
		var p string
		err = tx.QueryRow(ctx, `SELECT product_id FROM records WHERE kind='features' AND id=$1 AND (NOT $2::boolean OR product_id=ANY($3::text[])) AND product_id <> ALL($4::text[])`, q.FeatureID, q.RestrictProducts, q.AllowedProductIDs, hidden).Scan(&p)
		if err == nil {
			q.ProductID = p
		} else if err != pgx.ErrNoRows {
			return out, err
		} else {
			return out, domain.ErrReadScopeNotFound
		}
	}
	if q.ProductID == "" {
		err = tx.QueryRow(ctx, `SELECT id FROM records WHERE kind='products' AND (NOT $1::boolean OR id=ANY($2::text[])) AND id <> ALL($3::text[]) ORDER BY position,id LIMIT 1`, q.RestrictProducts, q.AllowedProductIDs, hidden).Scan(&q.ProductID)
		if err != nil && err != pgx.ErrNoRows {
			return out, err
		}
	}
	out.Projection = uiProjection(q)
	// Filtering and limits are applied in SQL before documents cross the connection.
	rows, err := tx.Query(ctx, `WITH selected AS (
 SELECT kind,CASE WHEN kind='features' THEN jsonb_build_object('id',id,'product_id',product_id,'title',left(coalesce(document->>'title',''),512),'status',document->>'status','owner',left(coalesce(document->>'owner',''),512),'jira_keys',document->'jira_keys','filled_from',document->'filled_from','reviewed_at',document->'reviewed_at','created_at',document->'created_at','updated_at',document->'updated_at') WHEN kind='integrations' AND feature_id<>$7 THEN `+uiCompactIntegrationSQL+` WHEN kind='products' AND id<>$1 THEN jsonb_build_object('id',id,'name',left(coalesce(document->>'name',''),512),'created_at',document->'created_at','updated_at',document->'updated_at') ELSE document END AS document,position,id,row_number() OVER(PARTITION BY kind ORDER BY (kind='products' AND id=$1) DESC,position DESC,id) AS n FROM records
 WHERE (CASE WHEN kind='products' THEN id ELSE coalesce(product_id,'') END) <> ALL($6::text[]) AND ((kind IN ('products','features') AND (NOT $2::boolean OR (CASE WHEN kind='products' THEN id ELSE product_id END)=ANY($3::text[])))
 OR (kind<>ALL($4::text[]) AND kind NOT IN ('products','features','operations') AND (product_id=$1 OR coalesce(product_id,'')='')))
	) SELECT kind,document,n FROM selected WHERE n<=CASE WHEN kind='prod_promotions' THEN 101 ELSE $5 END ORDER BY kind,position,id`, q.ProductID, q.RestrictProducts, q.AllowedProductIDs, uiOmitted, uiCollectionLimit+1, hidden, q.FeatureID)
	if err != nil {
		return out, err
	}
	groups := map[string][]json.RawMessage{}
	budget := newUIGroupBudget(groups, &out.Projection, 0)
	for rows.Next() {
		var kind string
		var doc []byte
		var n int
		if err = rows.Scan(&kind, &doc, &n); err != nil {
			rows.Close()
			return out, err
		}
		if kind == "features" && uiDocumentID(doc) == q.FeatureID || kind == "integrations" && q.FeatureID != "" && uiDocumentFeatureID(doc) == q.FeatureID {
			continue // The full open records are loaded outside the compact window.
		}
		limit := uiCollectionLimit
		if kind == "prod_promotions" {
			limit = 100
		}
		if n > limit {
			markUITruncated(&out.Projection, kind)
			continue
		}
		budget.add(kind, json.RawMessage(doc))
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	// Materialized latest observations use identity groups, not an arbitrary history window.
	rows, err = tx.Query(ctx, `SELECT document FROM (SELECT DISTINCT ON (coalesce(document->>'environment_id',''),coalesce(document->>'application_id',''),coalesce(document->'runtime'->>'context',''),coalesce(document->'runtime'->>'namespace',''),coalesce(document->'runtime'->>'deployment',''),coalesce(document->'runtime'->>'container',''),coalesce(document->'runtime'->'argocd'->>'namespace',''),coalesce(document->'runtime'->'argocd'->>'application','')) document,position FROM records WHERE kind='runtime_snapshots' AND product_id=$1 ORDER BY coalesce(document->>'environment_id',''),coalesce(document->>'application_id',''),coalesce(document->'runtime'->>'context',''),coalesce(document->'runtime'->>'namespace',''),coalesce(document->'runtime'->>'deployment',''),coalesce(document->'runtime'->>'container',''),coalesce(document->'runtime'->'argocd'->>'namespace',''),coalesce(document->'runtime'->'argocd'->>'application',''),position DESC) latest ORDER BY position LIMIT 1000`, q.ProductID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d []byte
		if err = rows.Scan(&d); err != nil {
			return out, err
		}
		budget.add("runtime_snapshots", json.RawMessage(d))
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	// Argo CD sync history is retention-bounded; the browser gets only the newest events.
	rows, err = tx.Query(ctx, `SELECT document FROM records WHERE kind='argocd_sync_events' AND product_id=$1 ORDER BY document->>'deployed_at' DESC, id DESC LIMIT 200`, q.ProductID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d []byte
		if err = rows.Scan(&d); err != nil {
			return out, err
		}
		groups["argocd_sync_events"] = append(groups["argocd_sync_events"], json.RawMessage(d))
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	ids := []string{}
	rows, err = tx.Query(ctx, `SELECT id FROM records WHERE kind='operations' AND product_id=$1 AND coalesce(document->>'kind','') NOT LIKE 'REFRESH%' ORDER BY position DESC LIMIT 201`, q.ProductID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return out, err
		}
		if len(ids) >= 200 {
			markUITruncated(&out.Projection, "operations")
			break
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	// Separate limits keep Git integrations and runtime environments from evicting one another.
	rows, err = tx.Query(ctx, `SELECT id FROM (SELECT DISTINCT ON (coalesce(document->>'environment_id','')) id,position FROM records WHERE kind='operations' AND product_id=$1 AND document->>'kind'='REFRESH_RUNTIME' ORDER BY coalesce(document->>'environment_id',''),position DESC,id DESC) latest ORDER BY position DESC LIMIT 100`, q.ProductID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return out, err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	if q.FeatureID != "" {
		rows, err = tx.Query(ctx, `SELECT id FROM (SELECT (SELECT o.id FROM records o WHERE o.kind='operations' AND o.product_id=$1 AND o.document->>'kind' IN ('REFRESH_GIT','REFRESH_RUNTIME') AND o.document->>'kind'='REFRESH_GIT' AND coalesce(o.document->>'integration_id','')=coalesce(i.id,'') AND coalesce(o.document->>'environment_id','')='' AND o.document->>'status'='SUCCEEDED' ORDER BY o.position DESC,o.id DESC LIMIT 1) AS id FROM records i WHERE i.kind='integrations' AND i.product_id=$1 AND i.feature_id=$2 ORDER BY i.position DESC,i.id DESC LIMIT 100) latest WHERE id IS NOT NULL`, q.ProductID, q.FeatureID)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return out, err
			}
			ids = append(ids, id)
		}
		if err = rows.Err(); err != nil {
			return out, err
		}
		rows.Close()
	}
	// Consumers expect append order after the newest windows have been chosen.
	rows, err = tx.Query(ctx, `SELECT document FROM records WHERE kind='operations' AND product_id=$2 AND id=ANY($1::text[]) ORDER BY position,id`, ids, q.ProductID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d []byte
		if err = rows.Scan(&d); err != nil {
			return out, err
		}
		budget.add("operations", json.RawMessage(d))
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT jsonb_set(document,'{detail}',to_jsonb(left(coalesce(document->>'detail',''),4096))) FROM records WHERE kind='operation_steps' AND product_id=$1 AND document->>'operation_id'=ANY($2::text[]) ORDER BY position DESC LIMIT 1000`, q.ProductID, ids)
	if err != nil {
		return out, err
	}
	stepBytes := 0
	for rows.Next() {
		var d []byte
		if err = rows.Scan(&d); err != nil {
			return out, err
		}
		stepBytes += len(d)
		if stepBytes > uiByteLimit {
			markUITruncated(&out.Projection, "operation_steps")
			break
		}
		groups["operation_steps"] = append(groups["operation_steps"], json.RawMessage(d))
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	slices.Reverse(groups["operation_steps"])
	if q.FeatureID != "" {
		for _, kind := range []string{"memories", "events"} {
			if kind == "memories" {
				rows, err = tx.Query(ctx, `SELECT `+uiMemorySQL+`,memory_kind,n FROM (SELECT document,position,coalesce(document->>'kind','') AS memory_kind,row_number() OVER(PARTITION BY coalesce(document->>'kind','') ORDER BY position DESC) AS n FROM records WHERE kind='memories' AND product_id=$1 AND feature_id=$2) ranked WHERE n<=101 ORDER BY position DESC`, q.ProductID, q.FeatureID)
				if err != nil {
					return out, err
				}
				docs := []json.RawMessage{}
				for rows.Next() {
					var d []byte
					var memoryKind string
					var n int
					if err = rows.Scan(&d, &memoryKind, &n); err != nil {
						rows.Close()
						return out, err
					}
					if n > uiHistoryLimit {
						markUITruncated(&out.Projection, "memories:"+memoryKind)
						continue
					}
					docs = append(docs, json.RawMessage(d))
				}
				if err = rows.Err(); err != nil {
					rows.Close()
					return out, err
				}
				rows.Close()
				slices.Reverse(docs)
				groups[kind] = docs
				continue
			}
			table := "records"
			owner := "kind='memories' AND product_id=$1"
			args := []any{q.ProductID, q.FeatureID}
			order := "position"
			if kind == "events" {
				table = "events"
				// Events keep the Product they were written in; the Feature may have moved since.
				owner = `EXISTS(SELECT 1 FROM records f WHERE f.kind='features' AND f.id=$2 AND f.product_id=$1) AND NOT EXISTS(SELECT 1 FROM unnest(ARRAY[product_id,document->'data'->'data'->>'from_product_id']) AS written(id) WHERE coalesce(written.id,'') <> '' AND (written.id = ANY($3::text[]) OR $4::boolean AND NOT EXISTS(SELECT 1 FROM records p WHERE p.kind='products' AND p.id=written.id)))`
				args = append(args, hidden, auth.RequiresExistingProduct(ctx))
				order = "sequence"
			}
			column := uiMemorySQL
			if kind == "events" {
				column = "document - 'data'"
			}
			rows, err = tx.Query(ctx, `SELECT `+column+` FROM `+table+` WHERE `+owner+` AND feature_id=$2 ORDER BY `+order+` DESC LIMIT 101`, args...)
			if err != nil {
				return out, err
			}
			docs := []json.RawMessage{}
			for rows.Next() {
				var d []byte
				if err = rows.Scan(&d); err != nil {
					return out, err
				}
				docs = append(docs, json.RawMessage(d))
			}
			if err = rows.Err(); err != nil {
				return out, err
			}
			rows.Close()
			if len(docs) > uiHistoryLimit {
				markUITruncated(&out.Projection, kind)
				docs = docs[:uiHistoryLimit]
			}
			slices.Reverse(docs)
			groups[kind] = docs
		}
	}
	// A selected feature must remain available even outside the navigation window.
	var selectedFeature []byte
	if q.FeatureID != "" {
		err = tx.QueryRow(ctx, `SELECT document FROM records WHERE kind='features' AND id=$1 AND product_id=$2`, q.FeatureID, q.ProductID).Scan(&selectedFeature)
		if err != nil {
			return out, err
		}
	}
	if q.FeatureID != "" {
		rows, err = tx.Query(ctx, `SELECT document FROM records WHERE kind='integrations' AND product_id=$1 AND feature_id=$2 ORDER BY position,id`, q.ProductID, q.FeatureID)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var d []byte
			if err = rows.Scan(&d); err != nil {
				rows.Close()
				return out, err
			}
			budget.add("integrations", json.RawMessage(d))
		}
		if err = rows.Err(); err != nil {
			return out, err
		}
		rows.Close()
	}
	// Argo history is displayed newest first; trim its oldest end first.
	slices.Reverse(groups["argocd_sync_events"])
	budgetUIGroups(groups, &out.Projection, len(selectedFeature))
	slices.Reverse(groups["argocd_sync_events"])
	if selectedFeature != nil {
		groups["features"] = append(groups["features"], json.RawMessage(selectedFeature))
	}
	out.State, err = decodeStoredDocuments(groups)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

const uiMemorySQL = `jsonb_build_object('id',document->'id','product_id',document->'product_id','feature_id',document->'feature_id','integration_id',document->'integration_id','actor',document->'actor','created_at',document->'created_at','updated_at',document->'updated_at','kind',document->'kind','status',document->'status','rejected',document->'rejected','forced_by',document->'forced_by','decided_by',document->'decided_by','replaces',document->'replaces','replaced_by',document->'replaced_by','paths',document->'paths','merge_request',document->'merge_request','commit',document->'commit','deployment',document->'deployment','session',document->'session','title',left(coalesce(document->>'title',''),8192),'body',left(coalesce(document->>'body',''),8192),'reason',left(coalesce(document->>'reason',''),8192),'current',left(coalesce(document->>'current',''),8192),'resolution',left(coalesce(document->>'resolution',''),8192),'completed',coalesce((SELECT jsonb_agg(left(value,512)) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(document->'completed')='array' THEN document->'completed' ELSE '[]'::jsonb END) WITH ORDINALITY AS a(value,n) WHERE n<=20),'[]'::jsonb),'remaining',coalesce((SELECT jsonb_agg(left(value,512)) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(document->'remaining')='array' THEN document->'remaining' ELSE '[]'::jsonb END) WITH ORDINALITY AS a(value,n) WHERE n<=20),'[]'::jsonb),'next',coalesce((SELECT jsonb_agg(left(value,512)) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(document->'next')='array' THEN document->'next' ELSE '[]'::jsonb END) WITH ORDINALITY AS a(value,n) WHERE n<=20),'[]'::jsonb),'warnings',coalesce((SELECT jsonb_agg(left(value,512)) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(document->'warnings')='array' THEN document->'warnings' ELSE '[]'::jsonb END) WITH ORDINALITY AS a(value,n) WHERE n<=20),'[]'::jsonb))`

func markUITruncated(p *domain.UIProjection, kind string) {
	if !slices.Contains(p.Truncated, kind) {
		p.Truncated = append(p.Truncated, kind)
	}
}

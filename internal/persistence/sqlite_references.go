package persistence

import (
	"context"
	"encoding/json"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

const sqliteReferenceClosure = `WITH RECURSIVE refs(id) AS (
 SELECT value FROM json_each($1)
 UNION
 SELECT target.value FROM refs JOIN records r ON r.id=refs.id
 CROSS JOIN json_each(json_array(r.document->>'environment_id',r.document->>'composition_id',r.document->>'candidate_operation_id',r.document->>'operation_id',r.document->>'parent_id')) target
 WHERE target.value IS NOT NULL AND target.value<>''
) `

func (s *SQLiteStore) ReadReferences(ctx context.Context, ids []string) (domain.State, error) {
	tx, err := s.begin(ctx, true)
	if err != nil {
		return domain.State{}, err
	}
	defer tx.Rollback(context.Background())
	hidden, err := sqliteHiddenProducts(ctx, tx)
	if err != nil {
		return domain.State{}, err
	}
	const owner = `(CASE WHEN kind='products' THEN id ELSE coalesce(product_id,'') END)`
	restricted := auth.RequiresExistingProduct(ctx)
	const globalHistory = `(kind IN ('merge_request_observations','base_commits','repository_history_syncs','history_links'))`
	const allowedRecord = `((` + owner + ` = '' AND (NOT ` + globalHistory + ` OR $4)) OR (` + owner + ` <> '' AND ` + owner + ` NOT IN (SELECT value FROM json_each($2)) AND (NOT $3 OR ` + owner + ` IN (SELECT id FROM records WHERE kind='products'))))`
	const allowedEvent = `(NOT EXISTS(SELECT 1 FROM json_each(json_array(product_id,document->'data'->'data'->>'from_product_id')) AS written WHERE coalesce(written.value,'') <> '' AND (written.value IN (SELECT value FROM json_each($2)) OR $3 AND NOT EXISTS(SELECT 1 FROM records p WHERE p.kind='products' AND p.id=written.value))) AND (CASE WHEN EXISTS(SELECT 1 FROM records f WHERE f.kind='features' AND f.id=CASE WHEN coalesce(document->>'feature_id','') <> '' THEN document->>'feature_id' WHEN document->>'action'='approve_idea_promotion' THEN document->>'entity_id' ELSE '' END) THEN EXISTS(SELECT 1 FROM records f WHERE f.kind='features' AND f.id=CASE WHEN coalesce(document->>'feature_id','') <> '' THEN document->>'feature_id' ELSE document->>'entity_id' END AND coalesce(f.product_id,'') NOT IN (SELECT value FROM json_each($2)) AND (NOT $3 OR f.product_id IN (SELECT id FROM records WHERE kind='products'))) ELSE (CASE WHEN coalesce(product_id,'') = '' THEN NOT $3 OR NOT (document->>'action' IN ('create_product','restore_backup_evidence') OR (document->>'action'='restore_backup' AND EXISTS (SELECT 1 FROM json_each(document,'$.data.data') WHERE key IN ('interrupted_operations','quarantined_builds','quarantined_deployments','quarantined_signatures')))) ELSE product_id NOT IN (SELECT value FROM json_each($2)) AND (NOT $3 OR product_id IN (SELECT id FROM records WHERE kind='products')) END) END))`
	rows, err := tx.Query(ctx, sqliteReferenceClosure+`
 SELECT kind,document FROM records WHERE (id IN(SELECT id FROM refs) OR kind='environment_bindings') AND `+allowedRecord+`
 UNION ALL SELECT 'events',document FROM events WHERE id IN(SELECT id FROM refs) AND `+allowedEvent+`
 UNION ALL SELECT '', 'null' WHERE EXISTS (SELECT 1 FROM records WHERE id IN(SELECT id FROM refs) AND NOT `+allowedRecord+`)
		OR EXISTS (SELECT 1 FROM events WHERE id IN(SELECT id FROM refs) AND `+allowedEvent+` IS NOT TRUE)`, ids, hidden, restricted, auth.InstanceAdmin(ctx))
	if err != nil {
		return domain.State{}, err
	}
	groups := map[string][]json.RawMessage{}
	for rows.Next() {
		var kind string
		var raw []byte
		if err = rows.Scan(&kind, &raw); err != nil {
			rows.Close()
			return domain.State{}, err
		}
		if kind == "" {
			rows.Close()
			return domain.State{}, domain.ErrReadScopeNotFound
		}
		groups[kind] = append(groups[kind], json.RawMessage(raw))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return domain.State{}, err
	}
	st, err := decodeStoredDocuments(groups)
	if err != nil {
		return st, err
	}
	return st, tx.Commit(ctx)
}

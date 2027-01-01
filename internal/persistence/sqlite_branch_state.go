package persistence

import (
	"context"
	"database/sql"
	"encoding/json"

	"releasecontrol/internal/domain"
)

func (s *SQLiteStore) ReadFeatureBranchState(ctx context.Context, q domain.FeatureBranchStateRequest) (domain.FeatureBranchState, error) {
	out := domain.FeatureBranchState{Items: []domain.BranchStateItem{}}
	tx, err := s.begin(ctx, true)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	hidden, err := sqliteHiddenProducts(ctx, tx)
	if err != nil {
		return out, err
	}
	var product string
	err = tx.QueryRow(ctx, `SELECT f.product_id FROM records f JOIN records p ON p.kind='products' AND p.id=f.product_id
		WHERE f.kind='features' AND f.id=$1 AND f.product_id NOT IN (SELECT value FROM json_each($2))
		AND (NOT $3 OR f.product_id IN (SELECT value FROM json_each($4)))`, q.FeatureID, hidden, q.RestrictProducts, q.AllowedProductIDs).Scan(&product)
	if err == sql.ErrNoRows {
		return out, domain.ErrReadScopeNotFound
	}
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `WITH ranked AS (
		SELECT o.document,o.position,o.id,row_number() OVER (
			PARTITION BY coalesce(o.document->>'integration_id',''),coalesce(o.document->>'repository_id',''),coalesce(o.document->>'branch','')
			ORDER BY o.position DESC,o.id DESC) AS rn FROM records o
		WHERE o.kind='git_observations' AND o.product_id=$1
		AND coalesce(o.document->>'integration_id','') IN (SELECT i.id FROM records i WHERE i.kind='integrations' AND i.feature_id=$2 AND i.product_id=$1)
	) SELECT json_object(
		'integration_id',document->>'integration_id','repository_id',document->>'repository_id','branch',document->>'branch',
		'head_commit',document->>'head_commit','main_commit',document->>'main_commit','ahead',coalesce(document->>'ahead',0),
		'behind',coalesce(document->>'behind',0),'behind_truncated',json(coalesce(document->'behind_truncated','false')),
		'status',document->>'status','observed_at',document->>'observed_at')
		FROM ranked WHERE rn=1 ORDER BY position,id`, product, q.FeatureID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var document []byte
		if err := rows.Scan(&document); err != nil {
			return out, err
		}
		var item domain.BranchStateItem
		if err := json.Unmarshal(document, &item); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

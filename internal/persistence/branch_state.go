package persistence

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"releasecontrol/internal/domain"
)

func (s *Store) ReadFeatureBranchState(ctx context.Context, q domain.FeatureBranchStateRequest) (domain.FeatureBranchState, error) {
	out := domain.FeatureBranchState{Items: []domain.BranchStateItem{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	hidden, err := hiddenProducts(ctx, tx)
	if err != nil {
		return out, err
	}
	var product string
	err = tx.QueryRow(ctx, `SELECT f.product_id FROM records f JOIN records p ON p.kind='products' AND p.id=f.product_id
		WHERE f.kind='features' AND f.id=$1 AND f.product_id <> ALL($2::text[])
		AND (NOT $3::boolean OR f.product_id=ANY($4::text[]))`, q.FeatureID, hidden, q.RestrictProducts, q.AllowedProductIDs).Scan(&product)
	if err == pgx.ErrNoRows {
		return out, domain.ErrReadScopeNotFound
	}
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `WITH latest AS (
		SELECT DISTINCT ON (coalesce(o.document->>'integration_id',''),coalesce(o.document->>'repository_id',''),coalesce(o.document->>'branch',''))
			o.document,o.position,o.id FROM records o
		WHERE o.kind='git_observations' AND o.product_id=$1
		AND coalesce(o.document->>'integration_id','') IN (SELECT i.id FROM records i WHERE i.kind='integrations' AND i.feature_id=$2 AND i.product_id=$1)
		ORDER BY coalesce(o.document->>'integration_id',''),coalesce(o.document->>'repository_id',''),coalesce(o.document->>'branch',''),o.position DESC,o.id DESC
	) SELECT jsonb_build_object(
		'integration_id',document->>'integration_id','repository_id',document->>'repository_id','branch',document->>'branch',
		'head_commit',document->>'head_commit','main_commit',document->>'main_commit','ahead',document->'ahead',
		'behind',document->'behind','behind_truncated',coalesce(document->'behind_truncated','false'::jsonb),
		'status',document->>'status','observed_at',document->>'observed_at')
		FROM latest ORDER BY position,id`, product, q.FeatureID)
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

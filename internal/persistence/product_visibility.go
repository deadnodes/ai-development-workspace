package persistence

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"releasecontrol/internal/auth"
)

const privateProductDeniedSQL = `%[1]sdocument->>'visibility'='private' AND
	(coalesce(cardinality(%[2]s::text[]),0)=0 OR (coalesce(%[1]sdocument->>'owner','')<>ALL(%[2]s::text[]) AND NOT EXISTS
	(SELECT 1 FROM jsonb_array_elements_text(coalesce(%[1]sdocument->'members','[]'::jsonb)) AS member(id) WHERE member.id=ANY(%[2]s::text[]))))`

func hiddenProducts(ctx context.Context, tx pgx.Tx) ([]string, error) {
	ids := []string{}
	users, restricted := auth.PrivateProductViewerIDs(ctx)
	if !restricted {
		return ids, nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM records WHERE kind='products' AND `+fmt.Sprintf(privateProductDeniedSQL, "", "$1"), users)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows(ids, rows, pgx.RowTo[string])
}

const visibleProductSQL = `EXISTS (SELECT 1 FROM records WHERE kind='products' AND id=$1 AND id <> ALL($2::text[]))`

func visibleProductIn(ctx context.Context, tx pgx.Tx, id string, hidden []string) (bool, error) {
	var visible bool
	err := tx.QueryRow(ctx, `SELECT `+visibleProductSQL, id, hidden).Scan(&visible)
	return visible, err
}

func readProductAccess(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string) (bool, error) {
	users, restricted := auth.PrivateProductViewerIDs(ctx)
	var visible bool
	err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM records WHERE kind='products' AND id=$1
		AND (NOT $2::boolean OR (`+fmt.Sprintf(privateProductDeniedSQL, "", "$3")+`) IS NOT TRUE))`, id, restricted, users).Scan(&visible)
	return visible, err
}

func (s *Store) ReadProductAccess(ctx context.Context, id string) (bool, error) {
	return readProductAccess(ctx, s.pool, id)
}

// CountPrivateProducts counts exact persisted ownership, independently of the
// administrator's own visibility. It is used only for a link preview.
func (s *Store) CountPrivateProducts(ctx context.Context, owner string) (int, error) {
	var count int
	query := `SELECT count(*) FROM records WHERE kind='products' AND document->>'visibility'='private' AND document->>'owner'=$1`
	if strings.HasPrefix(owner, "agent/") {
		query = `SELECT count(*) FROM records WHERE kind='products' AND document->>'visibility'='private' AND EXISTS
			(SELECT 1 FROM jsonb_array_elements_text(coalesce(document->'members','[]'::jsonb)) AS member(id) WHERE member.id=$1)`
	}
	err := s.pool.QueryRow(ctx, query, owner).Scan(&count)
	return count, err
}

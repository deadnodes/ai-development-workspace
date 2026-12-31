package persistence

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/searchwords"
)

const retrievalGuidance = "Search cards only; recorded status is not acceptance evidence. Read decisions first when the question is why. Use graph_neighbors for typed links and get_context_excerpt with this product_id and source ID for bounded text. FTS covers the first32768 text characters; exact substring fallback searches all authored text. Audit, provider payloads and credentials are not indexed."
const retrievalColumns = `id,kind,product_id,feature_id,left(title,128),left(recorded_status,64),char_length(body),(char_length(title)>128)`
const postgresPhraseBranch = `SELECT id FROM retrieval_documents WHERE product_id=$1 AND search_vector @@ phraseto_tsquery('simple',$3)`

func postgresWordBranch(i int, param string) string {
	return fmt.Sprintf(`SELECT id,%d n FROM retrieval_documents WHERE product_id=$1 AND search_vector @@ to_tsquery('simple',%s)`, i, param)
}

func scanRetrievalCard(row interface{ Scan(...any) error }) (domain.ContextCard, error) {
	var c domain.ContextCard
	err := row.Scan(&c.ID, &c.Kind, &c.ProductID, &c.FeatureID, &c.Title, &c.Status, &c.TextChars, &c.Truncated)
	c.IndexedChars = min(c.TextChars, 32768)
	return c, err
}
func validSearchRequest(q domain.ContextSearchRequest) bool {
	return q.ProductID != "" && q.Limit >= 1 && q.Limit <= 20 && strings.TrimSpace(q.Query) != "" && utf8.RuneCountInString(q.Query) <= 256 && utf8.ValidString(q.Query)
}
func validExcerptRequest(q domain.ContextExcerptRequest) bool {
	return q.ProductID != "" && q.ID != "" && q.Offset >= 0 && q.Offset <= 10000000 && q.MaxChars >= 1 && q.MaxChars <= 8000
}
func validGraphRequest(q domain.GraphNeighborsRequest) bool {
	return q.ProductID != "" && q.ID != "" && q.Depth >= 1 && q.Depth <= 2 && q.Limit >= 1 && q.Limit <= 30
}
func (s *Store) SearchContext(ctx context.Context, q domain.ContextSearchRequest) (domain.ContextSearchResult, error) {
	out := domain.ContextSearchResult{Items: []domain.ContextCard{}, Guidance: retrievalGuidance}
	if !validSearchRequest(q) {
		return out, errors.New("invalid bounded search request")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible, err := readProductAccess(ctx, tx, q.ProductID)
	if err != nil {
		return out, err
	}
	if !visible {
		return out, domain.ErrReadScopeNotFound
	}
	words := searchwords.Parse(q.Query)
	args := []any{q.ProductID, q.FeatureID, q.Query, q.Limit + 1}
	branches := make([]string, 0, len(words))
	ranks := make([]string, 0, len(words))
	for i, word := range words {
		args = append(args, searchwords.PostgreSQL(word))
		p := fmt.Sprintf("$%d", len(args))
		ranks = append(ranks, p)
		branch := postgresWordBranch(i, p)
		if word.Digit {
			args = append(args, word.Text)
			v := fmt.Sprintf("$%d", len(args))
			branch = `SELECT h.id,h.n FROM (` + branch + `) h JOIN retrieval_documents d ON d.id=h.id WHERE strpos(lower(d.title),lower(` + v + `))>0 OR strpos(lower(d.body),lower(` + v + `))>0`
		}
		branches = append(branches, branch)
	}
	if len(branches) == 0 {
		branches = []string{`SELECT NULL::text id,0 n WHERE false`}
	}
	wordHits := `SELECT id,count(*) words FROM (` + strings.Join(branches, " UNION ALL ") + `) hits GROUP BY id`
	rank := "0::float8"
	if len(ranks) > 0 {
		rank = `ts_rank_cd(d.search_vector,to_tsquery('simple',` + strings.Join(ranks, ` || ' | ' || `) + `))::float8`
	}
	query := `WITH word_hits AS MATERIALIZED (
 ` + wordHits + `
), phrase_hits AS MATERIALIZED (
 ` + postgresPhraseBranch + `
), base AS MATERIALIZED (
 SELECT d.id,coalesce(w.words,0) words,
 (strpos(lower(d.title),lower($3))>0) in_title,(p.id IS NOT NULL) phrase
 FROM retrieval_documents d LEFT JOIN word_hits w ON w.id=d.id
 LEFT JOIN phrase_hits p ON p.id=d.id
 WHERE d.product_id=$1 AND ($2='' OR d.feature_id=$2 OR d.id=$2)
), scored AS MATERIALIZED (
 SELECT b.*,` + rank + ` rank FROM base b JOIN retrieval_documents d ON d.id=b.id
 WHERE b.words>0 OR b.phrase OR b.in_title OR strpos(lower(d.body),lower($3))>0
), limited AS MATERIALIZED (
 SELECT * FROM scored ORDER BY words DESC,in_title DESC,phrase DESC,rank DESC,id COLLATE "C" LIMIT $4
)
 SELECT d.id,d.kind,d.product_id,d.feature_id,left(d.title,128),left(d.recorded_status,64),char_length(d.body),(char_length(d.title)>128),
 substring(d.body from greatest(1,strpos(lower(d.body),lower($3))-96) for 384),
 (l.words+2*l.in_title::int+2*l.phrase::int+l.rank)::float8
 FROM limited l JOIN retrieval_documents d ON d.id=l.id
 ORDER BY l.words DESC,l.in_title DESC,l.phrase DESC,l.rank DESC,d.id COLLATE "C"`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var c domain.ContextCard
		if err = rows.Scan(&c.ID, &c.Kind, &c.ProductID, &c.FeatureID, &c.Title, &c.Status, &c.TextChars, &c.Truncated, &c.Snippet, &c.Score); err != nil {
			return out, err
		}
		c.IndexedChars = min(c.TextChars, 32768)
		c.Truncated = c.Truncated || c.TextChars > utf8.RuneCountInString(c.Snippet)
		out.Items = append(out.Items, c)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) > q.Limit {
		out.HasMore = true
		out.Items = out.Items[:q.Limit]
	}
	return out, nil
}
func (s *Store) ContextExcerpt(ctx context.Context, q domain.ContextExcerptRequest) (domain.ContextExcerpt, error) {
	var out domain.ContextExcerpt
	if !validExcerptRequest(q) {
		return out, errors.New("invalid bounded excerpt request")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible, err := readProductAccess(ctx, tx, q.ProductID)
	if err != nil {
		return out, err
	}
	if !visible {
		return out, nil
	}
	err = tx.QueryRow(ctx, `SELECT `+retrievalColumns+`,substring(body from $3+1 for $4) FROM retrieval_documents WHERE product_id=$1 AND id=$2`, q.ProductID, q.ID, q.Offset, q.MaxChars).Scan(&out.ID, &out.Kind, &out.ProductID, &out.FeatureID, &out.Title, &out.Status, &out.TextChars, &out.Truncated, &out.Text)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ContextExcerpt{}, nil
	}
	if err != nil {
		return out, err
	}
	finishExcerpt(&out, q)
	return out, nil
}
func finishExcerpt(out *domain.ContextExcerpt, q domain.ContextExcerptRequest) {
	out.IndexedChars = min(out.TextChars, 32768)
	out.Offset = q.Offset
	next := q.Offset + utf8.RuneCountInString(out.Text)
	if next < out.TextChars {
		out.NextOffset = &next
	}
	out.Truncated = out.Truncated || q.Offset > 0 || next < out.TextChars
}
func (s *Store) GraphNeighbors(ctx context.Context, q domain.GraphNeighborsRequest) (domain.GraphNeighborsResult, error) {
	out := domain.GraphNeighborsResult{Nodes: []domain.ContextCard{}, Edges: []domain.ContextEdge{}, Guidance: retrievalGuidance}
	if !validGraphRequest(q) {
		return out, errors.New("invalid bounded graph request")
	}
	// Each hop reads at most the remaining node budget plus one. Only edges with
	// both endpoints owned by the requested product are eligible.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible, err := readProductAccess(ctx, tx, q.ProductID)
	if err != nil {
		return out, err
	}
	if !visible {
		return domain.GraphNeighborsResult{}, nil
	}
	out.Seed, err = scanRetrievalCard(tx.QueryRow(ctx, `SELECT `+retrievalColumns+` FROM retrieval_documents WHERE product_id=$1 AND id=$2`, q.ProductID, q.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.GraphNeighborsResult{}, nil
	}
	if err != nil {
		return out, err
	}
	visited := map[string]bool{q.ID: true}
	frontier := []string{q.ID}
	seenEdges := map[domain.ContextEdge]bool{}
	for depth := 0; depth < q.Depth && len(frontier) > 0; depth++ {
		remaining := q.Limit - len(out.Nodes)
		rows, e := tx.Query(ctx, `WITH candidates AS (
   SELECT e.source_id,e.target_id,e.relation,CASE WHEN e.source_id=ANY($2::text[]) THEN e.target_id ELSE e.source_id END AS neighbor
   FROM retrieval_edges e JOIN retrieval_documents a ON a.id=e.source_id AND a.product_id=$1
   JOIN retrieval_documents b ON b.id=e.target_id AND b.product_id=$1
   WHERE (e.source_id=ANY($2::text[]) OR e.target_id=ANY($2::text[]))
  ), chosen AS (SELECT neighbor FROM candidates WHERE NOT(neighbor=ANY($3::text[])) GROUP BY neighbor ORDER BY neighbor COLLATE "C" LIMIT $4)
  SELECT d.id,d.kind,d.product_id,d.feature_id,left(d.title,128),d.recorded_status,char_length(d.body),char_length(d.title)>128,
  c.source_id,c.target_id,c.relation
  FROM chosen n JOIN retrieval_documents d ON d.id=n.neighbor
  JOIN LATERAL (SELECT source_id,target_id,relation FROM candidates c WHERE c.neighbor=n.neighbor ORDER BY source_id,target_id,relation LIMIT 1) c ON true
  ORDER BY d.id COLLATE "C"`, q.ProductID, frontier, mapKeys(visited), remaining+1)
		if e != nil {
			return out, e
		}
		next := []string{}
		for rows.Next() {
			var c domain.ContextCard
			var edge domain.ContextEdge
			if e = rows.Scan(&c.ID, &c.Kind, &c.ProductID, &c.FeatureID, &c.Title, &c.Status, &c.TextChars, &c.Truncated, &edge.Source, &edge.Target, &edge.Relation); e != nil {
				rows.Close()
				return out, e
			}
			if len(out.Nodes) >= q.Limit {
				out.Truncated = true
				continue
			}
			c.IndexedChars = min(c.TextChars, 32768)
			visited[c.ID] = true
			next = append(next, c.ID)
			out.Nodes = append(out.Nodes, c)
			if !seenEdges[edge] {
				seenEdges[edge] = true
				out.Edges = append(out.Edges, edge)
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}
		frontier = next
	}
	if err = tx.Commit(ctx); err != nil {
		return out, err
	}
	return out, nil
}
func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

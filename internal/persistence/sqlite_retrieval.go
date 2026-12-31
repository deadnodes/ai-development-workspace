package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/searchwords"
	"strings"
	"unicode/utf8"
)

const sqliteRetrievalColumns = `id,kind,product_id,feature_id,substr(title,1,128),substr(recorded_status,1,64),length(body),(length(title)>128)`

func (s *SQLiteStore) SearchContext(ctx context.Context, q domain.ContextSearchRequest) (domain.ContextSearchResult, error) {
	out := domain.ContextSearchResult{Items: []domain.ContextCard{}, Guidance: retrievalGuidance}
	if !validSearchRequest(q) {
		return out, errors.New("invalid bounded search request")
	}
	tx, err := s.begin(ctx, true)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible, err := sqliteProductAccess(ctx, tx, q.ProductID)
	if err != nil {
		return out, err
	}
	if !visible {
		return out, domain.ErrReadScopeNotFound
	}
	words := searchwords.Parse(q.Query)
	args := []any{q.ProductID, q.FeatureID, q.Query, q.Limit + 1}
	branches := make([]string, 0, len(words))
	for i, word := range words {
		args = append(args, searchwords.FTS5(word))
		p := fmt.Sprintf("$%d", len(args))
		branch := fmt.Sprintf("SELECT rowid,%d n FROM retrieval_search WHERE retrieval_search MATCH %s", i, p)
		if word.Digit {
			args = append(args, strings.ToLower(word.Text))
			v := fmt.Sprintf("$%d", len(args))
			branch = `SELECT h.rowid,h.n FROM (` + branch + `) h JOIN retrieval_documents d ON d.rowid=h.rowid WHERE instr(rcp_lower(d.title),` + v + `)>0 OR instr(rcp_lower(d.body),` + v + `)>0`
		}
		branches = append(branches, branch)
	}
	if len(branches) == 0 {
		branches = []string{`SELECT NULL rowid,0 n WHERE 0`}
	}
	wordHits := `SELECT rowid,count(*) words FROM (` + strings.Join(branches, " UNION ALL ") + `) GROUP BY rowid`
	phrase := `SELECT NULL rowid WHERE 0`
	if strings.IndexFunc(q.Query, func(r rune) bool {
		return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r > 127
	}) >= 0 {
		args = append(args, `"`+strings.ReplaceAll(q.Query, `"`, `""`)+`"`)
		phrase = fmt.Sprintf(`SELECT rowid FROM retrieval_search WHERE retrieval_search MATCH $%d`, len(args))
	}
	query := `WITH word_hits AS MATERIALIZED (
 ` + wordHits + `
), phrase_hits AS MATERIALIZED (` + phrase + `), base AS MATERIALIZED (
 SELECT d.rowid,d.id,coalesce(w.words,0) words,
 (instr(rcp_lower(d.title),rcp_lower($3))>0) in_title,(p.rowid IS NOT NULL) phrase
 FROM retrieval_documents d LEFT JOIN word_hits w ON w.rowid=d.rowid
 LEFT JOIN phrase_hits p ON p.rowid=d.rowid
 WHERE d.product_id=$1 AND ($2='' OR d.feature_id=$2 OR d.id=$2)
), scored AS MATERIALIZED (
 SELECT b.* FROM base b JOIN retrieval_documents d ON d.rowid=b.rowid
 WHERE b.words>0 OR b.phrase OR b.in_title OR instr(rcp_lower(d.body),rcp_lower($3))>0
), limited AS MATERIALIZED (
 SELECT * FROM scored ORDER BY words DESC,in_title DESC,phrase DESC,id COLLATE BINARY LIMIT $4
)
 SELECT d.id,d.kind,d.product_id,d.feature_id,substr(d.title,1,128),substr(d.recorded_status,1,64),length(d.body),(length(d.title)>128),
 substr(d.body,max(1,instr(rcp_lower(d.body),rcp_lower($3))-96),384),
 (l.words+2*l.in_title+2*l.phrase) score
 FROM limited l JOIN retrieval_documents d ON d.rowid=l.rowid
 ORDER BY l.words DESC,l.in_title DESC,l.phrase DESC,d.id COLLATE BINARY`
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
func (s *SQLiteStore) ContextExcerpt(ctx context.Context, q domain.ContextExcerptRequest) (domain.ContextExcerpt, error) {
	var out domain.ContextExcerpt
	if !validExcerptRequest(q) {
		return out, errors.New("invalid bounded excerpt request")
	}
	tx, err := s.begin(ctx, true)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible, err := sqliteProductAccess(ctx, tx, q.ProductID)
	if err != nil {
		return out, err
	}
	if !visible {
		return out, nil
	}
	err = tx.QueryRow(ctx, `SELECT `+sqliteRetrievalColumns+`,substr(body,$3+1,$4) FROM retrieval_documents WHERE product_id=$1 AND id=$2`, q.ProductID, q.ID, q.Offset, q.MaxChars).Scan(&out.ID, &out.Kind, &out.ProductID, &out.FeatureID, &out.Title, &out.Status, &out.TextChars, &out.Truncated, &out.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ContextExcerpt{}, nil
	}
	if err != nil {
		return out, err
	}
	finishExcerpt(&out, q)
	return out, nil
}
func (s *SQLiteStore) GraphNeighbors(ctx context.Context, q domain.GraphNeighborsRequest) (domain.GraphNeighborsResult, error) {
	out := domain.GraphNeighborsResult{Nodes: []domain.ContextCard{}, Edges: []domain.ContextEdge{}, Guidance: retrievalGuidance}
	if !validGraphRequest(q) {
		return out, errors.New("invalid bounded graph request")
	}
	// Each hop reads at most the remaining node budget plus one. Only edges with
	// both endpoints owned by the requested product are eligible.
	tx, err := s.begin(ctx, true)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	visible, err := sqliteProductAccess(ctx, tx, q.ProductID)
	if err != nil {
		return out, err
	}
	if !visible {
		return domain.GraphNeighborsResult{}, nil
	}
	out.Seed, err = scanRetrievalCard(tx.QueryRow(ctx, `SELECT `+sqliteRetrievalColumns+` FROM retrieval_documents WHERE product_id=$1 AND id=$2`, q.ProductID, q.ID))
	if errors.Is(err, sql.ErrNoRows) {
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
   SELECT e.source_id,e.target_id,e.relation,CASE WHEN e.source_id IN (SELECT value FROM json_each($2)) THEN e.target_id ELSE e.source_id END AS neighbor
   FROM retrieval_edges e JOIN retrieval_documents a ON a.id=e.source_id AND a.product_id=$1
   JOIN retrieval_documents b ON b.id=e.target_id AND b.product_id=$1
   WHERE (e.source_id IN (SELECT value FROM json_each($2)) OR e.target_id IN (SELECT value FROM json_each($2)))
  ), chosen AS (SELECT neighbor FROM candidates WHERE NOT(neighbor IN (SELECT value FROM json_each($3))) GROUP BY neighbor ORDER BY neighbor COLLATE BINARY LIMIT $4)
  SELECT d.id,d.kind,d.product_id,d.feature_id,substr(d.title,1,128),d.recorded_status,length(d.body),length(d.title)>128,
  c.source_id,c.target_id,c.relation
  FROM chosen n JOIN retrieval_documents d ON d.id=n.neighbor
  JOIN (SELECT *,row_number() OVER(PARTITION BY neighbor ORDER BY source_id,target_id,relation) AS rn FROM candidates) c ON c.neighbor=n.neighbor AND c.rn=1
  ORDER BY d.id COLLATE BINARY`, q.ProductID, frontier, mapKeys(visited), remaining+1)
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

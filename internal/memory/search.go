package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/stubbedev/harness/internal/fuzzyrank"
	"github.com/stubbedev/harness/internal/memory/memdb"
)

const (
	// searchLimit caps how many memories a search returns.
	searchLimit = 8
	// ftsCandidates is how many FTS5 hits feed the fusion stage; the
	// deeper the candidate list, the more the embeddings can rerank.
	ftsCandidates = 25
	// semWeight scales the embedding cosine added to the lexical
	// score, which is normalized to (0, 1]. At parity a top lexical
	// hit with a weak cosine still wins; a strong paraphrase can
	// outrank a weak lexical one.
	semWeight = 1.0
	// minFillCosine is the cosine below which an embedding-only match
	// is considered noise and dropped.
	minFillCosine = 0.35
)

// search returns the most relevant memories for the query. Lexical
// matching runs in FTS5 (BM25 over stemmed tokens, title weighted
// above content), a hashed-subword embedding reranks and fills in
// paraphrases, and fzf's subsequence matcher is the last-resort net
// for typos no other layer catches. Results are relevance-ordered and
// carry a content snippet; each returned memory is marked used.
func (s *service) Search(ctx context.Context, query string) ([]Item, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("search query is required")
	}
	items, vectors, err := s.listForSearch(ctx)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}

	byKey := make(map[itemKey]Item, len(items))
	for _, item := range items {
		byKey[keyFor(item)] = item
	}

	candidates, err := s.searchFTSLadder(ctx, query)
	if err != nil {
		return nil, err
	}

	type result struct {
		item  Item
		score float64
	}
	results := make(map[itemKey]result, len(candidates))
	qvec := s.embedFn(query)
	for rank, hit := range candidates {
		item, ok := byKey[hit.key]
		if !ok {
			continue
		}
		item.Snippet = hit.snippet
		byKey[hit.key] = item
		lexical := float64(len(candidates)-rank) / float64(len(candidates))
		results[hit.key] = result{item: item, score: lexical + semWeight*cosine(qvec, vectors[hit.key])}
	}
	// Embedding fill: memories the lexical layer never saw but the
	// semantics clearly match. This is the paraphrase and typo path.
	if len(results) == 0 || len(results) < searchLimit {
		filler := make([]itemKey, 0, len(items))
		for _, item := range items {
			key := keyFor(item)
			if _, seen := results[key]; seen {
				continue
			}
			if cosine(qvec, vectors[key]) >= minFillCosine {
				filler = append(filler, key)
			}
		}
		slices.SortFunc(filler, func(a, b itemKey) int {
			return cmp.Compare(cosine(qvec, vectors[b]), cosine(qvec, vectors[a]))
		})
		for _, key := range filler {
			if len(results) >= searchLimit {
				break
			}
			results[key] = result{item: byKey[key], score: semWeight * cosine(qvec, vectors[key])}
		}
	}

	// Contents are fetched lazily: every row carries its embedding, but
	// only the memories a query actually returns need the (large) content
	// column. The fuzzy fallback matches against content, so it loads it
	// for the whole corpus; otherwise it is loaded for the hits alone.
	var contents map[itemKey]string
	if len(results) == 0 {
		if contents, err = s.loadContents(ctx, keysOf(items)); err != nil {
			return nil, err
		}
		for i := range items {
			items[i].Content = contents[keyFor(items[i])]
		}
		for _, item := range items {
			res, ok := fuzzyrank.Match(query, fuzzyrank.Fields{Primary: item.Title, Rest: item.Content})
			if !ok {
				continue
			}
			results[keyFor(item)] = result{item: item, score: float64(res.Score)}
		}
	}

	ordered := make([]result, 0, len(results))
	for _, r := range results {
		ordered = append(ordered, r)
	}
	slices.SortFunc(ordered, func(a, b result) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := cmp.Compare(a.item.ID, b.item.ID); c != 0 {
			return c
		}
		return cmp.Compare(a.item.Scope, b.item.Scope)
	})
	if len(ordered) > searchLimit {
		ordered = ordered[:searchLimit]
	}

	if len(ordered) > 0 && contents == nil {
		keys := make([]itemKey, len(ordered))
		for i, r := range ordered {
			keys[i] = keyFor(r.item)
		}
		if contents, err = s.loadContents(ctx, keys); err != nil {
			return nil, err
		}
	}

	items = make([]Item, 0, len(ordered))
	now := time.Now().Unix()
	for _, r := range ordered {
		r.item.Content = contents[keyFor(r.item)]
		r.item.UseCount++
		r.item.LastUsedAt = now
		items = append(items, r.item)
		s.touch(ctx, r.item.Scope, r.item.ID)
	}
	return items, nil
}

// itemKey identifies a memory among those a workspace sees: one id can
// name a global memory and one of the repository.
type itemKey struct {
	scope Scope
	id    string
}

func keyFor(item Item) itemKey { return itemKey{scope: item.Scope, id: item.ID} }

// listVisibleForSearch is [memdb.ListVisibleMemories] without the content
// column: search ranks on title and embedding, keeps the content of every
// visible memory out of the scan, and fetches it only for the hits it
// returns (see [service.loadContents]). Rows are ordered as the list query
// orders them so the two agree.
const listVisibleForSearch = `SELECT scope, repo_key, id, category, title, pinned, use_count, last_used_at, created_at, updated_at, embedding
FROM memories
WHERE scope = 'global' OR (scope = 'repo' AND repo_key = ?1)
ORDER BY scope = 'repo', pinned DESC, updated_at DESC, id ASC`

// listForSearch loads every visible memory without its content, with its
// embedding decoded (and recomputed only for a row that somehow lacks
// one; the save and import paths both store it). Returned vectors are
// always unit vectors (zero vectors for empty text).
func (s *service) listForSearch(ctx context.Context) ([]Item, map[itemKey][]float32, error) {
	rows, err := s.store.reader.QueryContext(ctx, listVisibleForSearch, s.repoKey)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items []Item
	vectors := make(map[itemKey][]float32)
	for rows.Next() {
		var row memdb.Memory
		if err := rows.Scan(
			&row.Scope,
			&row.RepoKey,
			&row.ID,
			&row.Category,
			&row.Title,
			&row.Pinned,
			&row.UseCount,
			&row.LastUsedAt,
			&row.CreatedAt,
			&row.UpdatedAt,
			&row.Embedding,
		); err != nil {
			return nil, nil, err
		}
		vec := decodeEmbedding(row.Embedding)
		if vec == nil {
			vec = s.embedFn(row.Title + "\n" + row.Content)
		}
		item := fromDB(row)
		items = append(items, item)
		vectors[keyFor(item)] = vec
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return items, vectors, nil
}

// keysOf collects the keys of items for a content fetch.
func keysOf(items []Item) []itemKey {
	keys := make([]itemKey, len(items))
	for i, item := range items {
		keys[i] = keyFor(item)
	}
	return keys
}

// loadContents fetches the content column for the given memories, the
// payload the rank stage leaves out and a result only needs once it is
// returned. Missing keys are simply absent from the map.
func (s *service) loadContents(ctx context.Context, keys []itemKey) (map[itemKey]string, error) {
	contents := make(map[itemKey]string, len(keys))
	if len(keys) == 0 {
		return contents, nil
	}
	var global, repo []string
	for _, key := range keys {
		if key.scope == ScopeGlobal {
			global = append(global, key.id)
		} else {
			repo = append(repo, key.id)
		}
	}
	if err := s.loadContentsIn(ctx, ScopeGlobal, global, contents); err != nil {
		return nil, err
	}
	if err := s.loadContentsIn(ctx, ScopeRepo, repo, contents); err != nil {
		return nil, err
	}
	return contents, nil
}

// loadContentsIn reads the content of one scope's ids into contents.
func (s *service) loadContentsIn(ctx context.Context, scope Scope, ids []string, contents map[itemKey]string) error {
	if len(ids) == 0 {
		return nil
	}
	q := "SELECT id, content FROM memories WHERE scope = ? AND repo_key = ? AND id IN (" + placeholders(len(ids)) + ")"
	args := make([]any, 0, len(ids)+2)
	args = append(args, string(scope), s.keyOf(scope))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.store.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("loading memory content: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, content string
		if err := rows.Scan(&id, &content); err != nil {
			return err
		}
		contents[itemKey{scope: scope, id: id}] = content
	}
	return rows.Err()
}

// placeholders renders n SQL bind placeholders.
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// ftsHit is one FTS5 candidate before fusion.
type ftsHit struct {
	key     itemKey
	snippet string
}

// ftsMode is one rung of the full-text search ladder.
type ftsMode struct {
	prefix bool
	op     string
}

// searchFTSLadder runs the FTS5 ladder from precise to loose, stopping
// at the first rung that returns candidates: exact terms ANDed, exact
// terms ORed (bm25 ranks matches with more rare terms first), then the
// same two with term prefixes. The OR rungs keep one stopword miss or
// one typo from emptying the result set.
func (s *service) searchFTSLadder(ctx context.Context, query string) ([]ftsHit, error) {
	for _, mode := range []ftsMode{{op: ""}, {op: " OR "}, {prefix: true, op: ""}, {prefix: true, op: " OR "}} {
		hits, err := s.searchFTS(ctx, ftsMatch(query, mode))
		if err != nil {
			return nil, err
		}
		if len(hits) > 0 {
			return hits, nil
		}
	}
	return nil, nil
}

// searchFTS runs one FTS5 MATCH query and returns its candidates in
// bm25 order. The query is hand-written rather than sqlc-managed
// because sqlc cannot parse the FTS5 virtual table's MATCH syntax,
// implicit rank column, or snippet() helper.
func (s *service) searchFTS(ctx context.Context, match string) ([]ftsHit, error) {
	match = strings.TrimSpace(match)
	if match == "" {
		return nil, nil
	}
	const q = `SELECT m.scope, m.id,
       snippet(memories_fts, 1, '', '', ' ... ', 12) AS snippet
FROM memories m
JOIN memories_fts ON memories_fts.rowid = m.rowid
WHERE memories_fts MATCH ?
  AND (m.scope = 'global' OR (m.scope = 'repo' AND m.repo_key = ?))
ORDER BY bm25(memories_fts, 3.0, 1.0), m.id, m.scope
LIMIT ?`
	rows, err := s.store.reader.QueryContext(ctx, q, match, s.repoKey, ftsCandidates)
	if err != nil {
		return nil, fmt.Errorf("searching memories: %w", err)
	}
	defer rows.Close()
	hits := make([]ftsHit, 0, ftsCandidates)
	for rows.Next() {
		var hit ftsHit
		if err := rows.Scan(&hit.key.scope, &hit.key.id, &hit.snippet); err != nil {
			return nil, err
		}
		hit.snippet = strings.TrimSpace(hit.snippet)
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// ftsMatch renders the query as an FTS5 MATCH expression: each
// whitespace-separated term becomes a quoted token joined by the
// mode's operator (empty means FTS5's implicit AND). FTS5 syntax
// characters are stripped so model input cannot change the query's
// structure. With prefix set, every term gains a trailing * so "diag"
// matches "diagnostics".
func ftsMatch(query string, mode ftsMode) string {
	quoted := make([]string, 0, strings.Count(query, " ")+1)
	for term := range strings.FieldsSeq(query) {
		term = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, term)
		if term == "" {
			continue
		}
		if mode.prefix {
			term += "*"
		}
		quoted = append(quoted, `"`+term+`"`)
	}
	return strings.Join(quoted, mode.op)
}

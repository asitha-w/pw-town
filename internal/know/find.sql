-- find: one query, up to four ranked lists fused by reciprocal rank, sum(1 / (60 + rank)).
-- $1 words, $2 query vector as text ('[0.1,...]', null: words only), $3 type ('!x': any but x), $4 stage, $5 priority
-- ('' or 0: any), $6 limit, $7 seconds: only nodes active within them (0: any). A node's last
-- activity is its newest entry, or its last change when it has none. $8: also nodes folded into a digest.
WITH q AS (
  -- any word may match (| instead of &): ranking, not the query, rewards matching more of them; plain
  -- words, so no -word negation, which ORed would match every node without the word;
  -- 'simple' for titles and aliases as stored, 'english' for state and entries
  SELECT replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery AS en,
         replace(plainto_tsquery('simple', $1)::text, ' & ', ' | ')::tsquery AS si),
act AS (
  SELECT n.id, coalesce((SELECT max(e.at) FROM knowledge.entries e WHERE e.node_id = n.id), n.updated_at) AS last
  FROM knowledge.nodes n),
cand AS (
  SELECT n.id FROM knowledge.nodes n JOIN act USING (id)
  WHERE ($3 = '' OR type = $3 OR (left($3, 1) = '!' AND type <> substr($3, 2))) AND ($4 = '' OR fields->>'stage' = $4)
    AND ($5 = 0 OR fields->>'priority' = $5::text)
    AND ($7 = 0 OR act.last >= now() - make_interval(secs => $7))
    AND ($8 OR fields->>'folded_into' IS NULL)),
words AS (
  -- a node's own words (title and aliases weigh A, state B), or its best entry at half weight
  SELECT id, rank() OVER (ORDER BY max(score) DESC) AS r, max(score) AS w FROM (
    SELECT n.id, ts_rank(n.tsv, q.en || q.si) AS score
      FROM knowledge.nodes n JOIN cand USING (id), q WHERE n.tsv @@ (q.en || q.si)
    UNION ALL
    SELECT e.node_id, ts_rank(e.tsv, q.en) / 2
      FROM knowledge.entries e JOIN cand c ON c.id = e.node_id, q WHERE e.tsv @@ q.en) s
  GROUP BY id),
fuzzy AS (
  -- a misspelt word still finds the title, alias or slug that holds it
  SELECT id, rank() OVER (ORDER BY sim DESC) AS r, 0 AS w FROM (
    SELECT n.id, greatest(word_similarity($1, n.title), word_similarity($1, coalesce(n.fields->>'aliases', '')),
                          word_similarity($1, split_part(n.id, '/', 2))) AS sim
      FROM knowledge.nodes n JOIN cand USING (id)) s
  WHERE sim >= 0.4),
near AS (
  SELECT id, rank() OVER (ORDER BY d) AS r, 0 AS w FROM (
    SELECT n.id, n.embedding <=> $2::vector AS d
      FROM knowledge.nodes n JOIN cand USING (id)
      WHERE $2::text IS NOT NULL AND n.embedding IS NOT NULL
      ORDER BY d LIMIT 50) s),
fused AS (
  -- equal scores share a rank; a tie in the fusion goes to the better words score
  SELECT id, sum(1.0 / (60 + r)) AS score, max(w) AS w FROM (
    SELECT * FROM words UNION ALL SELECT * FROM fuzzy UNION ALL SELECT * FROM near) l
  GROUP BY id)
SELECT n.id, n.type, n.title, coalesce(n.state, ''), coalesce(n.fields->>'stage', ''), f.score::float8, act.last
FROM fused f JOIN knowledge.nodes n USING (id) JOIN act USING (id)
ORDER BY f.score DESC, f.w DESC, n.id
LIMIT $6

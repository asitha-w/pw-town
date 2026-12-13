-- find: one query, two ranked lists fused by reciprocal rank, sum(1 / (60 + rank)).
-- $1 words, $2 type ('!x': any but x), $3 stage, $4 priority ('' or 0: any), $5 limit, $6 seconds:
-- only nodes active within them (0: any). A node's last activity is its newest entry, or its last
-- change when it has none. $7: also nodes folded into a digest.
WITH w AS (
  -- the words as typed (kube-dev2, 41), without those 'english' drops (the, is, of): a common word
  -- alone would rank any title, in the words list and the fuzzy one alike
  SELECT array_agg(l) AS ws FROM unnest(tsvector_to_array(to_tsvector('simple', $1))) l WHERE to_tsvector('english', l) <> ''),
q AS (
  -- any word may match (| instead of &): ranking, not the query, rewards matching more of them; plain
  -- words, so no -word negation, which ORed would match every node without the word;
  -- 'simple' for titles and aliases as stored, 'english' for state and entries
  SELECT replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery AS en,
         coalesce((SELECT string_agg(quote_literal(l), ' | ') FROM unnest(ws) l), '')::tsquery AS si,
         coalesce(array_to_string(ws, ' '), '') AS words FROM w),
act AS (
  SELECT n.id, coalesce((SELECT max(e.at) FROM knowledge.entries e WHERE e.node_id = n.id), n.updated_at) AS last
  FROM knowledge.nodes n),
cand AS (
  SELECT n.id FROM knowledge.nodes n JOIN act USING (id)
  WHERE ($2 = '' OR type = $2 OR (left($2, 1) = '!' AND type <> substr($2, 2))) AND ($3 = '' OR fields->>'stage' = $3)
    AND ($4 = 0 OR fields->>'priority' = $4::text)
    AND ($6 = 0 OR act.last >= now() - make_interval(secs => $6))
    AND ($7 OR fields->>'folded_into' IS NULL)),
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
    SELECT n.id, greatest(word_similarity(q.words, n.title), word_similarity(q.words, coalesce(n.fields->>'aliases', '')),
                          word_similarity(q.words, split_part(n.id, '/', 2))) AS sim
      FROM knowledge.nodes n JOIN cand USING (id), q) s
  WHERE sim >= 0.4),
fused AS (
  -- equal scores share a rank; a tie in the fusion goes to the better words score
  SELECT id, sum(1.0 / (60 + r)) AS score, max(w) AS w FROM (
    SELECT * FROM words UNION ALL SELECT * FROM fuzzy) l
  GROUP BY id)
SELECT n.id, n.type, n.title, coalesce(n.state, ''), coalesce(n.fields->>'stage', ''), f.score::float8, act.last
FROM fused f JOIN knowledge.nodes n USING (id) JOIN act USING (id)
ORDER BY f.score DESC, f.w DESC, n.id
LIMIT $5

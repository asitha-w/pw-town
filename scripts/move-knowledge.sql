-- One-off, with move-knowledge.sh: a town's knowledge from the database to files
-- (docs/design/knowledge.md). Three parts, each run by the script on its own; the test of the move
-- (internal/know/move_test.go) runs them the same way.

-- @move: the schema of knowledge as a new town has it, and a snapshot of every node, entry and link
-- as they were, which --check compares the index rebuilt from the files with. Safe to run twice:
-- the snapshot is taken once, before anything changes.
create table if not exists knowledge.moved_nodes as
  select id, type, title, state, fields - 'reviewed' as fields from knowledge.nodes;
create table if not exists knowledge.moved_entries as
  select node_id, section, date_trunc('second', at) as at, text, ref, by, key from knowledge.entries;
create table if not exists knowledge.moved_edges as select src, rel, dst, by from knowledge.edges;
create table if not exists knowledge.reviews (
  playbook text not null,
  version  text not null,
  at       timestamptz not null default now(),
  primary key (playbook, version));
-- a playbook marked reviewed was reviewed at its current version: the version of its last review line
insert into knowledge.reviews (playbook, version, at)
  select distinct on (n.id) n.id, split_part(e.key, ':', 3), e.at from knowledge.nodes n
  join knowledge.entries e on e.node_id = n.id and e.key like 'reviewed:%'
  where n.type = 'playbook' and n.fields->>'reviewed' = 'true'
  order by n.id, e.at desc, e.id desc
  on conflict do nothing;
update knowledge.nodes set fields = fields - 'reviewed' where fields ? 'reviewed';
update knowledge.entries set at = date_trunc('second', at) where at <> date_trunc('second', at);
alter table knowledge.nodes drop column if exists embedding, drop column if exists embedded_at,
  add column if not exists hash text not null default '';
alter table knowledge.entries drop column if exists embedding;
reset role; -- the extension is the database owner's
drop extension if exists vector;

-- @render: every node as its file, in the format internal/know/file.go reads: one row per node,
-- oldest change first, with the time and writer its commit takes. JSON is YAML, so every field is
-- written as its JSON text.
with e as (
  select node_id, section, at, id,
    '- ' || to_char(at at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS') || 'Z '
    || case when by <> 'human' or text ~ '^\[(human|producer:[a-z*][a-z0-9-]*)\] ' then '[' || by || '] ' else '' end
    || split_part(text || coalesce(' → ' || ref, ''), E'\n', 1)
    || coalesce(' <!-- k: ' || key || ' -->', '')
    || coalesce(nullif(E'\n  ' || replace(substr(text || coalesce(' → ' || ref, ''),
         length(split_part(text || coalesce(' → ' || ref, ''), E'\n', 1)) + 2), E'\n', E'\n  '), E'\n  '), '') as line
  from knowledge.entries),
s as (
  select node_id, h, string_agg(line, E'\n' order by at, id) as lines
  from e join (values ('decision', 'Decisions', 2), ('context', 'Context', 3), ('log', 'Log', 4)) v(section, h, o) using (section)
  group by node_id, h),
l as (
  select src, string_agg('- ' || ed.rel || ' [' || translate(replace(coalesce(nullif(d.title, ''), split_part(d.id, '/', 2)), E'\n', ' '), '[]', '()')
    || '](../' || ed.dst || '.md)' || case when ed.by <> 'human' then ' [' || ed.by || ']' else '' end, E'\n' order by ed.rel, ed.at, ed.dst) as lines
  from knowledge.edges ed join knowledge.nodes d on d.id = ed.dst group by src),
f as (
  select n.id, n.updated_at, n.updated_by,
    E'---\ntype: ' || n.type || E'\ntitle: ' || to_json(n.title)::text
    || coalesce(E'\nstate: ' || to_json(nullif(n.state, ''))::text, '')
    || coalesce((select string_agg(E'\n' || k || ': ' || v::text, '' order by k) from jsonb_each(n.fields - 'body') x(k, v)), '')
    || E'\n---\n# ' || replace(n.title, E'\n', ' ') || E'\n'
    || coalesce(E'\n' || nullif(n.fields->>'body', '') || E'\n', '')
    || coalesce(E'\n## Links\n\n' || (select lines from l where l.src = n.id) || E'\n', '')
    || coalesce((select string_agg(E'\n## ' || s.h || E'\n\n' || s.lines || E'\n', '' order by v.o) from s
         join (values ('Decisions', 2), ('Context', 3), ('Log', 4)) v(h, o) using (h) where s.node_id = n.id), '') as body
  from knowledge.nodes n)
select id, extract(epoch from updated_at)::bigint, updated_by, translate(encode(convert_to(body, 'UTF8'), 'base64'), E'\n', '')
from f order by updated_at, id;

-- @check: what the snapshot has and the index rebuilt from the files does not, one line each;
-- then the counts per type, before and after. No line before the counts: nothing was lost.
select 'lost node ' || id from (select id, type, title, state, fields from knowledge.moved_nodes
  except select id, type, title, state, fields from knowledge.nodes) x
union all select 'lost entry on ' || node_id || ': ' || left(text, 80) from (select * from knowledge.moved_entries
  except select node_id, section, at, text, ref, by, key from knowledge.entries) x
union all select 'lost link ' || src || ' ' || rel || ' ' || dst from (select * from knowledge.moved_edges
  except select src, rel, dst, by from knowledge.edges) x
union all select 'counts ' || type || ': ' || coalesce(b.n, 0) || ' before, ' || coalesce(a.n, 0) || ' after'
  from (select type, count(*) n from knowledge.moved_nodes group by 1) b
  full join (select type, count(*) n from knowledge.nodes group by 1) a using (type);

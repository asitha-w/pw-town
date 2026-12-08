-- One-off: moves a town made before Threads, when they were called Cases, to the shape of
-- 0001_town.sql: town.cases becomes town.threads, every case_id column thread_id, an id's prefix
-- cs- becomes th-, and threads get a theme (the town's own: Town). The ids move everywhere they are kept: the
-- town's tables, Town knowledge (work/<thread> nodes), the inbox's commands, watch definitions
-- (# output: threads) and DBOS's own record (the thread attribute of each workflow, and the
-- recorded inputs, outputs, messages and events, so a workflow that waits or is revived later
-- replays with the new words). Each Thread's id becomes the semantic one a new Thread gets
-- (inbox.ThreadName: th-<repo>-<n> for a pull request or an issue, th-<watch>-<what> for a
-- watch's finding, th-<title> otherwise; the town's own keep th-health, th-w-<watch>,
-- th-j-<job>), and each open inbox row's id the one inbox.RowName gives (merge-<repo>-<n>,
-- approve-watch-<name>, direction-<thread>); closed rows keep theirs. The inbox moves to its three kinds (approval, merge, direction; tell
-- stays the message to a worker): an open row that asks the overseer for something keeps it under
-- its kind and a title that opens with it; an open answer or advice that asks nothing is closed
-- (withdrawn, "moved: asks nothing"). pg_temp.inbox_moves keeps what was done to each row, for the
-- dry run (scripts/move-thread.sh) to list. The core runs it at start, in one transaction under the migration
-- lock, only when town.cases is still there (store.MoveThreads); a town of the new shape is left
-- as it is. It is not a migration: delete it, and MoveThreads, once no town of the old shape is
-- left.

-- pg_temp.moved is one DBOS payload with the new words: base64 of JSON (DBOS's JSON serializer),
-- its "case" keys renamed and its cs- ids moved. Anything else (gob, a nil marker, null) is
-- returned as it was.
create or replace function pg_temp.moved(s text) returns text language plpgsql as $f$
declare
  j text;
begin
  if s is null or s = '' or s like '\_\_DBOS%' then
    return s;
  end if;
  j := convert_from(decode(s, 'base64'), 'UTF8');
  perform j::jsonb;
  j := regexp_replace(j, '"(live_)?cases":', '"\1threads":', 'g');
  j := regexp_replace(j, '"case(_id|_title)?":', '"thread\1":', 'g');
  j := regexp_replace(j, '"cases_live":', '"threads_live":', 'g');
  if j ~ '"(work/)?cs-' then
    j := pg_temp.ids(j);
  end if;
  return replace(encode(convert_to(j, 'UTF8'), 'base64'), E'\n', '');
exception when others then
  return s;
end $f$;

-- thread_ids: each old Thread id and its new one, filled in the move below.
create temp table if not exists thread_ids (old text primary key, new text not null) on commit drop;

-- pg_temp.th is a Thread's new id.
create or replace function pg_temp.th(id text) returns text language sql stable as $f$
  select coalesce((select new from thread_ids where old = id), id) $f$;

-- pg_temp.ids is a text with every old Thread id in it replaced by its new one, longest first.
create or replace function pg_temp.ids(s text) returns text language plpgsql as $f$
declare
  r record;
begin
  for r in select old, new from thread_ids where position(old in s) > 0 order by length(old) desc loop
    s := replace(s, r.old, r.new);
  end loop;
  return s;
end $f$;

-- pg_temp.slug and pg_temp.repo_short are inbox.Slug and inbox.RepoShort.
create or replace function pg_temp.slug(s text, max int) returns text language plpgsql immutable as $f$
declare
  i int;
begin
  s := trim(both '-' from regexp_replace(lower(coalesce(s, '')), '[^a-z0-9]+', '-', 'g'));
  if length(s) <= max then
    return s;
  end if;
  if substr(s, max + 1, 1) = '-' then
    return left(s, max);
  end if;
  s := left(s, max);
  i := position('-' in reverse(s));
  if i > 0 and length(s) - i + 1 > max / 2 then
    s := left(s, length(s) - i);
  end if;
  return trim(both '-' from s);
end $f$;

create or replace function pg_temp.repo_short(owner text, repo text) returns text language sql immutable as $f$
  select coalesce(nullif(pg_temp.slug(string_agg(w, '-' order by n), 32), ''), pg_temp.slug(repo, 32))
  from regexp_split_to_table(regexp_replace(lower(repo), '[^a-z0-9]+', '-', 'g'), '-') with ordinality t(w, n)
  where length(w) > 1 and w not in ('k8s', 'app', 'apps', 'config', 'configs', 'configuration', 'configurations',
    'service', 'services', 'repo') and lower(owner) not like w || '%' $f$;

-- pg_temp.thread_name is inbox.ThreadName.
create or replace function pg_temp.thread_name(key text, title text, watch text) returns text language plpgsql immutable as $f$
declare
  m text[];
begin
  m := coalesce(regexp_match(key, 'github\.com/([^/\s]+)/([^/\s]+)/(?:pull|issues)/(\d+)'),
    regexp_match(title, 'github\.com/([^/\s]+)/([^/\s]+)/(?:pull|issues)/(\d+)'));
  if m is not null then
    return pg_temp.repo_short(m[1], m[2]) || '-' || m[3];
  end if;
  m[1] := coalesce(nullif(pg_temp.slug(case when watch <> '' then watch || '-' else '' end || title, 32), ''), 'thread');
  if m[1] = 'health' or m[1] like 'w-%' or m[1] like 'j-%' then
    return 't-' || m[1];
  end if;
  return m[1];
end $f$;

do $$
begin
  if to_regclass('town.cases') is null then
    raise notice 'town.threads is already there: nothing to move';
    return;
  end if;

  -- the new ids: the town's own keep their names; the rest are named from what they are about,
  -- oldest first, with -2, -3 on a name taken
  insert into thread_ids (old, new)
    select id, case when id = 'cs-health' or id like 'cs-w-%' or id like 'cs-j-%' then 'th-' || substr(id, 4)
      when n = 1 then 'th-' || name else 'th-' || name || '-' || n end
    from (select id, name, row_number() over (partition by name order by first_seen_at, id) n
      from (select id, first_seen_at, pg_temp.thread_name(key, title, case when source = 'watch' then watch end) name
        from town.cases) c) x;
  update thread_ids t set new = t.new || '-' || substr(t.old, 4)
    where (select count(*) from thread_ids u where u.new = t.new) > 1 and t.old not like 'cs-_-%' and t.old <> 'cs-health';

  -- the table, its columns and the names Postgres gave their constraints, indexes and trigger
  alter table town.investigations drop constraint investigations_case_id_fkey;
  alter table town.inbox drop constraint inbox_case_id_fkey;
  alter table town.cases rename to threads;
  alter table town.threads rename constraint cases_pkey to threads_pkey;
  alter table town.threads rename constraint cases_key_key to threads_key_key;
  alter table town.threads rename constraint cases_source_check to threads_source_check;
  alter table town.threads rename constraint cases_work_check to threads_work_check;
  alter index town.cases_recent rename to threads_recent;
  alter trigger cases_changed on town.threads rename to threads_changed;
  alter table town.investigations rename column case_id to thread_id;
  alter table town.inbox rename column case_id to thread_id;
  alter table town.usage rename column case_id to thread_id;
  alter table town.telemetry rename column case_id to thread_id;
  alter table town.watch_state rename column live_cases to live_threads;
  alter table town.threads add column theme text, add column theme_by text check (theme_by in ('town','model','overseer'));

  -- the ids
  update town.threads set id = pg_temp.th(id),
    nodes = array(select case when n like 'work/cs-%' then 'work/' || pg_temp.th(substr(n, 6)) else n end from unnest(nodes) n);
  update town.investigations set thread_id = pg_temp.th(thread_id),
    nodes = array(select case when n like 'work/cs-%' then 'work/' || pg_temp.th(substr(n, 6)) else n end from unnest(nodes) n);
  update town.inbox set thread_id = pg_temp.th(thread_id),
    command = pg_temp.ids(regexp_replace(command, '\mpw case\M', 'pw thread', 'g'))
    where command is not null or thread_id like 'cs-%';
  update town.usage set thread_id = pg_temp.th(thread_id) where thread_id like 'cs-%';
  update town.telemetry set thread_id = pg_temp.th(thread_id) where thread_id like 'cs-%';
  update town.telemetry set name = 'threads' where kind in ('unit', 'day') and name = 'cases';
  update town.telemetry set measures = (measures - 'cases') || jsonb_build_object('threads', measures->'cases')
    where measures ? 'cases';
  -- the town's own threads are filed under Town; the rest wait for the theme workflow (pw themes sort)
  update town.threads set theme = 'Town', theme_by = 'town' where standing;
  alter table town.investigations add constraint investigations_thread_id_fkey
    foreign key (thread_id) references town.threads;
  alter table town.inbox add constraint inbox_thread_id_fkey
    foreign key (thread_id) references town.threads;

  -- watches print threads now
  update town.defs set body = replace(body, '# output: cases', '# output: threads'),
    header = jsonb_set(header, '{output}', '"threads"') where kind = 'watch' and header->>'output' = 'cases';

  -- Town knowledge: work/cs-<id> nodes become work/th-<id>, their entries and edges with them
  insert into knowledge.nodes (id, type, title, state, fields, version, created_at, updated_at, updated_by, embedding, embedded_at)
    select 'work/' || pg_temp.th(substr(id, 6)), type, title, state, fields, version, created_at, updated_at, updated_by, embedding, embedded_at
    from knowledge.nodes where id like 'work/cs-%'
    on conflict (id) do nothing;
  update knowledge.entries set node_id = 'work/' || pg_temp.th(substr(node_id, 6)) where node_id like 'work/cs-%';
  update knowledge.entries set key = 'thread:' || pg_temp.ids(substr(key, 6)) where key like 'case:cs-%';
  insert into knowledge.edges (src, rel, dst, by, at)
    select case when src like 'work/cs-%' then 'work/' || pg_temp.th(substr(src, 6)) else src end, rel,
      case when dst like 'work/cs-%' then 'work/' || pg_temp.th(substr(dst, 6)) else dst end, by, at
    from knowledge.edges where src like 'work/cs-%' or dst like 'work/cs-%'
    on conflict do nothing;
  delete from knowledge.nodes where id like 'work/cs-%';

  -- the inbox: approval, merge, direction. A plan, a question or a runner wait is a direction; an
  -- open answer or watch notice keeps a kind only when it asks for one (a mergeable pull request,
  -- a first line that opens with Merge, Approve or Decide), and is closed otherwise, as is advice
  -- (a failing watch and a spend limit are problems on the Town Hall now). Closed rows are history:
  -- they take the kind nearest to what they were.
  create temp table inbox_moves on commit drop as
    select id, null::text as new_id, state, kind as was, subject, title, case
      when kind in ('plan', 'question', 'runner') then 'direction'
      when kind in ('approval', 'tell') then kind
      when state <> 'open' then 'direction'
      when kind = 'answer' and body ~* '^\s*merge\M|\mis mergeable\M' then 'merge'
      when kind = 'answer' and body ~* '^\s*approve\M' then 'approval'
      when kind = 'answer' and body ~* '^\s*decide\M' then 'direction'
      else 'closed' end as kind
    from town.inbox;
  alter table town.inbox drop constraint inbox_kind_check;
  update town.inbox b set kind = m.kind, title = case
      when m.state <> 'open' then b.title
      when m.was = 'plan' then 'Direction: investigation ' || split_part(b.subject, ':', 2) || ' needs a plan'
      when m.was = 'runner' then 'Direction: investigation ' || split_part(b.subject, ':', 2) || ' waits for a runner'
      when m.was = 'question' and b.subject like 'task:%' then 'Direction: worker ' || split_part(b.subject, ':', 2) || ' asks a question'
      when m.was = 'question' then 'Direction: investigation ' || split_part(b.subject, ':', 2) || ' asks you a question'
      when m.was = 'approval' and b.subject like 'def:%' then 'Approval: ' || regexp_replace(b.title, '^Approve ', '')
      when m.was = 'approval' and b.subject like 'config:%' then 'Approval: power change #' || split_part(b.subject, ':', 2)
      when m.was = 'approval' then 'Approval: ' || lower(left(b.title, 1)) || substr(b.title, 2)
      when m.was = 'answer' then initcap(m.kind) || ': ' || case when b.subject like 'notice:%' then 'watch ' else 'investigation ' end
        || split_part(b.subject, ':', 2) || case m.kind when 'merge' then ' has a pull request for you'
          when 'approval' then ' asks you to approve' else ' needs your decision' end
      else b.title end
    from inbox_moves m where m.id = b.id and m.kind <> 'closed';
  update town.inbox b set kind = 'direction', state = 'withdrawn', reply = 'moved: asks nothing'
    from inbox_moves m where m.id = b.id and m.kind = 'closed';
  alter table town.inbox add constraint inbox_kind_check
    check (kind in ('approval', 'merge', 'direction', 'tell'));
  -- the open rows' semantic ids (inbox.RowName), oldest first, with -2, -3 on an id taken
  update inbox_moves m set new_id = x.base || case when x.n > 1 then '-' || x.n else '' end
    from (select id, base, row_number() over (partition by base order by created_at, id) n from (
      select id, created_at, case kind when 'approval' then 'approve' else kind end || '-' || pg_temp.slug(
        case split_part(subject, ':', 1) when 'def' then split_part(split_part(subject, ':', 2), '@', 1)
          when 'config' then 'power-' || split_part(subject, ':', 2) when 'call' then 'call-' || split_part(subject, ':', 2)
          when 'task' then case when kind = 'tell' then split_part(subject, ':', 2) else substr(thread_id, 4) end
          else substr(thread_id, 4) end, 32) base
      from town.inbox where state = 'open') y) x
    where x.id = m.id;
  update town.inbox b set id = m.new_id, command = replace(b.command, b.id, m.new_id)
    from inbox_moves m where m.id = b.id and m.new_id is not null;

  -- DBOS's record: the thread attribute, and the payloads a replay reads
  if to_regclass('dbos.workflow_status') is not null then
    update dbos.workflow_status set attributes = (attributes - 'case') || jsonb_build_object('thread', pg_temp.th(attributes->>'case'))
      where attributes ? 'case';
    update dbos.workflow_input set inputs = pg_temp.moved(inputs);
    update dbos.workflow_output set output = pg_temp.moved(output);
    update dbos.operation_outputs set output = pg_temp.moved(output);
    update dbos.notifications set message = pg_temp.moved(message);
    update dbos.workflow_events set value = pg_temp.moved(value);
  end if;
end $$;

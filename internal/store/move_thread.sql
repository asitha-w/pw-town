-- One-off: moves a town made before Threads, when they were called Cases, to the shape of
-- 0001_town.sql: town.cases becomes town.threads, every case_id column thread_id, an id's prefix
-- cs- becomes th-, and threads get a theme (the town's own: Town). The ids move everywhere they are kept: the
-- town's tables, Town knowledge (work/<thread> nodes), the inbox's commands, watch definitions
-- (# output: threads) and DBOS's own record (the thread attribute of each workflow, and the
-- recorded inputs, outputs, messages and events, so a workflow that waits or is revived later
-- replays with the new words). The core runs it at start, in one transaction under the migration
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
  j := regexp_replace(j, '"(work/)?cs-', '"\1th-', 'g');
  return replace(encode(convert_to(j, 'UTF8'), 'base64'), E'\n', '');
exception when others then
  return s;
end $f$;

-- pg_temp.th is an id with the new prefix.
create or replace function pg_temp.th(id text) returns text language sql immutable as $f$
  select case when id like 'cs-%' then 'th-' || substr(id, 4) else id end $f$;

do $$
begin
  if to_regclass('town.cases') is null then
    raise notice 'town.threads is already there: nothing to move';
    return;
  end if;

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
    nodes = array(select regexp_replace(n, '^work/cs-', 'work/th-') from unnest(nodes) n);
  update town.investigations set thread_id = pg_temp.th(thread_id),
    nodes = array(select regexp_replace(n, '^work/cs-', 'work/th-') from unnest(nodes) n);
  update town.inbox set thread_id = pg_temp.th(thread_id),
    command = regexp_replace(regexp_replace(command, '\mpw case\M', 'pw thread', 'g'), '\mcs-', 'th-', 'g')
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
    select 'work/th-' || substr(id, 9), type, title, state, fields, version, created_at, updated_at, updated_by, embedding, embedded_at
    from knowledge.nodes where id like 'work/cs-%'
    on conflict (id) do nothing;
  update knowledge.entries set node_id = 'work/th-' || substr(node_id, 9) where node_id like 'work/cs-%';
  update knowledge.entries set key = 'thread:th-' || substr(key, 9) where key like 'case:cs-%';
  insert into knowledge.edges (src, rel, dst, by, at)
    select regexp_replace(src, '^work/cs-', 'work/th-'), rel, regexp_replace(dst, '^work/cs-', 'work/th-'), by, at
    from knowledge.edges where src like 'work/cs-%' or dst like 'work/cs-%'
    on conflict do nothing;
  delete from knowledge.nodes where id like 'work/cs-%';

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

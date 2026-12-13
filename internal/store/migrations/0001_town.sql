-- The town's own tables. Town knowledge is 0002.
create schema town;

-- enums: every value a kind column may hold, and every id the town has issued. The binary writes
-- the allowed values at every start (store/enums.sql); town.held keeps a column to them.
create table town.enums (
  set   text not null,                -- 'record': the kinds of town.record; 'def', 'def-state': the kinds and states
                                      -- of town.defs; 'id': the kinds of id, and each id issued
  value text not null,                -- a record kind ('call'), an id kind ('run') or an id issued ('run-12')
  ref   text,                         -- an id issued: what it names (a run's workflow id, a watch's name, ...)
  doc   jsonb not null default '{}',  -- a record kind: {"body_days": 14}; an id kind: {"n": 12}, the last number issued
  primary key (set, value));
create index enums_ref on town.enums (ref) where set = 'id';

-- held keeps columns of a row to values in enums. Its arguments are pairs of a column (or a path
-- into a jsonb column: 'state.phase') and the set its values come from, so a table takes it with one line:
--   create trigger x_held before insert or update on town.x for each row execute function town.held('kind', 'record');
-- On enums itself it holds an id issued ('run-12') to its kind ('run').
create function town.held() returns trigger language plpgsql as $$
declare v text; i int := 0;
begin
  while i < tg_nargs loop
    v := to_jsonb(new) #>> string_to_array(tg_argv[i], '.');
    if tg_table_name = 'enums' then v := substring(v from '^(.*)-[0-9]+$'); end if;
    if v is not null and not exists (select 1 from town.enums e where e.set = tg_argv[i + 1] and e.value = v) then
      raise exception 'town.%: % is not a value of %', tg_table_name, coalesce(v, ''), tg_argv[i + 1] using errcode = 'check_violation';
    end if;
    i := i + 2;
  end loop;
  return new;
end $$;
create trigger enums_held before insert or update on town.enums for each row
  when (new.set = 'id' and new.value ~ '-[0-9]+$') execute function town.held('value', 'id');

-- issue gives the next id of kind k to what r names: 'run-12'. The kind's own row keeps the last
-- number; its row lock makes two issuers take turns, so each gets a number of its own.
create function town.issue(k text, r text) returns text language plpgsql as $$
declare v text;
begin
  update town.enums e set doc = e.doc || jsonb_build_object('n', coalesce((e.doc->>'n')::int, 0) + 1)
    where e.set = 'id' and e.value = k returning k || '-' || (e.doc->>'n') into v;
  if v is null then
    raise exception 'town.issue: % is not a kind of id', k using errcode = 'check_violation';
  end if;
  insert into town.enums (set, value, ref) values ('id', v, r);
  return v;
end $$;

-- id_of is the id issued to what r names under kind k, or null.
create function town.id_of(k text, r text) returns text language sql stable as
$$ select e.value from town.enums e where e.set = 'id' and e.ref = r and e.value like k || '-%' limit 1 $$;

-- record: everything that happened. The fixed columns find a record; labels are words to filter and
-- group by; measures are numbers to add up; body is what a person may read (a call's arguments and
-- output, a health report's lines), kept for the days its kind's row in enums says. After
-- limits.record_days upkeep folds a day's records into one record of kind day per name and the
-- labels the Trends group by: the count (n) and the sums of the measures. A record is named by its
-- own number, record-812. Kinds: unit (a piece of a workflow's work), control (a command that
-- steered one), call (a command run with a connection, or refused), cost (what one agent run cost),
-- check (one check of the Doctor), health (one round of the Doctor), watch (one run of a watch: its
-- outcome, findings, error and output), work (a Work that ended: its outcome, rounds and cost), miss
-- (what counts against a playbook version: a pull request closed unmerged, a landed change with no
-- proof, a finding back after a verified end), day.
create table town.record (
  id       bigint generated always as identity primary key,
  at       timestamptz not null default now(),
  kind     text not null,
  name     text not null,             -- unit: which unit; control: which; call: who asked (session, step, watch);
                                      -- cost: mayor or worker; check: the check; health: its cause; watch: the watch
  work     text,                      -- the Work it belongs to (its workflow id)
  run      text,                      -- the DBOS workflow it happened in (a run's, a watch run's); a control's: what it addressed
  labels   jsonb not null default '{}',
  measures jsonb not null default '{}',
  body     jsonb);
create index record_by on town.record (kind, name, at);
create index record_at on town.record (kind, at);
create index record_run on town.record (run);
create index record_work on town.record (work) where work is not null;
create trigger record_held before insert or update on town.record for each row execute function town.held('kind', 'record');

-- connections: the record of each connection in town.yaml: a tool, a login, where it reaches, the
-- agreement a worker using it is given and what a change through it counts as. When its tool,
-- target, agreement, never list, changes or reads change the row is revoked and a new one made
-- under a new id, so what the town was allowed stays on record.
create table town.connections (
  id         text primary key,            -- 'connection-3', issued by town.issue
  name       text not null,               -- the connection's name in town.yaml
  tool       text not null,
  target     text not null default '',    -- the kubectl or gcx context; '' when the tool's own login decides
  label      text not null default '',    -- your words for what it reaches: "Production cluster"
  agreement  text not null default '',    -- what a worker using it is told it may do
  never      jsonb not null default '[]', -- the commands the broker refuses
  changes    text not null default 'none' check (changes in ('none','propose','finish')), -- what a change through it counts as
  reads      jsonb not null default '[]', -- commands the overseer says only read, by their first words
  namespaces jsonb not null default '[]', -- kubectl: the namespaces it is held to; empty: any
  runner     text not null default '',    -- the runner that holds its login and carries its calls
  state      text not null default 'active' check (state in ('active','revoked')),
  agreed_at  timestamptz not null default now(),
  revoked_at timestamptz);
create unique index connections_one_active on town.connections (name) where state = 'active';

-- runners: the identity of each runner that carries calls over the API (docs/design/rings.md). The
-- session issues a registration token for a runner of town.yaml (invite: its sha256, until
-- invite_until); the runner exchanges it once for its credential (credential: its sha256). Revoked:
-- no credential and no invite; the next registration token admits it again. Neither token is ever
-- stored, only its hash. seen is its last request.
create table town.runners (
  name         text primary key,
  invite       text unique,
  invite_until timestamptz,
  credential   text unique,
  state        text not null default 'invited' check (state in ('invited','active','revoked')),
  joined_at    timestamptz,
  revoked_at   timestamptz,
  seen         timestamptz);

-- handoffs: a call the core hands to the runner that holds its connection (flow.Core.command). The id
-- is the command workflow's. A runner claims a queued one before claim_by, once; its outcome is taken
-- only while it is claimed; the workflow settles it at due at the latest, and settling a row still
-- queued or claimed makes it lost, so a late outcome never lands. body: what the runner needs to run
-- it (no secret: argv, folder, the connection's tool and context); outcome: flow.CallOut.
create table town.handoffs (
  id         text primary key,
  runner     text not null,
  body       jsonb not null,
  state      text not null default 'queued' check (state in ('queued','claimed','done','lost')),
  outcome    jsonb,
  at         timestamptz not null default now(),
  claim_by   timestamptz not null,
  due        timestamptz not null,
  claimed_at timestamptz);
create index handoffs_waiting on town.handoffs (runner, at) where state in ('queued','claimed');

-- defs: what a person defines. kind watch, role, job: one row per version, by whoever proposed it
-- (by, at); the newest proposal is approved by the overseer, which makes it active and retires the
-- one it replaces; each has an id (watch-3, role-2, job-1). kind setting: a switch that is state, not
-- configuration (stopped: the kill switch), version 1, set in place and deleted when off. kind
-- runner: one runner instance by its executor id, version 1, written by its heartbeat. doc is what
-- was defined; live is what happened to it since, written by the town and never by a person.
--   watch: body the script; doc the parsed header; live {approved_at, failures (in a row; 3 start
--          the backoff), delay_s, until (when the backoff ends)}
--   role:  body the instructions; doc {about, connections, model, quiet}; live {approved_at}
--   job:   body the job's file; doc the parsed file; live {approved_at}
--   setting: doc the value, by and at who set it and when; stopped: {"all": false} (all: your
--          session's own calls are refused too)
--   runner: doc {name (in town.yaml), place (local, docker, remote), serves}; live {version, started_at, seen}
--           (seen: the last heartbeat, every 15 s; 'seen' means under 60 s old)
-- A watch's runs (its trials too), with their error and output, are town.record, kind watch.
create table town.defs (
  kind    text not null,
  name    text not null check (kind not in ('watch','role','job') or name ~ '^[a-z][a-z0-9-]{0,39}$'),
  version int  not null,
  body    text not null default '',
  doc     jsonb not null default '{}',
  state   text not null default 'active',
  live    jsonb not null default '{}',
  by      text not null,
  at      timestamptz not null default now(),
  primary key (kind, name, version));
create unique index defs_one_live on town.defs (kind, name) where state in ('active','paused');
create trigger defs_held before insert or update on town.defs for each row
  execute function town.held('kind', 'def', 'state', 'def-state');

-- work: one row per live Work, what a person reads of it. The Work itself is a DBOS workflow, and its
-- id is the row's; the row is written when the Work starts and as it goes, and deleted when it ends
-- (what it learned is then knowledge, what happened town.record). Nothing here waits: a Work's
-- wait is DBOS's (an event, an attribute and a message), read through the core's cache.
create table town.work (
  id         text primary key,             -- the Work's DBOS workflow id: work_<hash of the town id and key>_<n of work-<n>>
  key        text not null unique,         -- the finding's key ('disk/node-1'), 'ask/<words>' or 'job/<name>'
  title      text not null,                -- capped 120 chars
  theme      text not null default '',     -- what it belongs with: the watch's or the job's name, or 'ask'
  source     text not null,                -- watch | ask | job
  watch      text,                         -- the watch whose finding it is
  state      jsonb not null default '{}',  -- {phase, goal, plan, answer, round, spent, news, follow, came_back}: what a person reads
  progress   jsonb not null default '{}',  -- per running agent, by its workflow id: {run, name, turns, cost_usd, last, at}
  nodes      text[] not null default '{}', -- the knowledge nodes it concerns
  started_at timestamptz not null default now());
create trigger work_held before insert or update on town.work for each row
  execute function town.held('source', 'work-source', 'state.phase', 'work-phase');

-- settled: a watch's finding whose last Work ended with an answer while the finding was still
-- there (docs/design/following-through.md). While the watch prints it with the same details (hash)
-- it starts no Work; a tick that does not print it, or prints other details, deletes the row, and so
-- does any start of a Work of the key (pw again).
create table town.settled (
  key     text primary key,             -- the finding's key
  watch   text not null,
  hash    text not null,                -- sha256 of the finding's summary and details as the watch printed them
  work    text not null,                -- the Work that settled it (its workflow id)
  answer  text not null default '',     -- what it answered, capped 2000 chars
  at      timestamptz not null default now(), -- when it settled
  seen_at timestamptz not null default now(), -- the last run that printed it
  seen    int not null default 0);      -- runs that printed it since
create index settled_watch on town.settled (watch);

-- issue_id gives each thing a person names out loud its id, once: work-<n> a Work, and watch-<n>,
-- role-<n>, job-<n> a definition (one id for all its versions). A run (run-<n>) and a wait (item-<n>)
-- take theirs with town.issue in the step that starts them, and a connection as its key. Made by
-- trigger, so no writer can forget one.
create function town.issue_id() returns trigger language plpgsql as $$
declare k text; r text;
begin
  if tg_table_name = 'work' then k := 'work'; r := new.id;
  else k := new.kind; r := new.name;
  end if;
  perform pg_advisory_xact_lock(hashtext(k || ':' || r));
  if town.id_of(k, r) is null then perform town.issue(k, r); end if;
  return null;
end $$;
create trigger work_id after insert on town.work for each row execute function town.issue_id();
create trigger defs_id after insert on town.defs for each row
  when (new.kind in ('watch', 'role', 'job')) execute function town.issue_id();

-- town_changed: one statement trigger per live table, the table's name as the payload
create function town.changed() returns trigger language plpgsql as
$$ begin perform pg_notify('town_changed', tg_table_name); return null; end $$;
create trigger work_changed after insert or update or delete on town.work
  for each statement execute function town.changed();
-- per row: an upsert's statement trigger would fire on every runner's heartbeat, which moves only
-- live->'seen' and sends no notice
create trigger defs_changed after insert or delete on town.defs
  for each row execute function town.changed();
create trigger defs_updated after update on town.defs for each row
  when ((old.state, old.doc, old.body, old.live - 'seen') is distinct from (new.state, new.doc, new.body, new.live - 'seen'))
  execute function town.changed();
create trigger settled_changed after insert or delete on town.settled
  for each statement execute function town.changed();
create trigger record_changed after insert on town.record for each row
  when (new.kind in ('check', 'health')) execute function town.changed();

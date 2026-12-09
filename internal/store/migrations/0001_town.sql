-- The town's own tables. Town knowledge is 0002.
create schema town;

-- settings: the few switches that are state, not configuration
create table town.settings (
  key        text primary key,          -- 'stopped': the kill switch
  value      jsonb not null,            -- stopped: {"by": "session", "at": "...", "all": false}
  updated_at timestamptz not null default now(),
  updated_by text not null);

-- runners: what is actually running (town.yaml is what should be)
create table town.runners (
  id           text primary key,        -- the executor id, 'runner-x7f3k2'
  name         text not null,           -- the runner's name in town.yaml
  place        text not null check (place in ('local','docker')),   -- town.yaml 'where'
  serves       text[] not null,
  version      text not null,           -- pw version
  started_at   timestamptz not null,
  last_seen_at timestamptz not null);   -- heartbeat every 15 s; 'seen' means under 60 s old

-- connections: the record of each connection in town.yaml: a tool, a login, where it reaches and
-- the agreement a worker using it is given. When its tool, target, agreement or never list changes
-- the row is revoked and a new one made under a new id, so what the town was allowed stays on record.
create table town.connections (
  id         text primary key,            -- 'C3'
  name       text not null,               -- the connection's name in town.yaml
  tool       text not null,
  target     text not null default '',    -- the kubectl or gcx context; '' when the tool's own login decides
  label      text not null default '',    -- your words for what it reaches: "Production cluster"
  agreement  text not null default '',    -- what a worker using it is told it may do
  never      jsonb not null default '[]', -- the commands a worker's hook stops
  state      text not null default 'active' check (state in ('active','revoked')),
  agreed_at  timestamptz not null default now(),
  revoked_at timestamptz);
create unique index connections_one_active on town.connections (name) where state = 'active';

-- defs: versioned watches and roles
create table town.defs (
  kind        text not null check (kind in ('watch','role','job')),
  name        text not null check (name ~ '^[a-z][a-z0-9-]{0,39}$'),
  version     int  not null,
  body        text not null,            -- the watch's script, the role's instructions, or the job's file
  header      jsonb not null,           -- watch, job: the parsed header; role: {about, connections, model, quiet}
  state       text not null check (state in ('proposed','active','paused','retired','rejected')),
  trial       jsonb,                    -- watch: {"run": "<workflow id>", "ok": true, "findings": 0,
                                        --         "output": "<capped>", "error": null, "at": "..."}
  proposed_by text not null,
  proposed_at timestamptz not null default now(),
  approved_at timestamptz,
  primary key (kind, name, version));
create unique index defs_one_live on town.defs (kind, name) where state in ('active','paused');

-- watch_state: one row per watch, its last tick, its last run and the backoff
create table town.watch_state (
  name         text primary key,
  version      int  not null,
  last_run     text,                    -- workflow id
  last_run_at  timestamptz,
  last_ok      boolean,
  last_error   text,                    -- capped 2000 chars
  last_output  text,                    -- capped 4000 chars
  failures     int  not null default 0, -- in a row; 3 starts the backoff
  delay_s      int  not null default 0, -- current backoff, 0 = none
  waiting_on   text,                    -- the connection its last tick could not reach; null when it ran
  live_threads int  not null default 0);

-- watch_runs: the history of a watch, the newest few of each kept. A watch run is recorded twice,
-- under the same id: its town.tasks row (kind watch) carries its token, its state and its short id
-- R<n> while it runs, as every task's does; this row keeps what it found for the watch's history.
create table town.watch_runs (
  id          text primary key,           -- the run's workflow id
  name        text not null,
  version     int  not null,
  kind        text not null,              -- tick | trial
  at          timestamptz not null default now(),
  ok          boolean not null,
  findings    int  not null default 0,
  opened      int  not null default 0,    -- Threads opened
  resolved    int  not null default 0,    -- Threads gone: the run no longer printed their key
  error       text,                       -- capped 2000 chars
  output      text);                      -- capped 4000 chars
create index watch_runs_by on town.watch_runs (name, at desc);

-- threads: the record of one incident or question, one per key. Nobody sets where a Thread is: it is
-- live while its watch's latest run prints the key and gone (gone_at) when a run no longer does;
-- seen is the overseer's own mark, "I have read this", which the Thread loses when there is
-- something new to read.
create table town.threads (
  id            text primary key,       -- th-<repo>-<n>, th-<watch>-<what>, th-<title> (inbox.ThreadName); th-health, th-w-<watch>, th-j-<job>
  key           text not null unique,   -- from the finding ('ingress/302/shop-api'), or 'ask/<id>'
  title         text not null,          -- capped 120 chars; from the finding's summary or the asker
  source        text not null check (source in ('watch','mayor','overseer','doctor','alert','job')),
  watch         text,                   -- set when source = 'watch'
  work          text not null default 'idle'   -- what the town is doing on it
                check (work in ('idle','investigating','waiting')),
  standing      boolean not null default false,   -- Town Health, a watch's own Thread, a job's Thread: always live, never seen
  summary       text,                   -- the last finding's summary, capped 300 chars
  details       jsonb not null default '{}',
  nodes         text[] not null default '{}',     -- knowledge node ids
  findings      int  not null default 0,          -- how many findings fed it
  grouped       int,                    -- null, or how many findings a flood run stood for
  first_seen_at timestamptz not null default now(),
  last_seen_at  timestamptz not null default now(),
  gone_at       timestamptz,            -- the watch stopped printing the key; null (live) again when it returns
  seen_at       timestamptz,            -- pw thread seen; null again when the finding's state changes, the Thread
                                        -- comes back after gone, or a new inbox row for a person opens under it
  seen_by       text,
  investigation text,                   -- the running or last investigation (at most one running)
  answer        text,                   -- the last investigation's answer, or yours (pw answer): data, not a state
  answered_by   text,
  theme         text,                   -- what it belongs with, for the overseer's list: 'Town' for the town's own
  theme_by      text check (theme_by in ('town','model','overseer')));  -- who filed it; the overseer's choice sticks
create index threads_recent on town.threads (last_seen_at desc);
-- Town Health: the standing Thread the Doctor writes to; never gone, never seen, never pruned
insert into town.threads (id, key, title, source, standing, theme, theme_by)
  values ('th-health', 'town/health', 'Town Health', 'doctor', true, 'Town', 'town');

-- investigations (the id is also the DBOS workflow id)
create table town.investigations (
  id          text primary key,         -- 'ik' + 5 base32
  thread_id     text not null references town.threads,
  started_by  text not null,            -- 'watch:<name>' | 'job:<name>' | 'mayor' (a later look) | 'overseer' | 'alert'
  goal        text not null,
  labels      jsonb not null default '{}',
  nodes       text[] not null default '{}',
  route       text check (route in ('responder','mayor')),
  rounds      int  not null default 0,  -- judge rounds used (limits.max_rounds)
  follows     text references town.investigations, -- a later look: the first investigation of its chain, whose
                                        -- rounds and spend it counts against
  uses        text[],                   -- a later look: the only connections its steps may use
  created_at  timestamptz not null default now(),
  outcome     text check (outcome in ('answered','unanswered','stopped')),
  stop_reason text,                     -- 'no-plan' | 'kill-switch' | 'spend-limit' | 'cancelled' | 'later' (a later look follows)
  answer      text,
  answered_by text,
  closed_at   timestamptz);
create index investigations_open on town.investigations (created_at) where outcome is null;
create unique index investigations_one_running on town.investigations (thread_id) where outcome is null;

-- plans
create table town.plans (
  investigation text not null references town.investigations,
  version       int  not null,
  body          jsonb not null,         -- the validated plan
  written_by    text not null,          -- 'responder' | 'mayor' | 'judge'
  created_at    timestamptz not null default now(),
  primary key (investigation, version));

-- tasks: every token the core hands to something that runs on a runner: an agent's step, or a watch
-- run (which town.watch_runs also records, under the same id)
create table town.tasks (
  id            text primary key,       -- step: the task id; watch run: its workflow id
  kind          text not null check (kind in ('step','watch')),
  name          text,                   -- step: <domain>-<goal>, as people read it; a label, not a key
  investigation text references town.investigations,
  plan_version  int,
  step          text,                   -- the step's name in the plan
  attempt       int,
  continuation  int  not null default 0,   -- k of '.c<k>'
  queue         text not null,
  profile       text,                   -- 'mayor', a role's name or an agent profile; null for kind watch
  token_hash    text not null,          -- sha256 of the task token
  scope         jsonb not null default '{}',   -- {"connections": [...]}: what the task may use
  state         text not null default 'running'
                check (state in ('running','parked','done','failed')),
  result        jsonb,                  -- step: {"finding", "evidence": [...], "confidence"}
  fail_reason   text,                   -- 'no-result' | 'no-reply' | 'spend-limit' | 'turns' | 'cancelled' | 'claude-auth' | 'claude-limited' | ...
  questions     int  not null default 0,
  progress      jsonb,                  -- {"turns": 7, "cost_usd": 0.12, "last": "kubectl logs …", "at": "..."}
  started_at    timestamptz not null default now(),
  ended_at      timestamptz,
  expires_at    timestamptz not null);
create index tasks_running on town.tasks (kind, started_at) where state in ('running','parked');
create index tasks_inv on town.tasks (investigation, started_at);

-- tool_calls: one row per command run with a connection, or stopped by its never list
create table town.tool_calls (
  id            text primary key,       -- 'call-<ulid>'
  asked_by      text not null,          -- task id | 'session'
  asked_kind    text not null check (asked_kind in ('session','step','watch')),
  connection    text,                   -- its name; null when the command used none
  connection_id text,                   -- the agreement in force (town.connections.id), set by trigger
  tool          text,
  argv          jsonb,
  reason        text,
  decision      text not null check (decision in ('allowed','refused')),
  rule          text,                   -- refused: the never list entry
  exit_code     int,
  stdout        text,                   -- capped; pruned to null after retention
  stderr        text,
  started_at    timestamptz not null,
  ended_at      timestamptz not null default now());
create index tool_calls_by on town.tool_calls (asked_by, started_at);
create index tool_calls_connection on town.tool_calls (connection, started_at desc);

create function town.call_connection() returns trigger language plpgsql as $$
begin
  new.connection_id := (select id from town.connections c where c.name = new.connection and c.state = 'active');
  return new;
end $$;
create trigger tool_calls_connection before insert on town.tool_calls for each row execute function town.call_connection();

-- usage: what Claude cost
create table town.usage (
  id            bigint generated always as identity primary key,
  who           text not null check (who in ('mayor','worker')),
  ref           text not null,          -- task id
  investigation text,
  thread_id     text,
  watch         text,                   -- set when the investigation came from a watch's Thread
  model         text not null,
  cost_usd      numeric(10,4) not null,
  tokens_in     bigint not null default 0,
  tokens_out    bigint not null default 0,
  at            timestamptz not null default now());
create index usage_day on town.usage (at);
create index usage_watch on town.usage (watch, at) where watch is not null;

-- telemetry: the town measuring itself. One row per unit a workflow ran (kind 'unit'), written by
-- the core once, in the same transaction as DBOS's record of it, so a replay never writes it twice.
-- Few columns; what to group by and what to add up are documents, so a new measure needs no new
-- column. Names, timings and costs only: never a prompt, an answer, a finding or a secret. After
-- limits.telemetry_days upkeep leaves a day's records as day records: per name and the labels the
-- Trends group by, the count (n) and the sums of the measures.
create table town.telemetry (
  id       bigint generated always as identity primary key,
  at       timestamptz not null default now(),  -- when the thing ended
  kind     text not null,                       -- 'unit', 'control' (a command that steered it), 'call' (a recorded call), or 'day' (a day's totals)
  name     text not null,                       -- which unit, workflow or schedule
  thread_id text,
  run      text not null,                       -- the DBOS workflow id it happened in; a control's: what it addressed
  labels   jsonb not null default '{}',         -- words: workflow, role, model, queue, runner, outcome, reason, watch; a call's
                                                -- connection, tool, refused; a pause's note (the reason given)
  measures jsonb not null default '{}');        -- numbers: waited_ms, ran_ms, cost_usd, tokens_in, tokens_out, attempt, round, tool:<name>
create index telemetry_by on town.telemetry (kind, name, at);
create index telemetry_at on town.telemetry (at);
create index telemetry_run on town.telemetry (run);

-- inbox: what waits on a person, every row under a Thread
create table town.inbox (
  id          text primary key,          -- what it asks and about what: merge-<repo>-<n>, approve-watch-<name> (inbox.RowName)
  wait_key    text not null unique,      -- idempotency: '<workflow id>:<purpose>[:<n>]'
  thread_id     text not null references town.threads,
  kind        text not null check (kind in ('approval','merge','direction','tell')), -- what it asks of the overseer; tell: a message to a worker
  addressee   text not null,             -- 'session' | 'overseer' | 'task:<task id>'
  subject     text not null,             -- 'inv:<id>' | 'task:<task id>' | 'def:<kind>/<name>@<version>' | 'town'
  title       text not null,             -- from a code template, never agent text; <= 120 chars
  body        text not null default '',  -- may hold agent text; capped at 4000 chars
  author      text not null,             -- who wrote the body: 'core' | 'task:<id>' | 'mayor' | 'doctor' | 'session'
  options     jsonb,                     -- optional ["A","B"] for a question
  command     text,                      -- the exact command that answers it
  wf_id       text,                      -- the workflow the reply is sent to; null when nothing waits
  message     text,                      -- the DBOS message name the reply is sent on
  state       text not null default 'open'
              check (state in ('open','replied','expired','withdrawn')),
  on_timeout  text not null default 'none' check (on_timeout in ('none','assume','fail','deny')),
  created_at  timestamptz not null default now(),
  expires_at  timestamptz,
  reply       text, replied_by text, replied_at timestamptz,
  notified_at timestamptz, reminded_at timestamptz, seen_at timestamptz);
create index inbox_open on town.inbox (addressee, created_at) where state = 'open';

-- health: what the Doctor last saw, one row per check
create table town.health (
  section    text not null check (section in ('town','connection')),
  name       text not null,              -- town: 'docker', 'runner:local', 'watch:<name>'; connection: its name
  ok         boolean not null,
  severity   text not null default '' check (severity in ('','degraded','broken')),   -- of a failing check
  detail     text not null default '',   -- what was seen, one line
  fix        text not null default '',   -- the command that fixes it, when it is yours to run
  repair     text,                       -- null, or how the Doctor's own repair went: 'repaired' | 'failed: <why>'
  checked_at timestamptz not null default now(),
  ok_at      timestamptz,                -- the last time it passed
  primary key (section, name));

-- health_reports: one row per run of the Doctor, the newest kept
create table town.health_reports (
  id       text primary key,             -- 'H12'
  at       timestamptz not null default now(),
  cause    text not null,                -- 'hourly' | 'asked' | 'start' | 'watch:<name>'
  state    text not null check (state in ('healthy','degraded','broken')),
  checks   int  not null,
  failing  int  not null,
  repaired int  not null default 0,
  lines    jsonb not null);              -- [{"section", "name", "ok", "detail", "fix", "repair"}]
create index health_reports_at on town.health_reports (at desc);

-- short ids: a small number for each thing a person names out loud. A<n> an agent's task, R<n> one
-- run of a watch, W<n> a watch, I<n> an investigation, P<n> a role, J<n> a job, N<n> an inbox item
-- for a person (what needs you); C<n> a connection's agreement and H<n> a health report carry
-- theirs as their own id. The long id stays the key everywhere;
-- this table only maps the short one to it. Rows are made by trigger, so no writer can forget one.
create table town.short_ids (
  short text primary key,                -- 'A12'
  kind  text not null check (kind in ('agent','run','watch','investigation','role','job','inbox')),
  ref   text not null,                   -- tasks.id | defs.name | investigations.id | inbox.id
  at    timestamptz not null default now(),
  unique (kind, ref));
create sequence town.short_a;
create sequence town.short_r;
create sequence town.short_w;
create sequence town.short_i;
create sequence town.short_p;
create sequence town.short_c;
create sequence town.short_h;
create sequence town.short_n;
create sequence town.short_j;

create function town.short_id() returns trigger language plpgsql as $$
declare k text; p text; r text;
begin
  if tg_table_name = 'tasks' then
    r := new.id;
    if new.kind = 'watch' then k := 'run'; p := 'r'; else k := 'agent'; p := 'a'; end if;
  elsif tg_table_name = 'investigations' then
    k := 'investigation'; p := 'i'; r := new.id;
  elsif tg_table_name = 'inbox' then
    k := 'inbox'; p := 'n'; r := new.id;
  elsif new.kind = 'watch' then
    k := 'watch'; p := 'w'; r := new.name;
  elsif new.kind = 'job' then
    k := 'job'; p := 'j'; r := new.name;
  else
    k := 'role'; p := 'p'; r := new.name;
  end if;
  insert into town.short_ids (short, kind, ref)
    select upper(p) || nextval(('town.short_' || p)::regclass), k, r
    where not exists (select 1 from town.short_ids s where s.kind = k and s.ref = r)
    on conflict do nothing;
  return null;
end $$;
create trigger tasks_short after insert on town.tasks for each row execute function town.short_id();
create trigger investigations_short after insert on town.investigations for each row execute function town.short_id();
create trigger defs_short after insert on town.defs for each row execute function town.short_id();
create trigger inbox_short after insert on town.inbox for each row
  when (new.addressee in ('session', 'overseer')) execute function town.short_id();

-- town_changed: one statement trigger per live table, the table's name as the payload
create function town.changed() returns trigger language plpgsql as
$$ begin perform pg_notify('town_changed', tg_table_name); return null; end $$;
create trigger inbox_changed after insert or update on town.inbox
  for each statement execute function town.changed();
create trigger threads_changed after insert or update on town.threads
  for each statement execute function town.changed();
create trigger tasks_changed after insert or update on town.tasks
  for each statement execute function town.changed();
create trigger runners_changed after insert or update on town.runners
  for each statement execute function town.changed();
create trigger defs_changed after insert or update on town.defs
  for each statement execute function town.changed();
create trigger settings_changed after insert or update on town.settings
  for each statement execute function town.changed();
create trigger health_changed after insert or update on town.health
  for each statement execute function town.changed();

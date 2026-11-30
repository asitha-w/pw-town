-- Town knowledge: typed nodes, their entries and the edges between them. Types are loaded by internal/know after migrate (LoadBuiltins).

create extension if not exists vector;
create extension if not exists pg_trgm;
create schema knowledge;

create table knowledge.types (
  name    text primary key check (name ~ '^[a-z][a-z0-9-]{0,29}$'),
  schema  jsonb not null,               -- JSON Schema with x-owner and x-relations
  version int not null default 1);

create table knowledge.nodes (
  id         text primary key check (id ~ '^[a-z][a-z0-9-]*/[a-z0-9][a-z0-9-]*$'),  -- '<type>/<slug>'
  type       text not null references knowledge.types,
  title      text not null,
  state      text check (length(state) <= 300),
  fields     jsonb not null default '{}',
  version    int not null default 1,    -- optimistic concurrency
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  updated_by text not null,             -- 'human' | 'producer:<name>'
  tsv tsvector generated always as (
    setweight(to_tsvector('simple', title), 'A') ||
    setweight(to_tsvector('simple', coalesce(fields->>'aliases', '')), 'A') ||
    setweight(to_tsvector('english', coalesce(state, '')), 'B')) stored,
  embedding  vector(384),
  embedded_at timestamptz);             -- null or older than updated_at: the filler recomputes
create index nodes_tsv   on knowledge.nodes using gin (tsv);
create index nodes_title on knowledge.nodes using gin (title gin_trgm_ops);
create index nodes_alias on knowledge.nodes using gin ((fields->>'aliases') gin_trgm_ops);
create index nodes_fields on knowledge.nodes using gin (fields jsonb_path_ops);
create index nodes_board on knowledge.nodes (type, (fields->>'stage'), (fields->>'priority'));
create index nodes_vec   on knowledge.nodes using hnsw (embedding vector_cosine_ops);

create table knowledge.entries (
  id      bigint generated always as identity primary key,
  node_id text not null references knowledge.nodes on delete cascade,
  section text not null check (section in ('decision','context','log')),
  at      timestamptz not null default now(),
  text    text not null,
  ref     text,                         -- context: a path or URL
  by      text not null,
  key     text unique,                  -- idempotency
  tsv tsvector generated always as (to_tsvector('english', text)) stored,
  embedding vector(384));
create index entries_node on knowledge.entries (node_id, section, at desc);
create index entries_tsv  on knowledge.entries using gin (tsv);
create index entries_vec  on knowledge.entries using hnsw (embedding vector_cosine_ops);

create table knowledge.edges (
  src text not null references knowledge.nodes on delete cascade,
  rel text not null check (rel ~ '^[a-z][a-z_]{0,29}$'),
  dst text not null references knowledge.nodes on delete cascade,
  by  text not null,
  at  timestamptz not null default now(),
  primary key (src, rel, dst));
create index edges_back on knowledge.edges (dst, rel);

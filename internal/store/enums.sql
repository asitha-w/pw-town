-- The values town.held keeps the town's kind columns to, written at every start (store.Migrate).
-- A record kind's body_days is how long a record of it keeps its body; upkeep clears it after.
insert into town.enums (set, value, doc) values
  ('record', 'unit', '{"body_days": 0}'),
  ('record', 'control', '{"body_days": 0}'),
  ('record', 'call', '{"body_days": 14}'),
  ('record', 'cost', '{"body_days": 0}'),
  ('record', 'check', '{"body_days": 7}'),
  ('record', 'health', '{"body_days": 30}'),
  ('record', 'watch', '{"body_days": 14}'),
  ('record', 'day', '{"body_days": 0}'),
  ('record', 'work', '{"body_days": 0}'),
  ('record', 'miss', '{"body_days": 0}'),
  ('work-source', 'watch', '{}'), ('work-source', 'ask', '{}'), ('work-source', 'job', '{}'),
  ('work-phase', 'starting', '{}'), ('work-phase', 'planning', '{}'), ('work-phase', 'running', '{}'),
  ('work-phase', 'judging', '{}'), ('work-phase', 'waiting', '{}'), ('work-phase', 'later', '{}'),
  ('work-phase', 'held', '{}'), ('work-phase', 'following', '{}'),
  ('def', 'watch', '{}'), ('def', 'role', '{}'), ('def', 'job', '{}'), ('def', 'setting', '{}'), ('def', 'runner', '{}'),
  ('def-state', 'proposed', '{}'), ('def-state', 'active', '{}'), ('def-state', 'paused', '{}'),
  ('def-state', 'retired', '{}'), ('def-state', 'rejected', '{}')
on conflict (set, value) do update set doc = excluded.doc where town.enums.doc <> excluded.doc;

-- The kinds of id. Each keeps the last number it issued, so a start leaves a kind's row as it is.
insert into town.enums (set, value) values
  ('id', 'watch'), ('id', 'role'), ('id', 'job'), ('id', 'connection'), ('id', 'item'), ('id', 'run'), ('id', 'work')
on conflict (set, value) do nothing;

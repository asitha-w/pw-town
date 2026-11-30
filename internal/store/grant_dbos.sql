-- GrantDBOS: run by the core, the owner of schema dbos, after DBOS has launched and created it.
-- pw.arg1 is the DBOS role: rights on dbos only, now and on the tables DBOS adds later.
do $$
declare
  r text := current_setting('pw.arg1');
begin
  execute format('grant usage on schema dbos to %I', r);
  execute format('grant select, insert, update, delete on all tables in schema dbos to %I', r);
  execute format('grant usage, select, update on all sequences in schema dbos to %I', r);
  execute format('alter default privileges in schema dbos grant select, insert, update, delete on tables to %I', r);
  execute format('alter default privileges in schema dbos grant usage, select, update on sequences to %I', r);
end $$;

-- EnsureRoles: run by a role that may create roles. pw.arg1..4 are the core role's name and
-- password and the DBOS role's name and password (transaction-local settings).
do $$
declare
  r record;
begin
  for r in select current_setting('pw.arg1') as name, current_setting('pw.arg2') as pass
           union all
           select current_setting('pw.arg3'), current_setting('pw.arg4') loop
    if exists (select 1 from pg_roles where rolname = r.name) then
      execute format('alter role %I login password %L', r.name, r.pass);
    else
      execute format('create role %I login password %L', r.name, r.pass);
    end if;
  end loop;
  -- the core owns the database, so its own connection creates town, knowledge, dbos and
  -- public.schema_migrations; the DBOS role keeps only the default connect
  execute format('alter database %I owner to %I', current_database(), current_setting('pw.arg1'));
end $$;

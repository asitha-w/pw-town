-- One-off: moves a town made before Cases were live or gone and seen or unseen to the shape of
-- town.cases in 0001_town.sql. A Case's state used to be set partly by hand (open, answered,
-- closed); now where a Case is comes from its finding (gone_at) and the overseer's own mark is
-- seen (seen_at). The core runs it at start, in one transaction, only when town.cases still has
-- its old state column (store.MoveCaseSeen); a town of the new shape is left as it is. It is not
-- a migration: delete it, and MoveCaseSeen, once no town of the old shape is left.
do $$
begin
  if not exists (select 1 from information_schema.columns
                 where table_schema = 'town' and table_name = 'cases' and column_name = 'state') then
    raise notice 'town.cases is already live/gone and seen: nothing to move';
    return;
  end if;

  -- One Case per key. A closed Case whose key a watch printed again had a second row opened; the
  -- rows of a key fold into one: the one that was not closed, else the newest. The kept row takes
  -- the others' investigations, inbox rows, spend and finding counts.
  create temp table fold on commit drop as
    select id, first_value(id) over (partition by key order by (state <> 'closed') desc, last_seen_at desc, id) as into_id
    from town.cases;
  delete from fold where id = into_id;
  update town.investigations x set case_id = f.into_id from fold f where x.case_id = f.id;
  update town.inbox x set case_id = f.into_id from fold f where x.case_id = f.id;
  update town.usage x set case_id = f.into_id from fold f where x.case_id = f.id;
  update town.cases c set findings = c.findings + d.findings, first_seen_at = least(c.first_seen_at, d.first_seen_at)
    from (select f.into_id, sum(c2.findings) as findings, min(c2.first_seen_at) as first_seen_at
          from fold f join town.cases c2 on c2.id = f.id group by f.into_id) d
    where c.id = d.into_id;
  delete from town.cases c using fold f where c.id = f.id;

  alter table town.cases add column work text not null default 'idle', add column gone_at timestamptz,
    add column seen_at timestamptz, add column seen_by text;
  -- closed is seen; answered and open are unseen. A Case that was not closed is gone when its watch
  -- stopped printing the key (cleared_at). A closed one stopped being fed when it was closed: its
  -- key is still printed only when it was closed after its watch's last run and had not cleared
  -- by then (a run after the close would have opened it again); else it is gone, as is a closed
  -- Case no watch feeds.
  update town.cases c set
    work = case when state in ('investigating', 'waiting') then state else 'idle' end,
    seen_at = case when state = 'closed' then coalesce(closed_at, now()) end,
    seen_by = case when state = 'closed' then coalesce(closed_by, 'session') end,
    gone_at = case
      when state <> 'closed' then cleared_at
      when watch is not null and cleared_at is null
        and closed_at >= (select w.last_run_at from town.watch_state w where w.name = c.watch) then null
      else coalesce(cleared_at, closed_at, now()) end;

  drop index town.cases_open;
  alter table town.cases drop column state, drop column cleared_at, drop column closed_at, drop column closed_by;
  alter table town.cases add constraint cases_work_check check (work in ('idle','investigating','waiting')),
    add constraint cases_key_key unique (key);
  alter table town.watch_state rename column open_cases to live_cases;
  update town.watch_state w set live_cases = (select count(*) from town.cases c
    where c.watch = w.name and not c.standing and c.gone_at is null);
end $$;

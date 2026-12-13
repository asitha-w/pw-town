package api

import (
	"context"
	"encoding/json"

	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// misses are the records that count against a playbook version (only those naming the Work ref,
// when set), newest first: the town's misses and the overseer's pw again.
func (s *Server) misses(ctx context.Context, ref string) ([]client.Miss, error) {
	return collect[client.Miss](ctx, s, `select at, name, coalesce(town.id_of('work', work), ''), coalesce(work, ''), labels->>'playbook', coalesce(labels->>'version', '')
		from town.record where (kind = $1 or kind = $2 and name = 'again' and labels->>'outcome' = 'done') and labels->>'playbook' is not null
		and ($3 = '' or work = $3) order by at desc limit 50`, flow.RecordMiss, flow.RecordControl, ref)
}

// Reference is what the Documentation tab reads from the live town, so the manual shows this town
// as it is: its settings, its tables as Postgres has them, its knowledge types and its watches.
func (s *Server) Reference(ctx context.Context) (r client.Reference, err error) {
	if c := s.Town; c != nil {
		b, _ := yaml.Marshal(map[string]any{"levels": c.Levels, "limits": c.Limits, "hitl": c.HITL, "agents": c.Agents,
			"findings": c.Findings, "runners": c.Runners, "environment": c.Environment, "watermark": c.Watermark})
		r.Settings = string(b)
	}
	cols, err := collect[struct{ Schema, Table, Column, Type string }](ctx, s, `select table_schema, table_name, column_name,
		data_type || case when is_nullable = 'NO' then ' not null' else '' end from information_schema.columns
		where table_schema in ('town', 'knowledge') order by table_schema, table_name, ordinal_position`)
	if err != nil {
		return r, err
	}
	for _, c := range cols {
		name := c.Schema + "." + c.Table
		if n := len(r.Tables); n == 0 || r.Tables[n-1].Name != name {
			t := client.RefTable{Name: name}
			s.Pool.QueryRow(ctx, `select count(*) from `+name).Scan(&t.Rows) // a name Postgres just gave
			r.Tables = append(r.Tables, t)
		}
		t := &r.Tables[len(r.Tables)-1]
		t.Columns = append(t.Columns, [2]string{c.Column, c.Type})
	}
	types, err := collect[struct {
		Name   string
		Schema json.RawMessage
	}](ctx, s, `select name, schema from knowledge.types order by name`)
	if err != nil {
		return r, err
	}
	for _, t := range types {
		b, _ := json.MarshalIndent(t.Schema, "", "  ")
		r.Types = append(r.Types, client.RefType{Name: t.Name, Schema: string(b)})
	}
	if r.Roles, r.Playbooks, err = s.roleBook(ctx); err != nil {
		return r, err
	}
	if c := s.Town; c != nil {
		r.Agents = []client.RefAgent{{Who: "Mayor", Model: c.AgentSettings("mayor").Model, Set: "pw config set agents.mayor.model <model>"},
			{Who: "Workers", Model: c.AgentSettings("worker").Model, Set: "pw config set agents.worker.model <model>"}}
		for _, role := range r.Roles {
			if role.Model != "" {
				r.Agents = append(r.Agents, client.RefAgent{Who: "Workers with role " + role.Name, Model: role.Model, Set: "# model: in the role's file, then pw define"})
			}
		}
	}
	if c := s.Town; c != nil {
		for _, k := range []string{"mayor", "worker"} {
			a := c.AgentSettings(k)
			if l := c.Limits.RunUSD; l > 0 && (a.MaxUSD <= 0 || a.MaxUSD > l) { // as flow.Core.capped
				a.MaxUSD = l
			}
			sk, _ := assets.FS.ReadFile("skills/" + k + "/SKILL.md") // what the runner appends (cmd/pw runnerWork)
			r.Standing = append(r.Standing, client.Standing{Kind: k, Model: a.Model, MaxTurns: a.MaxTurns, MaxUSD: a.MaxUSD, Skill: string(sk)})
		}
	}
	if r.Levels, err = s.Levels(ctx); err != nil {
		return r, err
	}
	if r.Misses, err = s.misses(ctx, ""); err != nil {
		return r, err
	}
	if r.Usage, err = collect[client.RefUsage](ctx, s, `select coalesce(labels->>'model', ''), name, count(*)::int,
		coalesce(sum((measures->>'tokens_in')::bigint), 0)::bigint, coalesce(sum((measures->>'tokens_out')::bigint), 0)::bigint, sum((measures->>'cost_usd')::float8)
		from town.record where kind = $1 and `+flow.Today+` group by 1, 2 order by 6 desc`, flow.RecordCost); err != nil {
		return r, err
	}
	r.Watches, err = collect[client.RefWatch](ctx, s, `select distinct on (d.name) d.name, d.state, d.version,
		coalesce((d.doc->>'every')::float8, 0) / 6e10, coalesce(d.doc->>'output', ''), coalesce(d.doc->>'respond', ''),
		coalesce((select string_agg(x, ', ') from jsonb_array_elements_text(d.doc->'connections') x), ''),
		coalesce(town.id_of('watch', d.name), '')
		from town.defs d where d.kind = 'watch' and d.state in ('active', 'paused', 'proposed') order by d.name, d.version desc`)
	return r, err
}

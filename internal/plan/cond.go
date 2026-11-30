package plan

// CEL is not Turing-complete and every program runs
// under a cost limit, so model-written rules are safe to evaluate in the core.

import (
	"fmt"

	"cel.dev/cel-go/cel"
)

const costLimit = 10_000

var (
	planEnv, _ = cel.NewEnv(
		cel.Variable("results", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("status", cel.MapType(cel.StringType, cel.StringType)),
	)
	// matchEnv is exactly what a playbook's match rule sees; nothing else is in scope.
	matchEnv, _ = cel.NewEnv(
		cel.Variable("source", cel.StringType),
		cel.Variable("watch", cel.StringType),
		cel.Variable("key", cel.StringType),
		cel.Variable("summary", cel.StringType),
		cel.Variable("labels", cel.MapType(cel.StringType, cel.StringType)),
		cel.Variable("nodes", cel.ListType(cel.StringType)),
		cel.Variable("goal", cel.StringType),
	)
)

// Rule is a compiled boolean condition.
type Rule struct{ prg cel.Program }

func compile(env *cel.Env, expr string) (*Rule, error) {
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		return nil, fmt.Errorf("condition %q: %w", expr, iss.Err())
	}
	if ast.OutputType() != cel.BoolType {
		return nil, fmt.Errorf("condition %q must be true or false, it gives %s", expr, ast.OutputType())
	}
	prg, err := env.Program(ast, cel.CostLimit(costLimit))
	if err != nil {
		return nil, err
	}
	return &Rule{prg: prg}, nil
}

// PlanRule compiles a step's skip or a plan's done rule over `results` (step id → result object)
// and `status` (step id → done | failed | skipped | parked), e.g. `results.A.confidence >= 0.8`.
func PlanRule(expr string) (*Rule, error) { return compile(planEnv, expr) }

// Eval runs the rule. A runtime error (a missing key, a type mismatch) is returned as an error;
// callers treat it as "not met".
func (r *Rule) Eval(vars map[string]any) (bool, error) {
	out, _, err := r.prg.Eval(vars)
	if err != nil {
		return false, err
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("condition gave %T, not bool", out.Value())
	}
	return b, nil
}

// holds evaluates expr over vars; an empty rule, a compile error or a runtime error is false.
func holds(compileFn func(string) (*Rule, error), expr string, vars map[string]any) bool {
	if expr == "" {
		return false
	}
	r, err := compileFn(expr)
	if err != nil {
		return false
	}
	ok, err := r.Eval(vars)
	return err == nil && ok
}

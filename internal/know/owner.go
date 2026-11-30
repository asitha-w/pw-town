package know

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

var (
	// ErrNotOwner: the writer is not among the owners of a field, entry section or relation.
	ErrNotOwner = errors.New("not the owner")
	// ErrUndeclared: the type has no such field or relation, or the relation may not point there.
	ErrUndeclared = errors.New("not declared")
)

// owns reports whether writer ("human" or "producer:<name>") is one of owner's alternatives.
func owns(owner, writer string) bool {
	for alt := range strings.SplitSeq(owner, "|") {
		if alt == writer || alt == "producer:*" && strings.HasPrefix(writer, "producer:") {
			return true
		}
	}
	return false
}

// Check refuses a write by writer of changed: fields of t, the columns title and state, or the
// entry sections decision, context and log. It sees names only: rules that depend on values
// (x-owner-rule on priority; a producer sets title only when it creates the node) are the verbs'.
func Check(t *Type, writer string, changed []string) error {
	for _, f := range changed {
		o, ok := t.Owners[f]
		if !ok {
			return fmt.Errorf("%w: type %s has no field %q", ErrUndeclared, t.Name, f)
		}
		if !owns(o, writer) {
			return fmt.Errorf("%w: %s may not write %s of a %s node; its owner is %s", ErrNotOwner, writer, f, t.Name, o)
		}
	}
	return nil
}

// CheckEdge refuses an edge src -rel-> dst that src's type does not declare, that points at a
// type the relation does not allow, or that writer may not make.
func CheckEdge(src *Type, rel, dstType, writer string) error {
	r, ok := src.Relations[rel]
	if !ok {
		declared := strings.Join(slices.Sorted(maps.Keys(src.Relations)), ", ")
		if declared == "" {
			declared = "none"
		}
		return fmt.Errorf("%w: type %s has no relation %q; it declares: %s", ErrUndeclared, src.Name, rel, declared)
	}
	if !slices.Contains(r.To, dstType) {
		return fmt.Errorf("%w: %s %s points at %s, not %s", ErrUndeclared, src.Name, rel, strings.Join(r.To, " or "), dstType)
	}
	if !owns(r.Owner, writer) {
		return fmt.Errorf("%w: %s may not write %s %s; its owner is %s", ErrNotOwner, writer, src.Name, rel, r.Owner)
	}
	return nil
}

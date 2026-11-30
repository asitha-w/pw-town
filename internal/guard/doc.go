// Package gate holds the hook of an agent run (guard.go): a Mayor may run one plain pw command and
// nothing else; a worker with the overseer's shell may run anything but what a connection's never list
// names. The gate that once decided every tool call from allow lists is gone: a connection's agreement
// and never list (town.Connection.Terms) took its place.
package guard

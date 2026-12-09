// Package guard holds the hook of an agent run (guard.go): a Mayor may run one plain pw command and
// nothing else; a worker with the overseer's shell may run anything but what a connection's never
// list (town.Connection.Terms) names.
package guard

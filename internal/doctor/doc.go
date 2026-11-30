// Package doctor is the town's health check: what this machine needs to run a town (install.go),
// and the two sections of a health report (health.go), the town itself and each connection.
// Every check is a fixed command or a query; none uses a model. The package runs on the
// overseer's machine, in pw and in a local runner, and never imports DBOS: the repairer is
// independent of what it repairs.
package doctor

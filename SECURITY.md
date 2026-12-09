# Security

## The trust line

The user of the machine the town runs on is trusted; containers are not. Connections (the town's
logins: a kubeconfig, an az or gh login, a Grafana context) stay on the host and never enter a
container. The workers runner in a container takes the Mayor's turns and has no connection.

## The page

The core serves the town's page, read-only, at the address `pw up` and `pw now` print:

- It is bound to `127.0.0.1`, and has no login.
- It answers only to this machine's names (`127.0.0.1`, `localhost`, `::1`) by the request's Host
  name, so a site cannot reach it by DNS rebinding. Its data and live updates are refused to a
  browser request from another origin.
- Every request it answers is a GET under a strict Content Security Policy; nothing on it submits, and it cannot
  be framed.

The page shows each agent's prompt, which carries the results of earlier steps. No secret goes into
a prompt by design; as a second line, text shaped like a token is masked where a prompt is shown.

A runner container on the same machine can reach the core and read the page. That is accepted.

## Workers

- A worker runs on your machine, as you, with your shell.
- Every worker has every connection's login in its environment, whatever its step says it uses.
  The step's agreements tell it which to use; nothing stops it from using another.
- **The login is the only hard limit.** Give the town the weakest login that does the job. A login
  that can delete can be made to delete.
- A connection's agreement is a promise kept by a model, not a lock.
- The never list (`gh pr merge`, `kubectl delete`) is a hook that stops the plain cases before they
  run. It is not a wall: a command it does not recognise runs.
- Every command a worker runs is recorded with its output.

## Reporting a problem

Use GitHub's private vulnerability reporting on this repository: the **Security** tab, then
**Report a vulnerability**. Please do not open a public issue for it.

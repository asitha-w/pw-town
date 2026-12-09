# Contributing

You need Go (the version is in `versions.env`; without Go the Makefile runs it in Docker) and Docker.

```sh
make build        # bin/pw
make image        # the town's image
make check        # vet, tests on the development Postgres (started if needed), dependency rules, size guard
```

`make check` must pass before a change is done. The tests run on Postgres; each test gets its own
database built from the schema in `internal/store/migrations/`.

The rules for working in this repository are in [`CLAUDE.md`](CLAUDE.md): they hold for people and
coding agents alike. In short: one word for one thing, the schema is changed in place, examples use
neutral names, and comments say what the code does and why.

Tests never call a real model. An agent run in a test uses `test/fakeclaude`, which replays a
recorded session.

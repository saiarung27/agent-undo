# Contributing

Thanks for helping. Bug reports with a way to reproduce them are the most useful thing you can send.

## Running the tests

```sh
go test ./...                 # everything that needs no servers
go test -race ./...           # what CI runs on Linux, macOS and Windows
golangci-lint run             # lint, as CI runs it
```

Database tests run against real servers when you point them at one:

```sh
OOPS_PG_TEST_URL=postgres://postgres@127.0.0.1:5432/postgres \
OOPS_MYSQL_TEST_URL=mysql://root:pw@127.0.0.1:3306/ \
OOPS_MARIADB_TEST_URL=mysql://root:pw@127.0.0.1:3307/ \
OOPS_MONGO_TEST_URL=mongodb://127.0.0.1:27017/ \
go test -run 'RoundTrip|Live' ./internal/dbguard/ ./cmd/oops/
```

They create and drop databases named `oops_*`, so use a throwaway server.

Fuzz tests exist for the shell parser, the database detection, the hook input, the manifest format and password redaction, for example `go test -fuzz FuzzParse ./internal/classify`. `OOPS_RANDOM_SEEDS=400 go test -run Random ./internal/store` runs the random change and restore test longer.

## Pull requests

- Keep changes focused, and add a test that fails without your change.
- oopsguard must never make things worse: when in doubt, a hook should let the command run (and say why) rather than block the agent, and a restore should leave a file alone rather than delete it.
- Read [DESIGN.md](DESIGN.md) before changing the store or restore code.

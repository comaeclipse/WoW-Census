# Go continuous integration

`.github/workflows/go-site.yml` checks every push and pull request and supports
manual dispatch. Run names are stable so branch protection can require
`Go checks`; adding the workflow does not configure branch protection.

The runner is Ubuntu 24.04 with the Go version from `go-site/go.mod`. Actions
are pinned by commit and analysis tools by module version. The job has a
read-only repository token, does not retain checkout credentials, and needs
no production secrets, database, or Redis service. It never deploys.

Checks run from `go-site/`:

```sh
go mod download
go mod verify
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go test -count=1 -timeout=5m ./...
go test -race -count=1 -timeout=5m ./...
go build -race ./cmd/...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

Race tests/builds require CGO and a C compiler. CI enables CGO; the Ubuntu
runner supplies the compiler. Race detection covers only executed paths.
These checks do not yet include a PostgreSQL fixture, counter self-tests,
or golden-page comparisons. They cannot establish database or page parity.

## Validation (2026-12-10)

Local Windows Go 1.27.4: Staticcheck, unit tests, vet, module verification,
normal builds of both commands, and govulncheck passed. Hosted Linux CI also
passed race tests and race builds of both commands. This Windows shell has
no C compiler, so race verification runs in CI.

The first hosted pass warned that setup-go v6.1.0 declared Node 20. The action
is now pinned to v7.1.0, which declares Node 24.

Staticcheck v0.8.1 could not decode the toolchain's export data; v0.8.2 works.
The initial 53 findings are resolved: 50 unreachable declarations from older
rendering paths were removed, Redis scanning now uses `ScanIterator.Vals`,
and the skin-color query map is declared without an allocation that both
branches immediately replaced. There are no suppressions or
continue-on-error settings. Tests and security checks still run after an
analysis failure so one failing check does not hide other results.

When updating Go, verify analyzer compatibility and update the pinned tools
in the workflow and these commands together. Vulnerability results use the
current public Go vulnerability database and can change without a code change.

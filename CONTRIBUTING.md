# Contributing to XDCC Core

The library holds pure protocol codecs (package `proto`, M1) and pure safety
policies (package `policy`, M2), ported from Rust to Go in G0. Each later
milestone needs separate owner authorization; see
[the development plan](docs/DEVELOPMENT_PLAN.md). No network, storage, or
transfer behavior exists yet.

Linux is the only supported platform. CI and future milestone acceptance target
Linux; Windows and macOS support is out of scope.

## Setup

Install Go 1.27 or newer. The module has two dependencies:
`golang.org/x/text` (Unicode normalisation tables for filenames) and
`pgregory.net/rapid` (property tests only). Commit `go.sum` so builds resolve
exactly the reviewed dependency graph.

Run from the repository root, as CI does:

```sh
test -z "$(gofmt -l .)"
go mod tidy -diff && go mod verify
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=1 go test -count=1 -race -short ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
go run github.com/google/go-licenses/v2@v2.0.1 check ./... \
  --allowed_licenses=BSD-3-Clause,BSD-2-Clause,MIT,Apache-2.0,MPL-2.0,GPL-3.0,Unicode-3.0
```

Tool versions are pinned in `.github/workflows/ci.yml`; keep the two in step.

## Fuzzing

Fuzz targets are native Go fuzz functions: `FuzzIrcLine`, `FuzzCtcp` and
`FuzzDccMessage` in `proto`, and `FuzzPolicyName`, `FuzzPolicyNet` and
`FuzzPolicyRate` in `policy`. Seeds live in `<package>/testdata/fuzz/<Target>/`
and run as ordinary tests with `go test`. To fuzz one target:

```sh
go test ./proto -run='^$' -fuzz='^FuzzIrcLine$' -fuzztime=60s -parallel=1
```

Use `-parallel=1`: each target fails on over 16 KiB of library allocation for
one input, measured with process-wide heap counters, which parallel workers
would inflate. Targets also fail on a panic, a broken round trip, or a violated
invariant, and the rate target checks that a limiter never grows after
construction. A crash input that `go test -fuzz` saves becomes a seed with a
descriptive name (lowercase ASCII, digits and hyphens) and, where useful, a
named test. Hostile bytes go in the file contents, never the name.

## Golden vectors

`testdata/golden/*.jsonl.gz` hold results of the former Rust implementation,
replayed by each package's `golden_test.go`. They are distilled and can no
longer be regenerated from this tree; [GO_PORT.md](docs/GO_PORT.md) §2 says how
they were made. Do not edit them by hand. A change that alters a golden result
is a behaviour change and needs the same review as one that alters a unit test.

## Change scope

- Keep changes small and tied to an authorized milestone.
- Follow the conventions in [GO_PORT.md](docs/GO_PORT.md) §3: no `unsafe`,
  `reflect` or cgo; no panic on any input; enums as `uint8` constants with
  `String()`; errors as `XxxError{Kind}`; documented zero values.
- Every Go file starts with `// SPDX-License-Identifier: GPL-3.0-or-later`.
- Exported identifiers require doc comments. Treat the API sketches in `docs/`
  as proposals rather than already implemented contracts.
- Add tests appropriate to each behavior and update the affected specification
  and `docs/PROJECT_MEMORY.md`.
- Do not copy reference-client or bot source into this repository. Research
  references are evidence about behavior, not production dependencies.
- Make no bot compatibility or filesystem durability claims without recorded
  test evidence.

## API compatibility

`docs/api/<package>.export` holds the API of each public package (`root` is
the module root; `link/ircclient` would be `link_ircclient`), written by
`apidiff` from the last reviewed state. To see what a branch changes in the
API, run from the repository root:

```sh
go install golang.org/x/exp/cmd/apidiff@v0.0.0-20261214193729-c46b427933ef
mod=$(go list -m)
for pkg in $(go list ./... | grep -v -e '/internal/' -e '/internal$' -e '/tools/'); do
  rel=${pkg#"$mod"}; name=$(echo "${rel#/}" | tr / _); name=${name:-root}
  echo "== $pkg"
  if [ -f "docs/api/$name.export" ]; then apidiff "docs/api/$name.export" "$pkg"
  else echo "new package: no baseline"; fi
done
```

An incompatible change needs a reason in the pull request and, from v1 on, a
new major version ([VERSIONING.md](docs/VERSIONING.md)). CI runs the same
comparison: it reports before v1 and fails from v1. When a release is
tagged, or the owner approves an API change, regenerate the baseline with
`GOFLAGS=-trimpath apidiff -w "docs/api/$name.export" "$pkg"` in the same
loop and commit it. `-trimpath` keeps the checkout's path out of the export
data; the comparison is the same either way.

## Review and licensing

Changes are reviewed before merging. This repository uses GPL-3.0-or-later; see
[LICENSE](LICENSE). No version is tagged yet. Tagging a release requires a
separate release decision.

Report suspected vulnerabilities using [SECURITY.md](SECURITY.md).

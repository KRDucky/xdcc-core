# Versioning policy

This is the versioning policy of the Go module `github.com/KRDucky/xdcc-core`.
It replaces the "Versions" paragraph of `ARCHITECTURE.md` §8.1 as the
reference, and agrees with it.

## Module versions

The module follows [semantic import
versioning](https://go.dev/ref/mod#versions): versions are `vMAJOR.MINOR.PATCH`,
and a major version from 2 on is part of the module path
(`github.com/KRDucky/xdcc-core/v2`), so two majors can be used side by side.

| Version | Meaning |
|---|---|
| `v0.Y.Z` | The API may still change, under the rules for v0 below. |
| `v1.0.0` and later | Go's import compatibility rule applies: a later v1 release builds and behaves as documented for every program that built against an earlier v1 release. |
| `v2.0.0` and later | Needed for any incompatible change after v1, with the path ending in `/v2`. |

The module is at v0. `DEVELOPMENT_PLAN.md` gates the first releases:
`v0.1.0-rc.1` once the owner approves the M10 API, and `v0.1.0` only after
M11's real-world evidence.

## What the API is

The API is every exported identifier of every package outside `internal/`
and `tools/`, with its documented behaviour: the root package `xdcc`, `link`,
`policy`, `proto`, and `link/ircclient` once it exists. `docs/api/` holds its
baseline for `apidiff`.

Not part of the API, and free to change in any release:

- packages under `internal/`, and `tools/`;
- the text of `Error` and `String` methods. Programs compare errors with
  `errors.Is`, `errors.As` and the `Kind` field, never by their text;
- exact default values that are documented as defaults (timeouts, retry
  delays, capacities), within the limits their documentation states;
- unexported fields, and the order of struct fields;
- anything documented as diagnostic, such as `PublicationStage`.

## What counts as a breaking change

A change is **breaking** if a program that used the API as documented no
longer builds, or builds but behaves differently in a way the documentation
promised. This includes:

- removing or renaming an exported identifier, or changing its type or
  signature (everything `apidiff` lists as incompatible);
- changing the zero value's meaning of a type or a field;
- changing the numeric value of an enum constant;
- making a documented guarantee weaker: for example, publishing a file
  before it is durable, emitting `EventFinished` before another event, or
  waiting on the host where the documentation says the library never does;
- a new release that cannot read a partial and sidecar written by an earlier
  release of the same major version. An older release holds a sidecar of a
  newer version as `HeldUnknownVersion` and leaves it in place.

These are **not breaking**, and may come in any minor release, before or
after v1:

- a new package, function, method on a concrete type, or type;
- a new constant of an existing enum type. Host code gives every `switch`
  over a library enum a `default` case;
- a new field in a struct. Host code writes struct literals with field
  names. A new field's zero value keeps the earlier behaviour;
- a new `ErrorKind` for a failure that was reported under another kind;
- a stricter refusal of hostile input, where the earlier behaviour was a
  security defect. The release notes say so.

Adding a method to an exported interface is breaking, because it breaks
other implementations. The API has no exported interface, so no
implementation outside the module depends on one.

## Rules before v1

Go makes no compatibility promise for v0, and `go get -u` moves a program to
a newer v0 minor. The project promises this much:

- **Within a minor release** (for example from `v0.1.0` to `v0.1.3`) nothing
  in the API changes incompatibly. Patch releases fix defects and documentation.
- **A breaking change** waits for the next minor release (`v0.2.0`), is listed
  under "Breaking" in its release notes with the way to migrate, and is
  reported by the `apidiff` check of its pull request.
- The stable core of `ARCHITECTURE.md` §8.1 (`Client`, `Transfer`,
  `PackRequest`, `Config`, the outcome, status and event types, `link`'s host
  side) changes only for a defect or with the owner's approval, even across
  minor releases.

## Rules from v1

Go's import compatibility rule applies. An incompatible change needs a new
major version and module path. CI fails a pull request that changes the API
incompatibly once a v1 tag exists.

## Deprecation

An identifier that should no longer be used gets a paragraph in its doc
comment starting `Deprecated:` that names what to use instead, as Go tooling
recognises. It then:

- before v1, stays for at least one minor release after the one that
  deprecated it, and is removed only in a later minor release, listed as
  breaking;
- from v1, stays until the next major version.

A deprecated identifier keeps working as documented until it is removed.

## Supported Go versions and platforms

- The `go` directive in `go.mod` is the oldest Go release supported. CI tests
  that release with the toolchain version pinned in `.github/workflows/ci.yml`.
- Raising the `go` directive is allowed in a minor release, never in a patch
  release, and is listed in the release notes. The module follows Go's own
  support window: it does not require a Go release newer than the latest
  stable one, and it does not keep supporting one that Go itself no longer
  supports.
- The module builds with `CGO_ENABLED=0` and uses no `unsafe`, `reflect` or
  cgo. That will not change within a major version.
- Linux is the only supported platform (`README.md`).

## Checking compatibility

`docs/api/<package>.export` is export data written by
`golang.org/x/exp/cmd/apidiff`, pinned in `CONTRIBUTING.md` and
`.github/workflows/ci.yml`. CONTRIBUTING gives the command that compares a
branch with it. CI runs the same comparison on every push: before v1 it
reports incompatible changes as a warning, and once a `v1.0.0` or later tag
exists it fails. The baseline is regenerated and committed when a release is
tagged, or when the owner approves an API change. Updating the pinned
`apidiff` version also means regenerating the baseline, because the export
data format belongs to that version.

## Releases and tags

- Releases are annotated git tags on `main`: `vX.Y.Z` for a release, and
  `vX.Y.Z-rc.N` for a release candidate, which carries no compatibility
  promise beyond the release it precedes.
- **Only the owner creates tags and releases.** Contributors and automated
  agents prepare the release notes and the regenerated `docs/api/` baseline in
  a pull request, and never push a tag.
- A release needs CI green on the tagged commit, including the acceptance and
  large-file jobs, and release notes with sections for breaking changes,
  additions, fixes and security.
- A published tag is never moved or deleted. A bad release is followed by a
  new patch release, and Go's `retract` directive in `go.mod` where it must not
  be used.

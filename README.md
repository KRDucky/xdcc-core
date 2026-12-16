# XDCC Core

A Go library for XDCC protocol handling and reliable DCC downloads, written for
use in the Curator media manager and usable on its own.

**Status:** the library moved from Rust to Go in G0, reproducing M1, protocol
codecs, and M2, pure safety policies. Package `proto` parses and encodes IRC,
CTCP, DCC, and XDCC messages as pure byte codecs. Package `policy` decides on
destinations, filenames, limits, and offer rates. M3 adds the internal package
`internal/machine`: the transfer state machines, accounting, and publication
gate as pure functions. M4 adds `internal/sim`, a fake IRC server with
scriptable XDCC bots for testing. M5 adds `internal/store`: confined,
no-overwrite storage with checkpoints, publication and crash recovery. M6 adds
the engine in package `xdcc` and the host boundary in package `link`: active
DCC downloads with retry, cancellation, observation and shutdown, tested
against the simulator. M7 adds resume: interrupted downloads continue after a
disconnect or a process restart, with a host-chosen resume policy, and the
first functional objective's acceptance tests pass against the simulated bots.
M8 adds passive DCC, off by default, and IPv6 for active and passive
transfers. M9 hardens the engine against slow and hostile peers (optional
minimum rate, per-bot retry budget, offer rate limit) and implements
`AllowUnknownSize`, whose downloads end unverified at the partial name, never
published; an env-gated soak test runs transfers with mixed faults for hours.
M10 adds the built-in IRC client, package `link/ircclient` (TLS, SASL,
STS, reconnect), for hosts without an IRC connection of their own; the public API is a draft until the owner reviews it. Results come from unit,
property, fuzz, simulation, and differential tests, so no real-world
compatibility is claimed. See [the G0 report](docs/G0_REPORT.md),
[the M3 report](docs/M3_REPORT.md), [the M4 report](docs/M4_REPORT.md),
[the M5 report](docs/M5_REPORT.md), [the M6 report](docs/M6_REPORT.md),
[the M7 report](docs/M7_REPORT.md), [the M8 report](docs/M8_REPORT.md) and
[the M10 report](docs/M10_REPORT.md).

**Platform support:** Linux only. Windows and macOS are unsupported and are not
tested in CI.

## Use

```sh
go get github.com/KRDucky/xdcc-core
```

The API is pre-1.0 and may change between commits. No version is tagged yet.

## Development

Go 1.27 or newer. From the repository root:

```sh
CGO_ENABLED=0 go test ./...
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for the complete check list.

## Design documents

- [Architecture and proposed API](docs/ARCHITECTURE.md)
- [Protocol research](docs/PROTOCOL_SPEC.md)
- [Compatibility and open questions](docs/COMPATIBILITY.md)
- [Security model](docs/SECURITY.md)
- [Development plan](docs/DEVELOPMENT_PLAN.md)
- [Go port: plan, conventions, differences](docs/GO_PORT.md)
- [Project status and decisions](docs/PROJECT_MEMORY.md)

Implementation authorization covers M0 to M12 and G0. E1 ran on 2026-12-15 (`docs/E1_REPORT.md`).
Publication requires separate authorization.

Licensed under the GNU General Public License, version 3 or (at your option)
any later version ([GPL-3.0-or-later](LICENSE)). Security reporting:
[SECURITY.md](SECURITY.md).

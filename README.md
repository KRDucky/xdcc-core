# XDCC Core and Packwright

Packwright is a download manager for XDCC, with a queue, a web UI and an
[HTTP API](docs/API.md). XDCC Core is the Go library that it is built on.

- **Packwright** (`cmd/packwright`) is new and unreleased. [Run it with
  Docker](docs/DEPLOYMENT.md), or try it against simulated bots:
  `(cd web && npm ci && npm run build) && go run ./tools/demo`. It has been
  tested against those only, never on a public IRC network.
- **XDCC Core** is described below.

## The library

A Go library for XDCC protocol handling and reliable DCC downloads, written for
use in the Curator media manager and usable on its own.

**Status:** milestones M0 to M12 and E1 are done; no release yet. The
library moved from Rust to Go in G0, reproducing M1, protocol codecs, and M2,
pure safety policies. Package `proto` parses and encodes IRC, CTCP, DCC, and
XDCC messages as pure byte codecs. Package `policy` decides on destinations,
filenames, limits, and offer rates. M3 adds the internal package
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
transfers. E1 measured ACK behaviour above 4 GiB against iroffer-dinoex and
WeeChat in isolated containers and set the default ACK width above 4 GiB (8 bytes, D9). M9
hardens the engine against slow and hostile peers (optional minimum rate,
per-bot retry budget, offer rate limit), adds large-file ACK policies and
`AllowUnknownSize`, and passes power-loss replay (L3) on ext4 and xfs; its
soak criterion was met by owner decision on a clean 21-hour run of
`v0.1.0-rc.2`. M10 adds the
built-in IRC client, package `link/ircclient` (TLS, SASL, STS, reconnect), for
hosts without an IRC connection of their own; the owner approved the public
API, and `v0.1.0-rc.1` is tagged on that commit. M11 Tier 1 ran the library
against real senders on a private Docker network: iroffer-dinoex 3.34 and
3.35-dev, WeeChat, irssi, HexChat, KVIrc, and mIRC 7.86 under Wine. M12 found
no evidence of use for TSEND, SSEND or per-bot profiles in that evidence, and
made the wait for a resume's ACCEPT follow a lagging bot. A repository
review followed, then an owner-approved pre-v1 API cleanup, tagged
`v0.1.0-rc.2`.

Compatibility is claimed only for those exact versions in that setup
([COMPATIBILITY.md](docs/COMPATIBILITY.md) §1.1); nothing has been run against
a bot on a public network. Tier 2, a test with the project's own bot on a
public network, is approved by the owner and waits for the network's
permission. Reports: [G0](docs/G0_REPORT.md), [M3](docs/M3_REPORT.md),
[M4](docs/M4_REPORT.md), [M5](docs/M5_REPORT.md), [M6](docs/M6_REPORT.md),
[M7](docs/M7_REPORT.md), [M8](docs/M8_REPORT.md), [E1](docs/E1_REPORT.md),
[M9](docs/M9_REPORT.md), [M10](docs/M10_REPORT.md), [M11](docs/M11_REPORT.md)
and [M12](docs/M12_REPORT.md).

**Platform support:** Linux only. Windows and macOS are unsupported and are not
tested in CI.

## Use

```sh
go get github.com/KRDucky/xdcc-core
```

`v0.1.0-rc.2` is the current release candidate, with the owner-approved API
(its breaking changes from rc.1 are listed in VERSIONING.md). The API is
pre-1.0 ([VERSIONING.md](docs/VERSIONING.md)); v0.1.0 is released only after
the owner approves it.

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

M0 to M12, G0 and E1 were authorised by the owner and are done. Tier 2
public-network tests, the v0.1.0 release and publication each need the
owner's approval.

Licensed under the GNU General Public License, version 3 or (at your option)
any later version ([GPL-3.0-or-later](LICENSE)). Security reporting:
[SECURITY.md](SECURITY.md).

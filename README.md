# XDCC Core

A Rust library for XDCC protocol handling and reliable DCC downloads.

**Status:** M1, protocol codecs, and M2, pure safety policies, are merged.
The library parses and encodes IRC, CTCP, DCC, and XDCC messages as pure byte
codecs, and decides on destinations, filenames, limits, and offer rates. Nothing
uses those decisions yet, and downloads are not implemented. Results come from unit,
property, and fuzz tests, so no real-world compatibility is claimed.

**Platform support:** Linux only. Windows and macOS are unsupported and are not tested in CI.

## Development

Rust 1.88.0, edition 2024. Install [rustup](https://rustup.rs/), then run:

```sh
cargo test --workspace --locked
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for the complete check list.

## Design documents

- [Architecture and proposed API](docs/ARCHITECTURE.md)
- [Protocol research](docs/PROTOCOL_SPEC.md)
- [Compatibility and open questions](docs/COMPATIBILITY.md)
- [Security model](docs/SECURITY.md)
- [Development plan](docs/DEVELOPMENT_PLAN.md)
- [Project status and decisions](docs/PROJECT_MEMORY.md)

Implementation authorization currently covers M0 to M2. Later milestones and
publication require separate authorization.

Licensed under the GNU General Public License, version 3 or (at your option) any later version ([GPL-3.0-or-later](LICENSE)). Security reporting: [SECURITY.md](SECURITY.md).

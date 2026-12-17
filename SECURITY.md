# Security reporting

XDCC Core is a Go library that requests XDCC packs and downloads them over DCC: protocol
codecs, safety policies, confined storage with crash recovery, the transfer engine, and an
optional built-in IRC client. `v0.1.0-rc.1` is a release candidate, not a release; no version
is supported for production use yet.

## Private reports

Report suspected vulnerabilities privately to
[sec.krd.hub@proton.me](mailto:sec.krd.hub@proton.me).
Do not post exploit details, credentials, or sensitive captures in public issues.

Useful report details include the affected commit,
reproduction steps, expected and actual behavior, and a sanitized test case.

This file is the reporting policy. The threat model, the security invariants and the
controls, with the milestone that implemented each, are in
[docs/SECURITY.md](docs/SECURITY.md).

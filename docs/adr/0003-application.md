# ADR 0003: The download application

**Status:** Accepted by owner decision on 2027-01-01.

## Decision

This repository also holds the download application, `cmd/packwright`: a
persistent queue, a versioned HTTP API and a web UI on top of the library. It
is an app of its own, as Weaver is for Usenet. Curator uses it through the API
and doesn't embed the engine.

The application is called **Packwright** (owner decision, 2027-01-01): that is
the name of its program, image and database, and its settings start with
`PACKWRIGHT_`. XDCC Core stays the name of the library, the repository and the
Go module.

- **One module.** The app is in `cmd/` and `internal/`. The library packages
  never import it. The module gains `modernc.org/sqlite` and
  `golang.org/x/crypto`; a program that imports only the library doesn't
  compile them.
- **SQLite**, without cgo, in one file. No database server to run.
- **Server-Sent Events** for live updates: they only go one way, need no
  dependency, and browsers reconnect by themselves. A client reads the state
  after every connect, so a lost event does no harm.
- **React, TypeScript and Vite**, built into the binary with `go:embed`. No
  router, state or component library. The build output isn't committed: a plain
  `go build` has the API and a note in place of the UI.
- **Cookie sign-in for people, one API key for programs.** The key can't read
  or change itself or the password.

## Consequences

- The library runs one transfer per bot at a time, so the app has no setting
  for that.
- `link/ircclient` reports its state only through its log messages. The app
  reads those (`internal/downloads/session.go`), and `TestNetworkStates` fails
  if they change. A state callback in the library would be better, and is an
  API change for the owner to decide.
- `ircclient` has no NickServ command and no way to observe channel text, so
  the app signs in with SASL only and has no view of channels.

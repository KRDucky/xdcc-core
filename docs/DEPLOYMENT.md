# Running the app

```sh
docker compose up -d --build
```

Open `http://<server>:5510` and create the account at once: the first visitor
gets it. Other addresses than those of the local network and Tailscale are
refused, but don't rely on it where the internet can reach the port: Docker
can hide the visitor's address behind its own, for one with IPv6, and so does a
reverse proxy that sends no `X-Forwarded-For`. There is no published image yet.

| Variable | Default | |
|---|---|---|
| `XDCC_LISTEN` | `:5510` | Address of the UI and API |
| `XDCC_CONFIG_DIR` | `/config` | The database |
| `XDCC_INCOMPLETE_DIR` | `/downloads/incomplete` | Unfinished files |
| `XDCC_COMPLETE_DIR` | `/downloads/complete` | Finished files, by category |
| `XDCC_LOG_LEVEL` | `info` | `debug` adds IRC connection detail |
| `XDCC_TRUSTED_PROXIES` | none | Reverse proxies, as addresses or networks (CIDR) |
| `PUID`, `PGID`, `UMASK` | `1000`, `1000`, `002` | Container only: who owns the files |

- **Folders.** Keep both download folders on one mount, so that finishing is a
  rename. On two filesystems the file is copied, which also works.
- **Ports.** Ordinary DCC connects out to the bot and needs no published port,
  also behind NAT. Only passive DCC needs the ports in `compose.yaml`
  published and forwarded, and your public address in Settings.
- **VPN.** With `network_mode: service:<vpn>`, publish 5510 on the VPN
  container. All IRC and DCC traffic then goes through it.
- **Reverse proxy.** Serve it at the root of a host name, pass
  `X-Forwarded-Proto`, and don't buffer `/api/v1/events`. Name the proxy in
  `XDCC_TRUSTED_PROXIES`, such as `172.18.0.0/16`, and have it pass
  `X-Forwarded-For`. Otherwise everyone behind it shares one limit on failed
  sign-ins, and the account can't be created through it.
- **Backup.** Stop the app and copy `/config`. It holds your IRC passwords and
  the API key in the clear, readable by the app's user only.
- **Forgotten password.** Stop the app, then
  `sqlite3 config/xdcc-core.db "DELETE FROM settings WHERE key='password'; DELETE FROM sessions"`.
  The next visitor creates the account again.
- **Updates.** The database migrates itself and can't go back, so back up
  first.

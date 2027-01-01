# HTTP API

The base path is `/api/v1`. [openapi.yaml](../api/openapi.yaml) has every
field; the app serves it at `/api/v1/openapi.yaml`. This page explains how to
use it.

## Access

Send the key from Settings with each request: `X-Api-Key: <key>`, or
`Authorization: Bearer <key>`. The key manages downloads, categories, networks
and settings. It can't show or replace itself, or change the password.

Use HTTPS through a reverse proxy when the key leaves your own network.

Errors have a code for programs and a message for people:

```json
{"error": {"code": "conflict", "message": "The same pack is already in the queue"}}
```

## Adding a download

```sh
curl -H "X-Api-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"network": "Rizon", "channel": "#packs", "bot": "SomeBot", "pack": 12, "category": "Anime", "ref": "curator-8812"}' \
  http://localhost:5510/api/v1/downloads
```

Adding is safe to repeat. Put your own ID in `ref`: if the answer got lost,
send the same request again and you get the same download, with
`"existed": true`. This holds until the download is removed. Without a `ref`,
only a pack that is still on its way is recognised.

## Following it

`GET /downloads?ids=a,b,c` returns the named downloads and leaves out those
that no longer exist.

| Status | Meaning |
|---|---|
| `queued` | In this app's queue |
| `waiting_network`, `waiting_channel` | The IRC network or channel isn't ready. With `needs_attention`, it won't be until someone acts |
| `requesting`, `awaiting_offer` | The bot was asked, or is about to be |
| `bot_queued` | In the bot's queue; `bot_queue_position` if the bot says |
| `negotiating`, `connecting`, `downloading` | The transfer |
| `finalizing` | The file is complete, and being checked and moved |
| `retrying` | An attempt failed; another follows by itself |
| `paused` | Until resumed |
| `completed` | The file is at `full_path` |
| `failed` | Final until resumed. `error` is the code, `reason` the words |
| `cancelled` | By a user |

Treat a status you don't know as unfinished.

A file appears in the completed folder only once it is whole. `integrity` says
how it was checked: `size` means that only its length is known to be right.
DCC neither encrypts nor authenticates, so a file's content is as trustworthy
as the bot.

Error codes include `bot_denied`, `invalid_pack`, `no_answer`,
`refused_by_policy`, `connect_failed`, `stalled`, `interrupted`,
`size_mismatch`, `checksum_mismatch`, `disk_full`, `storage`, `move_failed`,
`bot_queue_full`, `bot_queue_timeout` and `internal`.

## Live updates

`GET /events` is a Server-Sent Events stream. Read the state when `hello`
arrives, and again after each reconnect; then apply the events. Polling
`GET /downloads?ids=` every few seconds is fine too.

## Finishing

`DELETE /downloads/{id}` takes a download off the list and keeps a completed
file. `?delete_files=true` deletes it too. An unfinished file is always
deleted.

## Compatibility

Within `/api/v1`, fields, statuses and error codes may be added. Nothing is
removed or changes its meaning without a new version. Until the app's first
release, this is the intent and not yet a promise.

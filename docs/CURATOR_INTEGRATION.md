# Using Packwright from Curator

Curator decides what to get. Packwright gets it. Neither reads the other's
database. Curator's side isn't written yet; this maps its download-client
interface (`internal/downloadclient`) to the [API](API.md).

| Curator | Packwright |
|---|---|
| `version` | `GET /system`: check `name` and `api_version` |
| `categories`, `ready` | `GET /categories`; `PUT /categories/{name}` if it is missing |
| `folder` | `complete_dir` in `GET /system` |
| `add` | `POST /downloads` with Curator's own ID as `ref` |
| `items` | `GET /downloads?ids=` |
| `remove` | `DELETE /downloads/{id}?delete_files=` |

States: `completed`, `failed` and `paused` are the same. `downloading` is
Downloading and `finalizing` is Processing. `cancelled` is Failed. A waiting
download with `needs_attention` is Blocked. Everything else is Queued, with
`reason` and `bot_queue_position` to show.

`failed` is the release's fault for `invalid_pack`, `checksum_mismatch` and
`size_mismatch`. For most other codes the same pack may work later, or from
another bot.

Curator needs: an `xdcc` protocol (its database allows `usenet` and `torrent`
today), and a release that names a network, channel, bot and pack. Finding
packs is Curator's job: this app has no search.

Both containers should mount the download folder at the same path. Otherwise
Curator has to translate `full_path`.

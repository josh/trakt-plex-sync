# trakt-plex-sync

While [Trakt VIP](https://trakt.tv/vip) and [Plex Pass](https://trakt.tv/a/plex-pass) have [a cool feature to record Plex watches to Trakt](https://blog.trakt.tv/plex-scrobbler-52db9b016ead), there isn't an easy way to sync other watch history back to Plex. This little script does just that.

## Usage

```sh
go install github.com/josh/trakt-plex-sync@latest
TRAKT_CLIENT_ID=... \
  TRAKT_ACCESS_TOKEN=... \
  PLEX_SERVER_NAME=... \
  PLEX_TOKEN=... \
  trakt-plex-sync --dry-run
```

Each run marks Plex movies and episodes watched or unwatched to match Trakt, so run it on a schedule, such as a cron job.

## Configuration

| Environment variable | Flag | Description |
| --- | --- | --- |
| `TRAKT_CLIENT_ID` | `-trakt-client-id` | Trakt OAuth client ID. |
| `TRAKT_ACCESS_TOKEN` | `-trakt-access-token` | Trakt API access token. Trakt access tokens expire, so keep it refreshed. |
| `TRAKT_API_URL` | `-trakt-api-url` | Trakt API base URL. Defaults to `https://api.trakt.tv`. |
| `PLEX_SERVER_NAME` | `-plex-server-name` | Plex server name, looked up on plex.tv. |
| `PLEX_TOKEN` | `-plex-token` | Plex account token. |
| `PLEX_USERNAME` | `-plex-username` | Plex email or username, used with `PLEX_PASSWORD` instead of `PLEX_TOKEN`. |
| `PLEX_PASSWORD` | `-plex-password` | Plex password. |
| `PLEX_SERVER_URL` | `-plex-server-url` | Plex server base URL, skipping the plex.tv lookup. |
| `DRY_RUN` | `-dry-run`, `-n` | Show what would change without changing anything. |
| `VERBOSE` | `-verbose`, `-v` | Enable verbose logging. |
| | `-version`, `-V` | Print the version. |

## Custom API endpoints

Both APIs can be pointed at an authenticating proxy that adds credentials to each request, so the job itself never holds them.

| Environment variable | Default | Proxy must add |
| --- | --- | --- |
| `TRAKT_API_URL` | `https://api.trakt.tv` | `trakt-api-key: <client id>` and `Authorization: Bearer <access token>` |
| `PLEX_SERVER_URL` | unset, the server is looked up on plex.tv by name | `X-Plex-Token: <token>` |

When `TRAKT_API_URL` points somewhere other than the default, `TRAKT_CLIENT_ID` and `TRAKT_ACCESS_TOKEN` become optional, and refreshing the access token is the proxy's job.

When `PLEX_SERVER_URL` is set, the plex.tv lookup is skipped, so `PLEX_SERVER_NAME`, `PLEX_USERNAME` and `PLEX_PASSWORD` are unused and `PLEX_TOKEN` becomes optional. Point it at the server itself (or a proxy in front of it), not at plex.tv.

Any token that is set is still sent, so the two approaches can be mixed, such as a proxy for Plex with tokens for Trakt.

```sh
TRAKT_API_URL=http://trakt-proxy.example \
  PLEX_SERVER_URL=http://plex-proxy.example \
  trakt-plex-sync --dry-run
```

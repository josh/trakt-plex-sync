# trakt-plex-sync

While [Trakt VIP](https://trakt.tv/vip) and [Plex Pass](https://trakt.tv/a/plex-pass) have [a cool feature to record Plex watches to Trakt](https://blog.trakt.tv/plex-scrobbler-52db9b016ead), there isn't an easy way to sync other watch history back to Plex. This little script does just that.

## Setup

Design to run via GitHub Actions. To get started, Fork this repository.

Then set a bunch of Repository secrets for the following:

- `TRAKT_CLIENT_ID`: Trakt OAuth Client ID
- `TRAKT_CLIENT_SECRET`: Trakt OAuth Client Secret
- `TRAKT_ACCESS_TOKEN`: Initial Trakt API access token
- `TRAKT_REFRESH_TOKEN`: Initial Trakt API refresh token
- `GH_TOKEN`: Needs permission to update "Repository secrets" to keep `TRAKT_ACCESS_TOKEN`: refreshed
- `PLEX_USERNAME`: Plex email or username
- `PLEX_PASSWORD`: Plex password
- `PLEX_SERVER`: Plex server name
- `PLEX_TOKEN`: Plex account token, used instead of `PLEX_USERNAME` and `PLEX_PASSWORD` when set

## Custom API endpoints

Both APIs can be pointed at an authenticating proxy that adds credentials to each request, so the job itself never holds them.

| Environment variable | Flag | Default | Proxy must add |
| --- | --- | --- | --- |
| `TRAKT_API_URL` | `-trakt-api-url` | `https://api.trakt.tv` | `trakt-api-key: <client id>` and `Authorization: Bearer <access token>` |
| `PLEX_SERVER_URL` | `-plex-server-url` | unset, the server is looked up on plex.tv by name | `X-Plex-Token: <token>` |

When `TRAKT_API_URL` points somewhere other than the default, `TRAKT_CLIENT_ID` and `TRAKT_ACCESS_TOKEN` become optional. The Trakt workflow that refreshes the access token is only needed when using Trakt tokens directly.

When `PLEX_SERVER_URL` is set, the plex.tv lookup is skipped, so `PLEX_SERVER_NAME`, `PLEX_USERNAME` and `PLEX_PASSWORD` are unused and `PLEX_TOKEN` becomes optional. Point it at the server itself (or a proxy in front of it), not at plex.tv.

Any token that is set is still sent, so the two approaches can be mixed, such as a proxy for Plex with tokens for Trakt.

The GitHub Actions workflow maps the `PLEX_SERVER` secret to the `PLEX_SERVER_NAME` environment variable. To run it elsewhere:

```sh
go install github.com/josh/trakt-plex-sync@latest
TRAKT_API_URL=http://trakt-proxy.example \
  PLEX_SERVER_URL=http://plex-proxy.example \
  trakt-plex-sync --dry-run
```

Other flags: `-dry-run`/`-n` (env `DRY_RUN`) to show changes without making them, `-v` for verbose logging, `-version`/`-V` to print the version.

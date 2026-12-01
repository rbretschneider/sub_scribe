# sub_scribe

A lightweight, self-hosted YouTube archiver that syncs to Plex, Jellyfin, and
Kodi. It tracks channels and playlists, downloads new uploads automatically with
`yt-dlp`, saves one-off videos from a pasted link, names files exactly how your
media server wants them, and serves every source as a podcast RSS feed — all
from a single ~20 MB static binary that idles around 30 MB of RAM.

It is a ground-up redesign of the ideas in
[pinchflat](https://github.com/kieraneglin/pinchflat), rebuilt in Go around two
principles:

1. **Adding a source is instant.** The UI never waits on `yt-dlp`. Adding a
   channel writes one row and returns; every slow scan and download runs in a
   background worker pool. Performance stays flat whether you track 1 channel or
   50.
2. **Connecting your YouTube account is trivial.** Drag one file onto the page;
   the app validates it, tells you who you're signed in as and when it expires,
   and warns you *before* it lapses. No terminal, no config files, ever.

## Installation

Prebuilt images are published to the GitHub Container Registry for `linux/amd64`
and `linux/arm64`, so the same command works on a normal server and on a
Raspberry Pi.

| Tag | What it tracks |
| --- | --- |
| `latest` | the tip of `main` |
| `1.2.3` | an exact release |
| `1.2` / `1` | the newest patch / minor of that line |

### Option 1 — Docker Compose (recommended)

Compose is the easier route because it also runs the optional PO-token provider,
which lets most videos download **without** needing your YouTube cookies.

```bash
curl -O https://raw.githubusercontent.com/rbretschneider/sub_scribe/main/docker-compose.yml
# edit the ./media line to point at your Plex/Jellyfin library, then:
docker compose up -d
```

### Option 2 — a single container

```bash
docker run -d \
  --name sub_scribe \
  -p 8080:8080 \
  -v sub_scribe_config:/config \
  -v /path/to/your/media:/media \
  --restart unless-stopped \
  ghcr.io/rbretschneider/sub_scribe:latest
```

Mind the two volumes — they are deliberately different kinds, and
[Storage](#storage) explains why:

- **`/config`** is a *named volume*. It holds the database, your cookies, and
  generated feeds.
- **`/media`** is a *bind mount* to a real folder on your disk. These are the
  video files, and this is the path you point Plex or Jellyfin at.

### First run

Open <http://localhost:8080>. A default "1080p, Plex layout" profile is created
for you, so you can add a channel immediately: paste a channel or playlist URL,
choose how far back to download, and save. The scan starts in the background and
the **Jobs** screen shows it working.

For a single video rather than a whole channel, use **Save a video** in the top
bar: paste any watch, `youtu.be`, or Shorts link and it downloads immediately,
landing in a "One-off downloads" show with the same naming, artwork, and
metadata as everything else.

Files are named the way media servers expect, for example:

```
Computerphile/tvshow.nfo
Computerphile/poster.jpg
Computerphile/fanart.jpg
Computerphile/Season 2026/Season2026.jpg
Computerphile/Season 2026/s2026e071601 - GPS Hidden Messages.mkv
Computerphile/Season 2026/s2026e071601 - GPS Hidden Messages.jpg
Computerphile/Season 2026/s2026e071601 - GPS Hidden Messages.nfo
```

`s2026e071601` is season-by-year, episode-by-upload-date, plus a two-digit index
so two videos posted on the same day get distinct episode numbers.

`tvshow.nfo` names the series, and each episode's `.nfo` carries its title, plot,
air date, runtime, and its season and episode numbers — taken from the filename,
so the two can never disagree. The plot ends with the video's original YouTube
link, so sharing or re-visiting the source is one click from inside Plex.

`poster.jpg` is the channel's avatar and `fanart.jpg` its banner, downloaded once
per channel. Each season folder gets the same poster under the name Plex reads
(`Season2026.jpg`), because a media server shows a grey placeholder for any
season it has no image for. Per-episode `.jpg` thumbnails come from the video
itself.

### Pointing a media server at it

Add the media folder as a **TV Shows** library, ideally its own library rather
than mixed in with real TV. Each channel becomes a show and each year a season.

#### Plex

Set the library's agent to **Plex NFO Series**:

- Library → *⋯* → **Manage Library** → **Edit** → **Advanced**
- **Agent: Plex NFO Series**
- Scanner: **Plex Series Scanner** (the default; leave it)

This requires **Plex Media Server 1.43.1 or newer**, which is where Plex gained a
native NFO agent. It reads the sidecars above, so you get the real video titles,
descriptions, and upload dates.

Change the agent before doing anything else, because the alternatives do not
work and it is worth knowing why:

- The **default online agent** matches your *folder name* against a TV database
  and uses whatever comes back. A channel called "Channel 5 with Andrew
  Callaghan" gets confidently identified as the 2011 anime *A-Channel*, complete
  with its poster. No filename can prevent this — the agent never reads them.
- **Personal Media Shows** does no online lookup, so it fixes that, but [Plex
  documents](https://support.plex.tv/articles/200265256-naming-home-series-media/)
  that it names episodes `Episode 1`, `Episode 2` … and that any additional
  information in the filename is ignored. Correct season and episode numbers,
  every title thrown away.

After switching, run **Manage Library → Refresh All Metadata**. A plain scan only
looks for new files; it will not revisit items the old agent already matched. If
a show keeps its wrong identity, open it and use *⋯* → **Fix Match** →
**Unmatch**, then refresh again.

The NFO agent does no online lookup at all, which is the point — but it also
means nothing fetches artwork for you. sub_scribe writes the images itself
(`poster.jpg`, `fanart.jpg`, and a per-season poster), and Plex prefers local
image files over anything else, so shows and seasons get the channel's own
branding instead of a grey placeholder. Existing libraries are backfilled at
startup; the images appear in Plex after the next refresh.

#### Jellyfin, Emby and Kodi

Nothing to configure. They read `.nfo` sidecars natively.

### Podcast feeds

Every source is also a podcast: subscribe to
`http://<host>:<port>/feeds/<source id>` in any podcast app and each archived
video arrives as an episode. The exact address is shown on the source's page,
and the feed appears after the source's first download. A source with description
cleanup on can get an empty feed file sooner, at startup or after a settings
change, and it lists no episodes until a download finishes. An **audio-only media
profile** turns a channel into a true listening feed.

If you've enabled a login (basic auth or SSO), the feeds sit behind it too.
Each source's page shows a **tokenized feed URL** (`/feeds/<id>?t=<token>`)
that authorizes the feed on its own — podcast apps can't complete a browser
login, so the address is the key. Treat it like a password. Basic-auth
credentials (`http://user:pass@host` form) keep working as well.

### Cleaning up descriptions

YouTube descriptions often carry text that has nothing to do with the video:
sponsor reads with promo codes, merch and social links, a disclaimer pasted on
every upload. Each source has a **Clean up descriptions** setting, **Off by
default**. With it Off, the episode `.nfo` plot and the podcast feed are exactly
what they were before.

With it **On**, whole paragraphs (text separated by a blank line) are removed
from what is written, by three layers:

1. **Repeated in the channel.** A paragraph is removed when, ignoring letter
   case and spacing, it appears in at least half of the stored descriptions from
   the same channel (uploader), and at least 5 descriptions from that channel are
   stored. It is counted across the whole library, not per source, and includes
   every stored description from that channel, downloaded or not. Only descriptions
   that yt-dlp reported and sub_scribe stored are counted, so a young archive has
   less to go on.
2. **Sponsor rule (English only).** A paragraph is removed when it holds both a
   sponsor phrase ("sponsored by", "brought to you by", "#ad", ...) and a link or
   a promo phrase ("use code", "% off", ...). A paragraph with only one is kept.
3. **Your patterns.** Under **Remove paragraphs matching**, add Go regular
   expressions, one per line; a paragraph matching any is removed. Matching
   ignores letter case unless the pattern starts with `(?-i)`. Limits: at most 20
   patterns, each at most 500 bytes, repeat counts up to 100, and an overall
   complexity cap. A pattern that breaks a limit is refused with a message.

When more than one layer matches a paragraph, its label names the first that
applies, in this order: your pattern, repetition, then the sponsor rule.

Chapter lists (lines starting with a time such as `0:00`) are never removed by
layers 1 and 2. If every paragraph would be removed, the original description is
kept. The original is always stored unchanged, so turning cleanup Off restores it
everywhere. Only the `.nfo` plot and, for sources with cleanup On, a new
`<description>` on each feed item change; descriptions embedded in the media
files are untouched. The video's page shows the cleaned text and each removed
paragraph with its reason, even for sources where cleanup is Off.

Changing the setting or the patterns queues a background job that rewrites the
affected `.nfo` files and the feed (no downloads), and the same pass runs at
every start; files whose content would not change are left alone. Ask your media
server to refresh metadata to pick the changes up.

Known limit: cleanup works on whole paragraphs, so sponsor text mixed into a
paragraph of real content is kept. The sponsor phrase list is a heuristic and
will miss some reads.

### Single sign-on (OIDC)

sub_scribe can hand its login to your identity provider (authentik, Keycloak,
Pocket ID, …). Dormant until all three variables are set:

```yaml
SUBSCRIBE_OIDC_ISSUER_URL: "https://auth.example.com/application/o/sub-scribe/"
SUBSCRIBE_OIDC_CLIENT_ID: "sub_scribe"
SUBSCRIBE_OIDC_CLIENT_SECRET: "…"
# SUBSCRIBE_OIDC_BUTTON_LABEL: "Sign in with authentik"   # optional
```

The model is **trust the IdP**: sub_scribe is a single-operator app with no
user table, so *any* identity your provider authenticates and authorizes for
the application gets in. Restricting who that is — an authentik group binding
on the application, for example — is done at the provider, and you should set
one up before exposing the app. Endpoints come from issuer discovery; register
the exact redirect URI `https://<your host>/auth/oidc/callback` at the IdP.

Browsers get a login page and a session cookie (7 days, signed with a secret
the app generates and keeps in its database — nothing extra to configure).
Basic auth may stay enabled alongside SSO for scripts and feed readers, and
podcast apps use the tokenized feed URLs above.

### MCP server

sub_scribe can serve the [Model Context Protocol](https://modelcontextprotocol.io),
so an AI assistant (Claude Code, Claude Desktop, anything MCP-capable) can manage
the archive with tool calls: search the library, inspect the queue and a job's
yt-dlp logs, save a one-off video (with profile routing), add a channel or
playlist, trigger scans, retry failures, and delete a source.

Off by default. Enable it by setting a secret:

```yaml
environment:
  SUBSCRIBE_MCP_TOKEN: "some-long-random-string"
```

then point your client at the endpoint:

```bash
claude mcp add --transport http sub_scribe http://your-host:8080/mcp \
  --header "Authorization: Bearer some-long-random-string"
```

The endpoint has its own bearer token because MCP clients cannot complete a
browser login; it works the same whether or not the UI login is enabled. The
only destructive tool is `delete_source`, which keeps the downloaded files
unless explicitly told otherwise — same contract as the UI.

### Filing real movies and shows into other Plex libraries

Sometimes what's on YouTube is a real, IMDb-documented film or series that
belongs in your Movies or TV library, not the YouTube archive. A **media
profile** can have its own **Download folder**, which routes everything
downloaded under that profile into a separately mounted library:

1. Mount the target library in `docker-compose.yml`
   (e.g. `/mnt/your/Movies:/movies`) and `docker compose up -d`.
2. Create a profile for it — for movies:
   - **Download folder**: `/movies`
   - **Output path template**: `{{ title }} ({{ upload_year }})/{{ title }} ({{ upload_year }})`
   - **Sidecar metadata**: *movie*
3. Use it:
   - **A single film**: **Save a video**, paste the link, and pick the movies
     profile under *Save as*. It downloads straight into `/movies`, named and
     tagged as a movie.
   - **A whole series that exists as a playlist**: **Add source** → playlist,
     and choose a "TV" profile whose download folder is your TV library (keep
     *episode* metadata and the season/episode template for that one).

Everything else about the app applies unchanged — pacing, retries, sidecars,
the library screens. The upload year is YouTube's, which may differ from a
film's release year; Plex's movie agent matches by title, and you can always
Fix Match.

### Upgrading

```bash
docker compose pull && docker compose up -d      # compose
docker pull ghcr.io/rbretschneider/sub_scribe:latest   # single container
```

Schema migrations run automatically at startup, and anything already on disk is
re-adopted, so upgrading never loses your archive.

`yt-dlp` also updates itself at every startup (`SUBSCRIBE_YTDLP_AUTO_UPDATE`
turns this off), so when YouTube changes something and downloads start failing,
restarting the container is usually the whole fix — no new image required.

Metadata sidecars and podcast feeds are also brought up to date in the background
on every start, so an archive downloaded by an older version gets whatever the
current one writes without being re-downloaded. Files are only rewritten when
their content would actually change. When that happens, tell your media server to
refresh its metadata — it has no reason to re-read a file it already scanned. Watch
for:

```
INFO brought metadata sidecars up to date files=11
```

Media files themselves are never moved without being asked; that is what the
**Fix file names** button on a source is for.

### Building it yourself

```bash
git clone https://github.com/rbretschneider/sub_scribe.git
cd sub_scribe
docker build -t sub_scribe .
```

## Storage

**`/config` must be a Docker named volume, not a host bind mount.** Docker
Desktop shares host folders over 9p/virtiofs, and those filesystems do not
honour `fsync` ordering. SQLite's durability guarantees rest entirely on that
contract. When it is broken, an abrupt stop can leave a database that passes
`PRAGMA integrity_check` while committed rows have silently vanished — in
practice, a few hundred queued videos disappear and the queue fills with tasks
pointing at media that no longer exists. sub_scribe logs a prominent warning at
startup if it detects the database on such a filesystem.

`/media` is a bind mount on purpose — those are the files you want on your own
disk. In-progress downloads are written to `SUBSCRIBE_TEMP_DIR` on the
container's own filesystem and only the finished file is moved to `/media`, so
the partial-file renames that these mounts handle badly never touch it.

To back up the config volume:

```bash
docker run --rm -v sub_scribe_config:/c -v "$PWD:/out" alpine \
  tar czf /out/sub_scribe-config.tgz -C /c .
```

## Connecting your YouTube account (the cookies / "token")

You only need this for **age-restricted** or **private/members** videos. Most
content downloads without it.

YouTube blocks downloaders from those videos unless you prove you're a real,
logged-in person. That proof is a small file — `cookies.txt` — exported from a
browser where you're signed in. Here's the whole process:

1. In **sub_scribe → Account**, click through to install the recommended browser
   cookie-export extension (a one-time install).
2. Go to YouTube (signed in), click the extension, and **Export** — a
   `cookies.txt` file lands in your Downloads.
3. **Drag that file onto the Account page.**

That's it. The app immediately tells you `✅ Connected — expires in N days`, or,
if you exported while logged out, exactly what went wrong. A badge on the
dashboard warns you a week before the login expires, so downloads never silently
stop.

> Cookies are stored at `/config/cookies.txt` with `0600` permissions and are
> never logged or shown. Per source, you can set cookie use to **Disabled**,
> **When needed** (recommended — only retries with cookies on an
> age-restriction error), or **All operations**.

### Skip cookies for most videos (optional PO-token provider)

YouTube increasingly wants a "proof of origin" (PO) token even for public videos.
sub_scribe can talk to a small **PO-token provider** so yt-dlp fetches most
content **without any cookies at all** — cookies then only matter for
age-restricted/private videos.

The provider runs as its own tiny container so the sub_scribe image stays small.
The easiest way to enable it is Docker Compose:

```bash
docker compose up -d   # starts sub_scribe + the pot-provider container
```

That's it — `docker-compose.yml` wires `SUBSCRIBE_POT_PROVIDER_URL` to the
provider automatically. If you run sub_scribe as a lone container instead, it
simply falls back to cookies. To point at a provider you host yourself, set
`SUBSCRIBE_POT_PROVIDER_URL=http://your-provider:4416`.

## Pacing

sub_scribe deliberately throttles itself, and this is on by default.

The reason is your account. Uploading cookies means every request YouTube sees
is signed in as you, and a signed-in client that pulls video after video with no
pause looks like exactly what it is. The penalty for that is not a failed
download, it is the account — and replacing a Google account now means handing
over a phone number, which is not something to lose casually.

**Out of the box it downloads roughly one video every ten minutes.** That is a
deliberate choice, not a limitation. Nothing here is urgent: an archiver that
quietly collects a channel over a day is doing its job, while one that empties a
channel in ten minutes is doing its job in the most conspicuous way available.

Four settings, all in the table below:

- **`SUBSCRIBE_DOWNLOAD_DELAY_MIN_SECONDS`/`_MAX_SECONDS`** are the interval
  between the start of one download and the next, picked at random from that
  range each time. Randomised on purpose: a perfectly regular gap is itself a
  signature.
- **`SUBSCRIBE_REQUEST_DELAY_SECONDS`** pauses between individual HTTP requests
  within one yt-dlp run. Most traffic is metadata lookups rather than downloads,
  so this is the one that covers the bulk of it.
- **`SUBSCRIBE_CALL_GAP_SECONDS`** is a floor on how close together two yt-dlp
  processes may start, so several workers cannot fire at the same instant.
- **`SUBSCRIBE_RATE_LIMIT`** caps download bandwidth (`4M`, `500K`). Off by
  default.

Set any of them to `0` to turn that measure off.

Waiting for a turn happens **in the queue, not in a worker**. A download that is
not due yet is put back with a later start time and says so on its job page, so
indexing, feed generation, and anything you click keep running normally while the
archive fills in slowly in the background. Nothing is blocked behind a ten-minute
pause, and the wait survives a restart.

This applies only to items actually being downloaded. Discarding a back
catalogue — hundreds of videos rejected for being outside a source's date window
— is not paced, because there is nothing being fetched to pace.

The resolved settings are logged at startup, so a run that feels slow can be
identified as deliberate restraint rather than a problem:

```
INFO provider pacing request_delay=2s download_every=8m0s–12m0s call_gap=5s rate_limit=unlimited
```

Anything you pass yourself through a media profile's extra yt-dlp arguments wins
over these, since yt-dlp takes the last occurrence of a flag.

If YouTube rate-limits or bot-checks anyway (an HTTP 429, or the "confirm you're
not a bot" page), sub_scribe notices and **stands down for 45 minutes** rather
than retrying into it — the wait shows on the job's page, no retry attempts are
spent, and the queue resumes on its own.

## Configuration

All configuration is via environment variables (sensible defaults shown):

| Variable | Default | Purpose |
|---|---|---|
| `SUBSCRIBE_DATA_DIR` | `/config` | Database, cookies, and feeds |
| `SUBSCRIBE_MEDIA_DIR` | `/media` | Where finished downloads are written |
| `SUBSCRIBE_TEMP_DIR` | `/var/tmp/sub_scribe` | Scratch space for in-progress downloads (see [Storage](#storage)) |
| `SUBSCRIBE_DB_PATH` | `<data>/sub_scribe.db` | SQLite database file |
| `SUBSCRIBE_COOKIES_PATH` | `<data>/cookies.txt` | YouTube cookie file |
| `SUBSCRIBE_FEED_DIR` | `<data>/feeds` | Generated RSS feeds, served at `/feeds/<source id>` |
| `SUBSCRIBE_PORT` | `8080` | HTTP port |
| `SUBSCRIBE_WORKERS` | `2` | Concurrent background workers |
| `SUBSCRIBE_JOB_RETENTION_DAYS` | `14` | How long finished jobs stay on the Jobs screen; `0` keeps them forever |
| `SUBSCRIBE_YTDLP_PATH` | `yt-dlp` | Path to the yt-dlp binary |
| `SUBSCRIBE_YTDLP_AUTO_UPDATE` | `true` | Update yt-dlp at every startup, so a restart fixes YouTube breakage; `false` disables |
| `SUBSCRIBE_USERNAME` / `SUBSCRIBE_PASSWORD` | *(none)* | Set both to require a login (HTTP basic auth) on the whole UI — do this before exposing it beyond your LAN |
| `SUBSCRIBE_MCP_TOKEN` | *(none)* | Set to enable the [MCP server](#mcp-server) at `/mcp`, with this value as its bearer token |
| `SUBSCRIBE_OIDC_ISSUER_URL` / `SUBSCRIBE_OIDC_CLIENT_ID` / `SUBSCRIBE_OIDC_CLIENT_SECRET` | *(none)* | Set all three to enable single sign-on via your OpenID Connect provider (see [Single sign-on](#single-sign-on-oidc)) |
| `SUBSCRIBE_OIDC_BUTTON_LABEL` | `Sign in with SSO` | The login page's button text |
| `SUBSCRIBE_APPRISE_BINARY` | `apprise` | Path to Apprise (notifications) |
| `SUBSCRIBE_APPRISE_URLS` | *(none)* | Comma-separated Apprise URLs |
| `SUBSCRIBE_POT_PROVIDER_URL` | *(none)* | Base URL of a PO-token provider (skip cookies for most videos) |
| `SUBSCRIBE_REQUEST_DELAY_SECONDS` | `2` | Pause between HTTP requests (see [Pacing](#pacing)); `0` disables |
| `SUBSCRIBE_DOWNLOAD_DELAY_MIN_SECONDS` | `480` | Lower bound of the random interval between downloads |
| `SUBSCRIBE_DOWNLOAD_DELAY_MAX_SECONDS` | `720` | Upper bound of that interval |
| `SUBSCRIBE_CALL_GAP_SECONDS` | `5` | Minimum spacing between yt-dlp launches, across all workers |
| `SUBSCRIBE_RATE_LIMIT` | *(unlimited)* | Download bandwidth cap in yt-dlp notation, e.g. `4M` or `500K` |
| `SUBSCRIBE_VHX_HOST` / `SUBSCRIBE_VHX_EMAIL` / `SUBSCRIBE_VHX_PASSWORD` | *(none)* | Set all three to archive a VHX-backed (Vimeo OTT) subscription site you pay for (see [VHX sites](#vhx--vimeo-ott-sites)) |

## VHX / Vimeo OTT sites

Some creators publish subscriber-only content on their own VHX-backed
(Vimeo OTT) site — EWU Plus (`www.ewuplus.com`) is one. sub_scribe can archive
such a site's collections alongside your YouTube sources:

1. Configure the site and your login via `SUBSCRIBE_VHX_HOST`,
   `SUBSCRIBE_VHX_EMAIL`, and `SUBSCRIBE_VHX_PASSWORD`. The password is used
   only to sign in; what is stored on disk is the session cookie it earns
   (`<data>/vhx_<host>_cookies.txt`), and sub_scribe signs in again by itself
   whenever the site stops honoring it.
2. Add a source whose URL is a collection page on the site (for example
   `https://www.ewuplus.com/ewu-plus-exclusive`) with the type
   **VHX / Vimeo OTT collection**.

Episodes are named from the air date the site encodes in each video's URL slug
(`110326-...` aired 2026-11-03), so the default Plex/Jellyfin season layout
works unchanged. Indexing scrapes the public catalog pages and needs no login;
only downloads use the signed-in session, and they ride yt-dlp's `vhx:embed`
extractor. This only works for sites that do not enable DRM, and only for an
account in good standing — keep the archive for personal use.

## Naming templates

A media profile's output template maps each video's metadata to a path. The
default is:

```
{{ source_name }}/Season {{ upload_year }}/{{ season_episode }} - {{ title }}
```

| Variable | Example | Notes |
|---|---|---|
| `source_name` | `Computerphile` | The channel, as named in sub_scribe |
| `uploader` | `Computerphile` | As reported by the provider |
| `title` | `GPS Hidden Messages` | |
| `id` | `2Q6OvYjOJi0` | The provider's video id |
| `upload_date` | `2026-07-16` | |
| `upload_year` | `2026` | |
| `season_episode` | `s2026e071601` | Season by year, episode by date + same-day index |
| `season` | `S2026` | |
| `episode` | `20260716` | |
| `upload_mmdd` | `0716` | |

Keep `season_episode` in the filename unless you have a specific reason not to.
It is what a media server parses to place an episode, and a layout without it
(a plain date, say) leaves the server guessing — which is where invented titles
like `Episode 04-22` come from.

If you change the template later, existing files stay where they are. The source
page has a **Fix file names** button that moves them, with their sidecars, into
the layout the current template describes. It never overwrites an existing file:
anything whose destination is occupied is reported rather than replaced.

Every value is sanitized for cross-platform filesystem safety (Windows/SMB-safe),
so titles like `AC/DC` never create stray folders and templates can never escape
the media root.

## Features

- Automatic tracking of channels and playlists, re-scanned on a schedule
- Instant add — background indexing and downloading via a durable task queue
- **Save a video**: paste any single-video link and it downloads into the
  archive immediately, named and tagged like everything else
- Media profiles control the how of every download: quality selection, video or
  audio-only, subtitles (chosen languages, optionally embedded), embedded
  metadata and thumbnails, periodic re-download to pick up quality upgrades,
  custom yt-dlp arguments, and a post-download script hook
- Per-source rules: upload-date cutoff, title regex filter, Shorts and
  livestream inclusion/exclusion
- Library search, plus filtering by status and by source; every source's page
  lists its videos with live status
- **Retry all failed** on a source requeues every failed download in one click
- Plex/Jellyfin/Kodi `.nfo` metadata sidecars, per episode and per series
  (`tvshow.nfo`), kept up to date automatically as sub_scribe changes
- Channel artwork on disk — series poster, backdrop, and season posters — so a
  local-metadata agent has pictures to show
- Podcast feeds: every source is a subscribable RSS feed at `/feeds/<id>` (the
  address is on the source's page), so a podcast app can stream the archive
- Optional per-source cleanup of sponsor and boilerplate paragraphs in `.nfo`
  plots and feed descriptions (off by default; see "Cleaning up descriptions")
- SponsorBlock (remove or mark segments), defaulting to sponsors only — removal
  is permanent, so the broader categories are opt-in
- yt-dlp updates itself at startup, so YouTube breakage is fixed by restarting
  the container instead of waiting for a new image
- When YouTube rate-limits or bot-checks, downloads back off for 45 minutes
  instead of burning retries and drawing more attention
- Optional login (`SUBSCRIBE_USERNAME`/`SUBSCRIBE_PASSWORD`) for deployments
  that leave the trusted LAN
- Optional single sign-on through any OpenID Connect provider, with tokenized
  feed URLs so podcast apps keep working behind the login
- Retention: auto-delete media older than a configured age
- Apprise notifications
- Live UI updates over Server-Sent Events (no page reloads)
- Drag-and-drop cookie management with health/expiry warnings
- **Jobs screen**: every scan and download as a queue entry you can open —
  status, attempts, schedule, the linked channel and video, the full error, and
  the log lines that job produced (including yt-dlp's own output), refreshed
  live. Anything finished can be run again from the page.
- **Per-video detail pages** with the complete failure reason and a retry action
- Pause/resume any source without deleting it or losing its settings
- Finished jobs can be deleted individually, cleared in bulk, and are pruned
  automatically after `SUBSCRIBE_JOB_RETENTION_DAYS`
- Self-healing startup: orphaned queue entries are cleared, tasks stranded
  mid-flight are requeued, and pending videos that lost their task are queued
  again, so the app recovers instead of quietly doing nothing
- Videos the provider refuses (members-only, private, removed) are recorded as
  **unavailable** rather than retried into a generic failure

## Development

Requires Go 1.26. `yt-dlp` and `ffmpeg` are only needed at runtime (they run in
the container); the tests mock the subprocess boundary, so the full suite runs
without them.

```bash
go test ./...          # run all tests
go build ./cmd/subscribe
```

## Architecture

Clean, layered, and dependency-inverted — the domain and application core import
no infrastructure:

```
cmd/subscribe        composition root: loads config and wires everything
internal/domain      entities, enums, and rules (sources, media, profiles)
internal/library     application core: add/index/download/retain orchestration
internal/store       SQLite persistence + the durable task queue
internal/jobs        background worker pool, dispatch, retry/backoff
internal/scheduler   enqueues index/cleanup work for due sources
internal/ytdlp       yt-dlp subprocess boundary (Runner interface)
internal/naming      path template engine + cross-platform sanitization
internal/cookies     cookie parsing + login health/expiry assessment
internal/metadata    Kodi/Jellyfin .nfo writer
internal/artwork     channel poster/backdrop/season art writer
internal/feed        RSS/podcast feed generation
internal/descclean   description cleanup at output time (pure, standard library only)
internal/fsutil      atomic file writes for sidecars and feeds
internal/sponsorblock, internal/notify, internal/events, internal/config, internal/web
```

Every collaborator with side effects (the database, yt-dlp, the clock,
notifications) sits behind an interface and is injected, so each package is
tested in isolation.

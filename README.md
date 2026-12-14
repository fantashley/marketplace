# marketplace

A small, mobile-friendly giveaway site for friends. Post things you're getting
rid of with photos and descriptions, and friends claim them. Items are free
unless you give them a price; payment happens outside the app.

- **Per-item claiming**: 🎲 *lottery* (people enter until a deadline, then a
  random draw picks the winner; with no entrants the item falls back to first
  come), ⚡ *first come, first served*, or ✋ *requests, I choose*.
- **Handoff**: *must pick up* / *I can drop off* / *flexible*, plus a free-text
  note ("3rd floor, bring 2 people").
- **Available from**: claim now, hand off later, for things you're still using.
- **Invite-only email magic-link sign-in**: only admins and emails on the
  invite list (Admin → People) can sign in. Others get the same "check your
  email" page but no email, so bots can't sign up or make the app email
  strangers. Removing someone from the list signs them out. Set
  `OPEN_SIGNUP=true` to let anyone in.
- **New-item emails**: batched, sent once you've stopped posting for
  `NEW_ITEMS_DELAY`. Each email has a one-click unsubscribe.
- **Questions & comments** on each item, visible to everyone so a question
  only needs answering once. The poster gets an email for every comment, and
  people who commented get an email when there's a reply (they can turn that
  off in their profile). Authors can delete their own comments; admins can
  delete any.
- **Winner emails**, and admin emails on claims, requests and give-backs.
- **Reliable email**: everything except sign-in links goes through a database
  outbox. It's sent at `MAIL_RATE` and retried with backoff if the provider
  rejects it (e.g. a Resend 429).
- **Give it back**: a winner can release an item. Lotteries redraw among the
  remaining entrants.
- **Handoffs checklist** (Admin → Handoffs): claimed items grouped by person,
  with a tick box for each handoff.
- **Hidden drafts**: draft several items, then publish them together.
- **Prices** (optional): leave the price blank for free, or set one. A site-wide
  `PAYMENT_NOTE` ("Venmo @you or cash at pickup") is shown on priced items and
  in the winner email; the app never handles money. Friends can filter the home
  page to free or for-sale items, set a max price, and sort by price.
- **Categories and tags** (optional, needs an Anthropic API key): Claude puts each
  item in a category from a fixed list (Books, Electronics, Kitchen…) and gives it
  a few tags (`programming`, `fiction`, `monitor`…), reusing tags already in use.
  Friends filter by category and tag chips on the home page. An admin can set
  either by hand on the item form, and Claude then leaves it alone. Item titles
  and descriptions are sent to Anthropic's API. Claude is only called for an item
  that is new or whose title or description changed (failures back off, up to 6
  hours), so an idle site makes no API calls.
- **Local admin socket** (optional, Linux): a script or coding agent on the
  same host can draft and edit items over a Unix socket, without signing in.
  See [Admin socket](#admin-socket).

A single Go binary with SQLite (pure Go, no cgo). Templates and assets are
embedded. Photos are resized in the browser before upload, which also fixes
phone rotation, and are stored under `DATA_DIR/photos`.

## Run locally

```sh
ADMIN_EMAILS=you@example.com SITE_TITLE="My Move-Out Giveaway" go run .
```

With no mail transport configured, emails (including sign-in links) are
printed to the log.

## Configuration

| Variable | Default | |
|---|---|---|
| `ADMIN_EMAILS` | required | Comma-separated admins |
| `SITE_TITLE` | `Free Stuff` | Name shown in the header and emails |
| `BASE_URL` | `http://localhost:8080` | Public URL for emailed links; `https://` marks cookies Secure |
| `ADDR` | `:8080` | Listen address |
| `DATA_DIR` | `./data` | SQLite DB + photos |
| `NEW_ITEMS_DELAY` | `10m` | Quiet period before the new-items email |
| `MAIL_RATE` | `2` | Max emails per second. Resend allows 10/s per team, shared by every app using the account |
| `OPEN_SIGNUP` | `false` | Let anyone with an email sign in, ignoring the invite list |
| `PAYMENT_NOTE` | | How people pay for priced items, e.g. `Venmo @you or cash at pickup` |
| `ANTHROPIC_API_KEY` / `_FILE` | | Turns on AI categories and tags (Claude Opus 5.5, low effort) |
| `CATEGORIES` | built-in list | Comma-separated categories; `Other` is always added |
| `ADMIN_SOCKET` | | Path of the [admin socket](#admin-socket); empty = off |
| `ADMIN_SOCKET_UIDS` | | Comma-separated uids allowed on the admin socket (required with `ADMIN_SOCKET`) |
| `MAIL_FROM` | | e.g. `Free Stuff <stuff@mail.example.com>` |
| `RESEND_API_KEY` / `_FILE` | | Send via Resend (takes precedence) |
| `SMTP_HOST`, `SMTP_PORT` (587), `SMTP_USERNAME`, `SMTP_PASSWORD` / `_FILE` | | Send via SMTP |

## Admin socket

With `ADMIN_SOCKET` set, the app also listens on that Unix socket. It serves
only four JSON endpoints, and only to processes running as a uid in
`ADMIN_SOCKET_UIDS`; the kernel reports each caller's uid (`SO_PEERCRED`),
so there's no token to manage. Anyone else gets a 403. The web site, cookies
and sign-in are unaffected.

| | |
|---|---|
| `GET /admin/items` | All items, including hidden ones |
| `GET /admin/items/{id}` | One item |
| `POST /admin/items` | Create an item (same fields as the web form, multipart with `photos` files, or url-encoded) |
| `POST /admin/items/{id}` | Edit an item. Send every field: an edit replaces them all, so leaving out `price` makes the item free. New `photos` are added |

Items created over the socket are always **hidden**, and edits never change an
item's status, so nothing reaches your friends until you publish it in the web
UI. Answers are always JSON: the item (with a `warning` if some photos couldn't
be saved) or `{"error": ...}`.

`price` takes `80`, `$79.99`, `1,200`, or blank/`Free`; `GET` returns it in the same
form (plus `price_cents`), so it can be sent back unchanged.

`category` (one of the categories) and `tags` (comma separated) set those by hand.
Leave them out, or send `category=auto`, to let Claude pick them. `GET` returns
`category`, `tags`, and `category_source`/`tags_source` (`ai`, `manual`, or empty
while not categorized yet); send `category`/`tags` back only if their source is
`manual`.

When editing a lottery, leave `lottery_hours` out to keep its deadline: sending
it restarts the lottery that many hours from now. (`GET` shows the window as
`lottery_window_hours`, so copying the fields back can't do this by accident.)

```sh
curl --unix-socket /run/marketplace/admin.sock \
  -F title='Desk lamp' -F description='Brass, works' -F mode=lottery -F lottery_hours=24 \
  -F handoff=flexible -F photos=@lamp.jpg http://localhost/admin/items
```

Photos sent this way aren't resized or rotated the way the browser does it, so
shrink them first.

## Tests

```sh
go test -race ./...
```

`nix build` also runs them, and CI (`.github/workflows/ci.yml`) runs both on every PR.

## Releases

Commit subjects follow [Conventional Commits](https://www.conventionalcommits.org)
(`feat:`, `fix:`, `chore:`…). On every push to `main`, release-please keeps a
release PR open with the next version and changelog. Merging that PR tags the
release, bumps `version` in `flake.nix`, and moves the `release` branch to it.
The NixOS deployment tracks `release`, so `main` can change freely between
releases.

## Dependency updates

Renovate (`renovate.json5`) maintains `flake.lock`, the Go modules and the GitHub
Actions versions, and updates `vendorHash` in `flake.nix` itself when its changes
move it. After changing `go.mod` by hand, update `vendorHash` yourself.

## NixOS

```nix
inputs.marketplace.url = "git+ssh://git@github.com/<you>/marketplace?ref=release";
# ...
imports = [ inputs.marketplace.nixosModules.default ];
services.marketplace = {
  enable = true;
  port = 8017;
  baseUrl = "https://stuff.example.com";
  siteTitle = "My Move-Out Giveaway";
  adminEmails = [ "you@example.com" ];
  adminSocketUids = [ 1000 ];  # optional: local admin socket for your user
  mail.from = "Free Stuff <stuff@mail.example.com>";
  mail.resendApiKeyFile = config.sops.secrets."marketplace/resend_api_key".path;
};
```

State lives in `/var/lib/marketplace`. Rate-limit `POST /login` at the reverse
proxy. The app also applies a 1-minute per-email cooldown.

After changing Go dependencies, update `vendorHash` in `flake.nix`.

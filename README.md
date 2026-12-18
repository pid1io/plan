# pid1 Plan

**A friendly guide from your project to a running app.**

You've built something with an AI assistant: a website, an API, the backend for a phone app. It
works on your computer. Now you want it online, and the next steps are full of words like
*regions*, *DNS*, *TLS certificates*, *IAM* and *secret managers*. You know you're not an
infrastructure engineer, and you'd like some help.

That's who pid1 Plan is for. It comes in two parts:

- **The web app,** at [plan.pid1.io](https://plan.pid1.io), is where you plan. Sign in, and it asks one question at a time: what your app
  is, where it should run, its size, its domain name, the secrets it needs, a spending alert. Or
  connect it to your AI assistant (it's an MCP server) and build the plan with it, in your
  project. It never sees your cloud passwords or your secret values.
- **pid1plan, on your computer,** applies the plan. It's open source, and it's this repository. It signs you in to your cloud (and walks
  you through creating an account if you need one), asks for each secret's value in a hidden
  field, shows you exactly what it will create, and creates it once you say yes.

Along the way:

- **It explains as it goes.** Every step says what it's for, and every choice comes with a
  suggestion, so "I'm not sure" always has an answer.
- **Nothing happens behind your back.** Whenever it's about to create something, it tells you
  first, and says whether it can cost money. Everything that can cost money is in a plan you
  review, and none of it is created until you say yes. (See
  [What's created, and when](#whats-created-and-when).)
- **You can change your mind.** Your plans are saved in the web app: change one and apply it
  again, and only what changed is updated.
- **Your secrets stay secret.** Passwords and API keys are typed into hidden fields or generated
  for you, and kept in a proper secret store. They're never written into your code or a text file.
- **Spending is visible.** Every step in the plan is marked free or costs money, with roughly
  how much, and it sets up a monthly budget alert, or shows the fixed monthly price, before it
  creates any server.
- **Getting stuck is normal.** If something fails, you get a plain explanation where it can give
  one, and a button to copy the error for your AI assistant. Apply it again once it's fixed:
  everything already set up is found and reused.

> [!WARNING]
> **This is an early test version. It is not ready for production.** Expect bugs and breaking
> changes. The cloud deployment paths (AWS, Google Cloud, Azure, DigitalOcean, Hetzner, Cloud Run,
> App Platform) have not yet been tested against real accounts. They create real resources that
> can cost money. Don't point it at anything you can't afford to lose, and read every plan before
> you say yes.

## Start here

1. **Get pid1plan.** With [Go](https://go.dev/dl/) installed:
   `go install github.com/pid1io/plan/cmd/pid1plan@latest`. (Or clone this repository and
   run `make build`.)
2. **Try your app on this computer first.** In your project's folder, run `pid1plan` and
   choose "Try it on this computer". It runs your app in the background so you can open it here,
   or from your phone on the same Wi-Fi: the quickest way to find out whether it's ready.
3. **Build your plan.** Choose "Build or change my plan" (or run `pid1plan plan`). It
   opens the web app, [plan.pid1.io](https://plan.pid1.io), with your project's details filled in. Sign in and answer the questions;
   each one says what it's for and suggests an answer.
4. **Apply it.** The plan's review page gives you an apply code. In your project's folder, run
   `pid1plan apply K7QX-2MPD-9HTR` (your code). It saves the plan as `deployablerepo.yaml`,
   signs you in, asks for your secrets' values, and shows what it will create. Nothing that costs
   money is created until you say yes. Next time, `pid1plan apply` on its own is enough.

Not sure which cloud to pick? Any of them works, and you can move later. An account you already
have is the easiest place to start. DigitalOcean and Hetzner are the simplest and cheapest, with a
fixed monthly price. If your project has a `Dockerfile`, Google Cloud Run or DigitalOcean App
Platform means there's no server for you to look after at all.

### Get your app ready with your AI assistant

Apps run in the cloud have a few simple expectations (see
[What your app needs to do](#what-your-app-needs-to-do)). If you're not sure yours meets them,
paste this into your coding assistant:

```text
I'm going to deploy this app with pid1 Plan (https://plan.pid1.io).
Please check that it:
- listens on the port in the PORT environment variable, on all interfaces (not just 127.0.0.1);
- reads its configuration, passwords and API keys from environment variables, with none of them
  written in the code or in committed files;
- answers a plain HTTP request on a health-check path (such as /) when it's working;
- keeps data that must last (uploads, a SQLite file) in a database, or in the folder named by
  the STATE_DIRECTORY environment variable when it's set, not next to the code.
Explain each change you make, and list the environment variables the app needs so I can enter
them when pid1 Plan asks for secrets.
```

### For the more experienced

```
pid1plan                       # the start page: in your browser (in the terminal over SSH)
pid1plan plan                  # open the web app on a new plan, with this project's details
pid1plan apply CODE            # fetch a plan by its apply code, save it, apply it
pid1plan apply [FILE]          # apply a plan file (default: ./deployablerepo.yaml)
pid1plan apply --plan          # show what would change, change nothing
pid1plan --local               # run here in the background, open the firewall, advertise on mDNS
```

A plan is a YAML file you can also write or edit by hand: see
[`cmd/pid1plan/examples/deployablerepo.prod.yaml`](cmd/pid1plan/examples/deployablerepo.prod.yaml) (`pid1plan
--example` prints it). The rest of this page is the full reference.

## The web app

The web app, at [plan.pid1.io](https://plan.pid1.io), is where plans are built. You sign in
with Google (Microsoft and Apple are coming), and your plans are kept so you can come back to
them. It writes plans in the format of this repository's [`config`](config) package, so the web
app and pid1plan always agree on what a plan can say.

- **One question at a time,** in steps: your app, where it runs, account and region, server,
  domain and HTTPS, secrets, spending alert, review. Each question explains itself and has a
  suggested answer. Problems are shown next to the question they belong to when you continue.
- **Started from your project.** `pid1plan plan` opens the web app with what it found in
  the project: its name, kind, port, start command and Dockerfile. They travel in the part of
  the link after `#`, which browsers never send to a server.
- **Or from your repository.** The first step can also sign in to GitHub or GitLab, read-only,
  and fill in the same answers from the project's repository (the entry point too, with a choice
  when there are several programs). It uses this repository's [`project`](project) package, so the
  answers match `pid1plan plan`'s. It reads the repository once, in memory, and keeps no copy.
- **No cloud access.** The web app can't see your accounts, so it offers fixed lists (regions,
  sizes with typical prices). pid1 Plan looks up the exact server type and price when it
  applies the plan, and shows them before anything is created.
- **No secret values.** A plan lists secret names only. Values are typed, or generated, on your
  computer when you apply it.
- **Handing over the plan.** The review page gives a 12-character apply code (60 random bits)
  that works for 7 days and always serves the plan's latest version; you can make a new one or
  turn it off. Anyone with the code can read the plan (never any secret values), so lookups are
  rate limited. Or download the plan file and put it in your project yourself.

### Use it from your AI assistant

The web app is also an MCP server, at `https://plan.pid1.io/mcp`, so the AI assistant you built
your app with can build the plan with you. Nothing to install:

- **Claude Code:** `claude mcp add --transport http pid1plan https://plan.pid1.io/mcp`, then
  `/mcp` in Claude Code to sign in.
- **Claude, Cursor and others:** add a custom connector (or remote MCP server) with that address.

The first time, the assistant opens the web app in your browser: you sign in as usual, and see
what it will be able to do before you choose **Allow**. Then ask it something like "Help me plan
deploying this app with pid1 Plan." It can read your project, so it can fill in the app's
kind, port and the names of the secrets it needs, explain each remaining choice, and save the
plan in your account, where you can review it too.

| Tool | What it does |
|---|---|
| `plan_options` | providers, regions, sizes with typical prices, DNS and secret choices |
| `check_plan` | checks answers without saving: problems by field, a summary, what can cost money |
| `list_plans`, `get_plan` | your saved plans |
| `create_plan`, `update_plan` | save a plan, or change one |
| `get_apply_code` | the code for `pid1plan apply CODE` |
| `suggest_gcp_project_id` | a likely-unique Google Cloud project ID |

It also offers a "Plan my deployment" prompt, and tells the assistant how to help: explain and
suggest, say what costs money, and never ask for secret values. **What it can't do:** see secret
values or cloud passwords (plans never hold them), apply a plan or create anything in your cloud
(only you can, by running pid1plan on your computer), or delete plans. Connected assistants
are listed on your plans page, with when and from where each was last used, and **Disconnect**
stops one at once.

Assistants sign in with OAuth 2.1, as the MCP specification asks: the web app publishes its
metadata (RFC 9728 and RFC 8414), lets assistants register themselves (RFC 7591; redirects must be
HTTPS, http on localhost, or an app's own scheme), requires PKCE, binds tokens to the MCP address
(RFC 8707), stores them hashed, and rotates refresh tokens. Access tokens last an hour, refresh
tokens 30 days.

## Starting from zero: account setup checklists

Apply a plan for a cloud you've never used and pid1 Plan walks you through getting an account
that can deploy, as a checklist, before it shows the plan. Each step explains what to click, has a button that opens the right
console page, and is checked automatically where possible (signed in, billing account present,
subscription active). Stop at any point; next time, finished steps are skipped.

- **AWS:** create the account, protect the root user with MFA, let users see billing, turn on
  IAM Identity Center, create your own user with PowerUserAccess plus a small policy that lets it
  create the servers' own roles (see [Server identity](#server-identity)), then sign this computer in as
  that user (not root). If the CLI is already signed in as root, it sets up the proper user in a
  separate profile and offers to delete the root access keys.
- **Google Cloud:** Google account, free trial, sign in on this computer, billing account.
- **Azure:** create the account, sign in, check the subscription is active, and turn on the
  services the deployment uses (Compute, Network, Key Vault).
- **DigitalOcean and Hetzner:** links to sign up and to create an API token (DigitalOcean: Full
  Access, or the account, droplet, firewall, regions, sizes, ssh_key and tag scopes; Hetzner:
  Read & Write, in the project the server should be in). The token is checked straight away.
  It's **never saved**: paste it when asked on each run (keep it in your password manager), or
  set `DIGITALOCEAN_TOKEN` or `HCLOUD_TOKEN` in your shell.

New accounts that aren't fully activated yet (AWS can take up to a day) get a clear explanation
instead of a raw error. Run the same command again later: everything already created is reused.

## Spending limits

Clouds don't offer a simple hard spending cap, so a plan can include a **monthly budget alert**
in the cloud's own billing service, created before any server. It emails you at 50%, 80% and
100% of the amount, and as soon as the month is forecast to go over:

```yaml
budget:
  monthly_amount: 25         # USD on AWS; the billing account's currency on Google Cloud and Azure
  email: you@example.com     # AWS and Azure; Google alerts the billing account's admins
```

It's managed like everything else in the plan: created if missing, updated if the amount
changes. If the cloud refuses to create it, you're asked before continuing without it. Azure free
accounts also have a built-in spending limit that stops paid services when the credit runs out.

DigitalOcean and Hetzner bill a server for the time it exists, never more than its monthly price,
so there's no budget to set up: the plan shows the server type and its monthly price, and
that price is the cap. (Hetzner prices exclude VAT, and its public IPv4 address costs a little
extra.)

## What the program does

On your computer, pid1 Plan does three things. Run it with no options for a start page that
offers them: in your browser on a desktop (served by the program itself on `127.0.0.1`, with a
live activity log and input boxes for sign-in commands), or in the terminal over SSH (`--gui`
forces the browser page and prints its link; `--cli` forces the terminal).

### Try it on this computer (`--local`)

1. Detects the project (Go, Node, Python, or asks for build/start commands) and the port. If it
   has a `Dockerfile` (or `Containerfile`), it offers to build that and run the container instead
   (needs Docker).
2. Builds it into `.deployablerepo/` (added to `.gitignore`), or builds the image.
3. Opens the host firewall for the port and for mDNS, asking first: **ufw** or **firewalld** on
   Linux, the **application firewall** on macOS, **Windows Firewall** via `netsh`.
4. Starts a small background supervisor that runs the app (with `PORT` set), restarts it if it
   crashes, and answers **mDNS** for `<app>.local` with this machine's LAN address.
5. Prints the URLs: `http://localhost:PORT`, `http://<app>.local:PORT`, and by IP.

`--status` shows it, `--stop` stops it. Logs are in `.deployablerepo/<app>.log`.

### Build or change your plan (`pid1plan plan`)

Opens the web app on a new plan with this project's details filled in (see
[The web app](#the-web-app)).

### Apply your plan (`pid1plan apply`)

1. **Your plan:** with an apply code, it's fetched from the web app and saved in the project as
   `deployablerepo.yaml` (announced the first time; if your copy differs, you're asked before it's
   replaced). With no argument, the project's `deployablerepo.yaml` is used (or an older
   `deployablerepo.prod.yaml` / `.dev.yaml`).
2. **Getting ready**, for each cloud the plan uses (for the server, the domain's DNS or the
   secrets): the account checklist if you're new, the CLI (offered as a private download), and
   sign-in. Then what the web app can't know: on Google Cloud, the project is created if the plan
   asks for a new one, and linked to a billing account you choose; on Azure, you pick the
   subscription if the plan doesn't name one. DigitalOcean and Hetzner ask for an API token
   (never saved).
3. **The plan:** like terraform, it **scans the destination** and prints what it will do
   (`=` exists, `+` create, `~` updated on every deploy), each new piece marked free or costs
   money. Secret values are asked for here, in hidden fields, or generated. On DigitalOcean and
   Hetzner the exact server type and its monthly price are looked up.
4. **Apply:** on your yes, it creates only what's missing and ships a new release. `--plan` stops
   after the plan; `--yes` skips the question.

When it fails, the browser page has a **Copy for your AI assistant** button; the terminal prints
the same advice. Credentials are **never** in the plan: the cloud CLI's own sign-in is used, and
secrets are names only. DigitalOcean and Hetzner API tokens come from `DIGITALOCEAN_TOKEN` /
`HCLOUD_TOKEN` or are asked for (hidden), and are kept in memory only for that run.

## What's created, and when

Whenever pid1 Plan is about to create anything, it says so first with a `+` line, and says
whether it can cost money, for example:

```
 + You're about to create a Google Cloud project "notes-app-dev" now, before the plan (free: an empty project costs nothing, and you can delete it in the console)
```

**Before the plan,** a few free things can be created while pid1 Plan gets ready, each
announced like that:

- a Google Cloud project, if your plan asks for a new one, and the link from it to your billing
  account (free in itself: nothing in the project costs money until you approve the plan);
- on AWS, the account setup checklist's IAM Identity Center permission set and its assignment to
  your user (free), and sign-in settings in `~/.aws`. If you sign in with an access key instead,
  the AWS CLI saves it in plain text in `~/.aws/credentials`: when the run is over, you're warned
  that anyone who can use this computer could use your account with it, and offered to delete
  it (yes by default; you're asked for the key again next time);
- on this computer: an SSH key, the `.deployablerepo` folder, private copies of tools you agree to
  download, Docker images in local mode, firewall rules in local mode (always asked first), and
  `deployablerepo.yaml`, the plan fetched from the web app.

**Everything else is in the plan,** and nothing in it is created until you say yes. Each step it
will create is tagged `[free]` or `[costs money: ...]` with roughly how much, and before asking
"Apply this plan?" it lists every step that can cost money:

```
  + VM notes-app-dev (e2-small, Ubuntu 24.04 amd64)  [costs money: billed by the second while it exists, at Compute Engine's price for e2-small]
  + firewall rule notes-app-dev-web (TCP 22, 80, 443)  [free]
```

Prices are rough guides from each provider's published pricing; the provider's own pricing page
and your bill are the final word.

## What gets created

| | AWS | Google Cloud | Azure | DigitalOcean | Hetzner | SSH |
|---|---|---|---|---|---|---|
| Server | EC2, Ubuntu 24.04, default VPC | Compute Engine VM, Ubuntu 24.04 | VM, Ubuntu 24.04, resource group | Droplet, Ubuntu 24.04, your SSH key | Cloud server, Ubuntu 24.04, your SSH key | yours |
| Login | `ubuntu` | `deploy` | `deploy` | `deploy` (cloud-init; root and password logins off) | `deploy` (cloud-init; root and password logins off) | yours |
| Firewall | security group, TCP 22/80/443 | firewall rule on a network tag | NSG rule 80/443 (+22 by default) | cloud firewall on a tag, TCP 22/80/443 in | firewall on a label, TCP 22/80/443 in | ufw if active |
| Static IP | Elastic IP | reserved regional address | Standard static public IP | the Droplet's own IPv4 (kept while it exists) | the server's primary IPv4 (kept while it exists) | n/a |
| DNS (`domain.dns`, any hosting) | Route 53 A record | Cloud DNS A record | Azure DNS A record | Route 53 / Cloud DNS / Azure DNS, or `manual` | Route 53 / Cloud DNS / Azure DNS, or `manual` | Route 53 / Cloud DNS / Azure DNS, or `manual` |
| Secrets | Secrets Manager `<app>/<env>/NAME` | Secret Manager `<app>-<env>-NAME` | Key Vault | on the server only, or any of the three, copied over on each deploy | on the server only, or any of the three, copied over on each deploy | on the server only, or any of the three, copied over on each deploy |

On the server, every deploy:

- installs `caddy`, `curl` and any `app.packages` (and Ubuntu's `docker.io` for a container);
  creates a system user named after the app;
- uploads a release to `/opt/<app>/releases/<timestamp>` (Go: cross-compiled locally to one
  static binary; other runtimes: source uploaded, `app.build` run on the server; a container: the
  image is built on the server from the release, so it matches the server's CPU) and atomically
  switches `/opt/<app>/current`, keeping the last three;
- writes `/etc/<app>/<app>.env` (root-only, `0600`) with `PORT` and `app.env`. On a cloud
  server the secrets aren't in it: the server reads them itself at each start (see
  [Server identity](#server-identity)). On a DigitalOcean, Hetzner or SSH server their values go
  in this file too;
- writes a **systemd** unit (`Restart=always`, enabled at boot, hardened, state in
  `/var/lib/<app>`) and restarts it;
- configures **Caddy** as the reverse proxy on 80/443, with automatic Let's Encrypt HTTPS when a
  domain is set;
- checks the app answers on the server and through the public address.

## Containers

A project with a `Dockerfile` can run as a container (`app.runtime: docker`; `app.dockerfile`
if it's named differently). The build context is the project without `.git`, `.env` files and
dependency folders, the same files a server release gets, so local secrets never end up in an
image. Where it runs is `hosting`:

- **`hosting: server`** (the default, every provider): the image is built on the server and run
  by a systemd unit with `docker run`, published on `127.0.0.1` only, behind Caddy as usual. Its
  values reach the container by name (`-e NAME`) from the root-only env file, or from the secret
  loader on a cloud server, so none is on a command line.
- **`hosting: managed` on Google Cloud: Cloud Run.** Cloud Build builds the image from the
  uploaded project (no Docker needed here) into an Artifact Registry repository named
  `deployablerepo`. The service runs as its own service account, which can read only the app's
  secrets, and Cloud Run reads them from Secret Manager when an instance starts: values never
  pass through pid1 Plan and aren't in the service's settings. It's public over HTTPS on its
  `run.app` address, scales to zero when idle and to at most 3 instances (small: 1 CPU, 512 MiB;
  medium: 1 CPU, 1 GiB; large: 2 CPU, 2 GiB). Custom domains on Cloud Run aren't set up yet. New
  projects run Cloud Build as the Compute Engine default service account: if the build is denied,
  the error shows the one command that grants it the builder role.
- **`hosting: managed` on DigitalOcean: App Platform.** Docker here builds a `linux/amd64` image,
  which is pushed to the account's DigitalOcean Container Registry (created on the free Starter
  plan if there's none). The push talks to the registry API directly, because `docker login`
  would save the API token in `~/.docker/config.json`. Only the 3 newest images are kept. The app
  gets HTTPS on its `ondigitalocean.app` address; with `domain.name` (DNS `manual`) you're shown
  the CNAME to create. The size is App Platform's cheapest that fits (small: 512 MB, medium: 1 GB,
  large: 2 GB) and its price is the cap. App Platform has no identity to read a secret manager
  with, so secrets are its encrypted environment values: kept only there (`secrets.store:
  server`), or kept in AWS, Google or Azure and copied over on each deploy. Values already in App
  Platform come back encrypted and are sent back as they are. **Anyone on the DigitalOcean team who
  can edit the app can reveal them in the control panel.**

## Secrets

Declare names in the spec:

```yaml
secrets:
  store: aws          # a cloud server: its own cloud (can be left out).
                      # digitalocean, hetzner, ssh: server (default) | aws | gcp | azure
  items:
    - name: SESSION_KEY
      generate: hex64
    - name: DATABASE_URL
      description: Postgres connection string
```

On deploy, each secret missing from the store is prompted for: type it in (hidden, entered
twice), or generate one: strong password, symbol-free password, 128/256-bit hex, URL-safe
token, JWT HMAC secret, AES-256 key, UUID, or an Ed25519 private key (PEM). Values go to the
provider CLI over stdin, never as command-line arguments and never into project files.

**A cloud server uses its own cloud's secret manager.** The server has to be able to read its
secrets whenever it starts, including after it's rebuilt or replaced, and it can do that only
with its own cloud's secret manager, using the identity that cloud gives it. A spec that puts a
cloud server's secrets in another cloud is rejected.

**A server outside those clouds (DigitalOcean, Hetzner, SSH) can't read a secret manager itself**: it has no cloud
identity to sign in with. Either way its app reads the secrets from its root-only env file. You
choose where the values are kept between deploys:

- **On the server only** (`store: server`; `prompt` is the old name). Each deploy reads the values
  back from the server. If the server is rebuilt or replaced, they're lost with it and must be
  entered again.
- **In a secret manager, copied over on each deploy** (`store: aws`, `gcp` or `azure`). The values
  survive a rebuilt server and are never stored on your computer: pid1 Plan reads them with
  your sign-in while it deploys and copies them to the server. The server can't contact the
  secret manager, so **a changed value reaches the server only when you run pid1plan again**.

Both are less ideal than a cloud server: the values sit on the server's disk (so backups and
snapshots contain them), and nothing records who read them there.

Values stay in the secret manager between runs. Deploying again reuses them. On an interactive
run, the secrets that already have a value are listed first, and you're asked whether to keep them
all. If you choose to replace one, you're warned that this **overwrites the stored value**: anything
still using the old value stops working with it. You confirm before you're asked for the new value,
and the plan shows it as an overwrite. The old value isn't lost: AWS, Google and Azure all keep
previous versions. With `store: server` the old value is gone, and you're warned before replacing it. `--yes` and `--plan` runs never replace a stored secret.

### Server identity

On AWS, Google Cloud and Azure, the server gets its own cloud identity. That
identity can **read only this app's secrets**:

| | AWS | Google Cloud | Azure |
|---|---|---|---|
| Identity | IAM role + instance profile `deployablerepo-<app>-<env>` | service account `dr-<app>-<env>` | the VM's system-assigned managed identity |
| Access | `GetSecretValue` on `<app>/<env>/*` only | Secret Accessor on each of the app's secrets | Key Vault access policy: get, list |

A small loader, `/opt/<app>/bin/dr-secrets`, starts the app:

- It's compiled from `internal/deploy/fetcher` for the server at deploy time, and uses only the
  standard library.
- It gets a token from the cloud's metadata service, fetches each secret, and execs the app with
  them as environment variables.
- `/etc/<app>/secrets.json` lists the secret names, never the values.

So values never touch the server's disk, and nobody has to copy credentials onto the server. A
changed value takes effect when the app restarts (any deploy does that). On Google Cloud, a server
without secrets gets no service account at all, rather than the project's broad default one.

AWS's PowerUserAccess can't create IAM roles, so your permission set also needs this inline policy.
The account checklist's **Do it for me** button sets it all up with the CLI: it signs in as the root
user for a moment with `aws login` (temporary credentials, no access keys), creates the
`deployablerepo` permission set with PowerUserAccess and this policy, assigns it to your user, and
signs out again. The checklist also shows the policy with a Copy button, if you'd rather do it by hand. It only allows roles named `deployablerepo-*`, but
those roles could still be given wide permissions, so treat the permission set like admin access:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": [
      "iam:GetRole", "iam:CreateRole", "iam:TagRole",
      "iam:GetRolePolicy", "iam:PutRolePolicy",
      "iam:GetInstanceProfile", "iam:CreateInstanceProfile", "iam:AddRoleToInstanceProfile",
      "iam:PassRole"
    ],
    "Resource": [
      "arn:aws:iam::*:role/deployablerepo-*",
      "arn:aws:iam::*:instance-profile/deployablerepo-*"
    ]
  }]
}
```

## What your app needs to do

A few simple expectations, the same on every cloud (the [prompt above](#get-your-app-ready-with-your-ai-assistant) asks your assistant to check them):

- Listen on the port in `$PORT` (or the configured port). For LAN access in local mode, and
  always inside a container, listen on all interfaces (`":"+port`), not `127.0.0.1`.
- Read configuration and secrets from environment variables.
- On the server, write state under `$STATE_DIRECTORY` (`/var/lib/<app>`); the rest of the
  filesystem is read-only to the service. A container's filesystem is reset on every deploy, and
  Cloud Run and App Platform instances keep nothing: keep data in a database or storage service.

## Tools: nothing to install first

If a tool pid1 Plan needs is missing, it offers to download a private copy into
`.deployablerepo/tools/` (gitignored). Nothing is installed system-wide, no admin rights are
needed, and PATH is never changed. Downloads are pinned versions checked against SHA-256 hashes
compiled into the binary (Go's come from go.dev's signed release list).

| Tool | Private copy |
|---|---|
| Go | official archive, version from your `go.mod`; its module and build caches stay in the tools folder too |
| AWS CLI | official zip (Linux), `.pkg` unpacked with `pkgutil` (macOS), `.msi` unpacked with `msiexec /a` (Windows) |
| Google Cloud CLI | official archive; Python is bundled on Linux/Windows, on macOS a private Python comes from `uv` |
| Azure CLI | official zip on Windows; on Linux/macOS `uv` builds a private Python environment |
| ssh | **not downloaded**: uses the operating system's OpenSSH (built into macOS, Windows 10+, Linux) |

```
pid1plan --install-tools all   # or aws,gcloud,az,go: fetch ahead of time
pid1plan --tools               # list them and run each one's version check
PID1PLAN_TOOLS=~/drtools pid1plan ...   # share one copy between projects
```

All four take about 1.5 GB on disk. Sign-ins are still stored where each CLI normally keeps
them (`~/.aws`, `~/.config/gcloud`, `~/.azure`), so logins you already have keep working.

## Building

```
make build     # ./pid1plan for this machine, using plan.pid1.io (WEB_URL=https://… for another)
make test
make dist      # dist/ binaries for linux, macOS and Windows on amd64 and arm64
```

Go standard library, plus `gopkg.in/yaml.v3` (plan files) and `golang.org/x/term` (hidden
secret input). Cloud work goes through the official CLIs (`aws`, `gcloud`, `az`) and `ssh`, so
it uses whatever sign-in you already have and adds no cloud SDKs to the binary.

Plans are built in the web app, but you don't need it: a plan is a YAML file you can write
yourself (see the example above), and `pid1plan --web URL` points the program at another web app
that serves the same plan format.

## License

Licensed under the [Apache License, Version 2.0](LICENSE). Unless required by applicable law or
agreed to in writing, it is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF
ANY KIND, either express or implied. See the license for the specific language governing
permissions and limitations.

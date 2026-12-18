# pid1 Plan: notes for Claude

## Names

The product is **pid1 Plan** (two words, that capitalization); its web app is plan.pid1.io and the
program people run is **`pid1plan`** (`cmd/pid1plan`, this repository, open source under
Apache 2.0). Write "pid1 Plan" for the product and `pid1plan` where someone types or runs the
command. The old name, deployablerepo, deliberately stays in: the plan file names (`deployablerepo.yaml`, `.dev`,
`.prod`), the `.deployablerepo/` folder, and every name it gives cloud resources (the AWS
permission set and SSO session, `deployablerepo-*` roles, tags and labels, the Artifact Registry
repo, firewall rules, containers), because existing projects and deployments find things by them.
`DEPLOYABLEREPO_WEB`/`_TOOLS` still work as fallbacks for `PID1PLAN_WEB`/`_TOOLS`.

## Who it's for, and the voice

pid1 Plan is a friendly guide from a project to a running app, for people building with AI
assistants who aren't infrastructure engineers, know it, and want help. Every prompt, status line,
error and doc should read that way:

- Plain words first. When a technical term is needed (region, DNS, IAM), say what it's for in the
  same sentence. Don't assume the reader knows what a CLI flag or a cloud service does.
- Guide, don't quiz: every question has a suggested default, and a "Not sure?" line where the
  choice isn't obvious.
- Reassure with facts, not cheer: nothing that costs money is created until the plan is approved,
  Back always works, reruns reuse what exists, secrets never land in project files. Say these
  where they matter.
- Announce every creation. Anything created outside the plan (in the cloud or on this computer)
  is preceded by `ui.Creating(what, cost)`, with `ui.Free` or `ui.Costs("roughly how much")`.
  Every `engine.Step` has a `Cost` the same way (a test enforces it); the plan shows it on each
  step it creates. Anything that can cost money must be a plan step, never created before the
  plan. If you add a free pre-plan creation, list it in the README's "What's created, and when".
- Errors say what happened, what to do next, and that rerunning is safe. Never blame the user.
- Keep it calm and short. No exclamation marks or jokes in prompts; at most one emoji, on success.
- The tagline lives in `wizard.Tagline` and `wizard.Welcome` (terminal), `index.html` and
  `welcome()` in `internal/gui/static/app.js` (the program's page), the web app's pages (in its
  own, private repository), and the README: change them together. So does the start question
  (`wizard.StartQuestion` and `START_QUESTION` in the program's `app.js`).

## Two parts: the web app plans, the program applies

- The web app at plan.pid1.io is where plans are built: sign-in, saved plans, the questions,
  apply codes, and an MCP server for AI assistants. It lives in a separate, private repository.
  This repository is the program (`cmd/pid1plan`, `internal/wizard`): it fetches a plan by its code
  (`apply CODE`, `GET /api/apply/CODE` on the web app) or reads `deployablerepo.yaml`, gets accounts
  ready (`prepare`: sign-in, creating a Google Cloud project, billing, the Azure subscription), then
  runs `deploy.Run`. Don't add plan-building questions to the program: they belong in the web app.
- `config` (the plan file format and `config.Validate`), `secrets` (stores and the kinds of
  generated secrets) and `project` (detecting what kind of app a project is, from any `fs.FS`)
  are public packages because the web app imports them: that's how both parts agree on what a plan
  can say, and fill in a plan the same way from a local folder (`pid1plan plan`) or a GitHub or
  GitLab repository (the web app). `Info.Fields` is the shared form of what detection found. Changing them changes the web app's contract: keep old plan files
  loading, and tell the user the web app needs updating to the new version of this module.
- The program never sends secret values to the web app, and plans hold secret names only.

## Code

- Go, standard library plus `gopkg.in/yaml.v3` and `golang.org/x/term`. Don't add modules
  (especially cloud SDKs) without asking: cloud work shells out to `aws`, `gcloud`, `az`, `ssh`.
  DigitalOcean and Hetzner have no CLI here: `internal/deploy/digitalocean.go` and `hetzner.go` call
  their JSON APIs with `net/http` (`apiClient` in `vps.go`). Their API token is never written
  anywhere (their own CLIs would save it to a config file): it comes from `DIGITALOCEAN_TOKEN` /
  `HCLOUD_TOKEN` or a hidden prompt, lives in `apiToken` for the run, and goes only in the
  Authorization header. Their sizes change, so server types are looked up (`pickSize`), not listed.
- Must build for linux/darwin/windows × amd64/arm64 (`make dist`). Platform code uses build tags
  (`internal/local/proc_*.go`).
- Secret values never go in command-line args, logs, or files in the project. They go to CLIs over
  stdin (`secrets.viaStdin`), and to the server's `0600` env file over SSH stdin.
- Deploy steps (`internal/engine`) need a `Check` that changes nothing and copes with earlier steps
  not having run yet (return `Missing`), and an `Apply`. Apply re-checks before running.
- `make test` runs the unit tests. The cloud and SSH paths aren't covered by tests. Before you
  change one, check the CLI flags against the provider's docs.
- Private tool downloads (`internal/tools`) are pinned in `manifest.go`. To upgrade one, change its
  version and replace each SHA-256 with `curl -fsSL URL | sha256sum` run against the official URL.
  ssh is never downloaded; it comes from the OS.
- All prompts and status lines go through `internal/ui`. With no flags on a desktop, `internal/gui`
  installs itself as the ui `Backend` and serves the same start menu and apply flow in the browser: never print a
  question with `fmt` or read `os.Stdin` directly, or the browser interface can't see it. Use
  `run.Interactive` for commands that need typed input (it routes to the browser console).
  Frontend is `internal/gui/static` (vanilla JS, embedded): insert text with text nodes, never
  `innerHTML`.
- Going back: questions asked inside `ui.Record` offer Back. Choosing it unwinds the function with a
  panic that `Record` recovers, and returns `ui.ErrBack` plus the answers so far. Running the function
  again with `Record(got, len(got)-1, ...)` replays those answers silently, as long as the same
  questions come up. So code inside `Record` must be safe to run again: checks and lookups are fine,
  but anything that creates something must cope with it already existing. Secret values are never
  recorded. Nothing in `deploy.Run` runs inside `Record`.

## Runtime secrets

- `internal/deploy/fetcher` is the server-side loader (`dr-secrets`). It is embedded with go:embed and
  compiled for the server at deploy time, so it must stay a single, standard-library-only `main.go`.
- It never logs or returns secret values, including in errors.
- The AWS signing is tested against botocore's output and AWS's documented signing-key example.
  Don't change `signV4` without keeping those tests passing.
- A secret that already has a stored value is only overwritten after `reviewSecrets` warns the user
  and they confirm. Never call `Store.Put` for an existing secret from anywhere else.
- A cloud server's secrets must be in its own cloud's secret manager, read with its own identity, so a
  rebuilt server still gets them. Don't allow a cloud server's secrets in a different cloud. A server
  with no cloud identity (SSH, DigitalOcean, Hetzner: `config.IsVPS`) uses either `store: server`
  (values only in its `0600` env file, read back by each deploy: `serverStore`) or a secret manager
  whose values each deploy copies to that file (`copiedSecrets`). Wherever the latter is offered
  (the web app's secrets step), say plainly that the server can't read the secret manager itself, so it only gets changed
  values on the next deploy. DNS may be in any cloud (`domain.dns`).
- Containers (`app.runtime: docker`): build contexts always come from `writeContext`/`addTree`, so
  `.env` files and `.git` never reach an image. `hosting: managed` is Cloud Run (`cloudrun.go`:
  Cloud Build, secrets by reference with `--set-secrets`, its own service account) or App Platform
  (`appplatform.go`). App Platform images are pushed by `registry.go` over the registry API with the
  token in memory: never use `docker login`, which saves the token to `~/.docker/config.json`. App
  Platform secrets are SECRET env values (`appStore` sends stored ones back encrypted); the web app
  must say that team members who can edit the app can reveal them.

# openslides-housekeeping

Housekeeping tool for the OpenSlides monorepo (`OpenSlides/OpenSlides`):
keeps the **openslides-go** and **openslides-meta** versions aligned across
all service submodules on `main`, `feature/*`, `stable/*` and `staging/*`
branches, monitors the update PRs opened by the automation bot, and merges
them once their pipelines passed.

It ships both an interactive **TUI** (the default) and a **CLI**.

## What it does

- **Alignment check** — for every configured branch it verifies that
  - all go services (autoupdate, cli, icc, media, projector, search, vote)
    pin the same openslides-go commit in their `go.mod` (pseudo-version
    suffix), and
  - all meta pins (the `meta` submodule gitlink of backend, client,
    search-service, openslides-go) point at the same openslides-meta commit,
  - the go pins match the `lib/openslides-go` gitlink of the main repo.
  Feature branches do not need to exist in the main repo: branches are
  collected across the main repo **and** all service repos, and a branch
  that only exists in some services is checked against those (missing
  branches are reported, not fatal).
- **PR monitoring** — lists open update PRs from the bot
  (`openslides-automation[bot]`, heads `dep/update-{go,meta,go-meta}-<branch>`)
  and your own forks, shows their check/pipeline status. The list appears
  immediately from an on-disk snapshot of the last collection and refreshes
  in the background, repo by repo, so merged PRs disappear and new ones
  appear without waiting for the full scan. Lists are refreshed manually
  (`r` in the TUI); the footer shows when they were last updated.
- **Merging** — merges update PRs (squash by default) once all *required*
  checks passed (the required status checks of the branch protection; if
  GitHub hides the protection, every check counts). Failing or running
  non-required checks do not block. The `dep/` head branch of a merged PR
  is deleted from your fork afterwards. In the TUI several PRs can be
  marked (`space`) and merged in one go (`m`); blocked PRs are listed as
  skipped instead of failing the rest.
- **Sync** — for branches where services fell behind: commits the new pins
  (via `go get` + `go mod tidy` for go, git index update for meta), force
  pushes the bot-convention branch `dep/update-{go,meta}-<branch>` to
  **your fork** (created on demand if you don't have one yet) and opens
  the update PR from `your-fork:dep/update-…` against the upstream repo,
  assigned to you.
  `--no-fork` pushes to the org repo instead (requires write access).
  With `--combined` (TUI sync tab: `c`) a repo lagging on both pins gets
  **one** PR updating openslides-go and openslides-meta together
  (`dep/update-go-meta-<branch>`) instead of two separate PRs. Existing
  PRs are only reused when the head branch lives in your own
  fork; bot PRs from the upstream repo are never touched. From the TUI
  Pins pane a single lagging repo (`o`) or every lagging repo of a
  branch at once (`p`) can be updated. Like
  the upstream automation, meta update PRs run `go generate ./...` inside
  openslides-go (meta submodule checked out at the new pin first), and go
  update PRs run it in the autoupdate service, so generated code is
  committed too.
- **Caching** — GitHub API responses are cached on disk
  (`~/.cache/openslides-housekeeping`): branch lists and repo settings for
  15 minutes, trees/file contents keyed by immutable commit SHA for 30
  days. First runs populate the cache, later runs are near-instant.

## Requirements

- Go ≥ 1.27 to build.
- A GitHub token for more than 60 API requests/hour. Resolved in this order:
  1. `--token` flag,
  2. `$GITHUB_TOKEN`,
  3. `gh auth token` (GitHub CLI).
- For `sync` (executing, not planning): `git`, the go toolchain, and push
  access to your fork (SSH remotes by default; `git@github.com:…`). If your
  SSH key is passphrase-protected, the TUI asks for it inline when git
  invokes ssh (see below).

## Install

```sh
go install github.com/OpenSlides/openslides-housekeeping@latest
# or from a checkout:
go build -o openslides-housekeeping .
```

## CLI usage

```
openslides-housekeeping [flags] <command>

Commands:
  tui                    Interactive TUI (default).
  check [-b BRANCH]...   Check meta/go alignment across submodules.
  prs                    List update PRs with pipeline status.
  merge [repo#nr ...]    Merge update PRs whose checks passed.
  sync -b BRANCH         Open update PRs for services that fell behind.
  cache [--clear]        Show or clear the on-disk API response cache.

Flags:
  --org STRING           GitHub organization (default: OpenSlides).
  --token STRING         GitHub API token.
  --no-cache             Disable the on-disk API response cache.
  --cache-dir STRING     Use a different cache directory.
  --no-fork              Push to the org repo instead of your fork (sync).
  -v, --verbose          Verbose output.
```

### check

```sh
# check the configured branch patterns (main, feature, stable, staging)
openslides-housekeeping check

# check single branches or names/prefixes
openslides-housekeeping check -b main -b stable/4.3.x
```

Exit code is non-zero if any branch has alignment issues.

### prs

```sh
openslides-housekeeping prs
```

Shows every open PR that looks like a dependency update PR (bot author,
`dep/update-*` head prefix or the bot title conventions) across the main
repo and all submodules, including the aggregated check state.

### merge

```sh
# merge every update PR whose checks passed (asks for confirmation)
openslides-housekeeping merge --all

# merge specific PRs
openslides-housekeeping merge openslides-client#6805 openslides-go#363

# merge without confirmation, or ignore failing checks (careful)
openslides-housekeeping merge --all -y
openslides-housekeeping merge --all --ignore-checks
```

### sync

```sh
# dry run for a branch: show what would happen
openslides-housekeeping sync -b feature/vote-back --dry-run

# real run: push dep/update-{go,meta}-<branch> to your fork and open PRs
openslides-housekeeping sync -b feature/vote-back

# push directly to the org repo instead of forking (needs write access)
openslides-housekeeping sync -b feature/vote-back --no-fork

# stream every git/go command line and its output (verbose)
openslides-housekeeping sync -b feature/vote-back -v

# pin to explicit targets (SHA or branch name inside the source repo)
openslides-housekeeping sync -b main --go-target main --meta-target 41dea1f2

# one PR per repo updating openslides-go + openslides-meta together
# (repos that lag on both pins; otherwise separate PRs as usual)
openslides-housekeeping sync -b feature/search --combined
```

Empty targets are resolved automatically:

- **go target**: the `lib/openslides-go` gitlink on the branch; for
  branches the main repo does not carry, the head of the openslides-go
  branch itself (majority pin only as a last resort, when neither exists);
- **meta target**: the majority pin among the service repos of the branch;
  when several pins are equally common, the newest commit wins. The meta
  pin of openslides-go itself is not counted — it is tracked independently.

### cache

```sh
# show cache directory, entry count and size
openslides-housekeeping cache

# delete everything
openslides-housekeeping cache --clear
```

Branch lists, repo settings and files at branch refs expire after 15
minutes; trees and file contents addressed by full commit SHA (immutable)
are kept for 30 days. Use `--no-cache` for a single run against fresh data.

## TUI

Run `openslides-housekeeping` (requires an interactive terminal; non-TTY invocations exit with a message pointing to the CLI subcommands). Panes are switchable with `1`/`2`/`3`/`4` (`5` when the Docker tab exists), `tab`/`shift+tab`, or mouse click, with a dedicated status/key-hint footer:

- **1 PRs** — update PRs with summary counts (`open · ready · running · failed`) and check status, ordered per branch in merge order (`openslides-meta` → `openslides-go` → services → `OpenSlides`), with group/detail warnings if a feature branch is still behind `main` or `openslides-go`'s meta PR is still open.
  `j/k` (or `g/G`, `ctrl+u/ctrl+d`) select, `enter`/`l`/`→` expand and `h`/`←` collapse the details — author, head branch, draft state, commit range, PR URL, and per-check breakdown (running/failed first, tagged required/optional when branch protection is visible) — `/` live filter, `f` status filter (`All`/`Ready`/`Failed`/`Running`), `space` marks a PR (`●`), `A` marks/unmarks all mergeable (green) PRs, `x` clears marks, `m` merges marked PRs in dependency order (or the selected PR; blocked PRs are skipped), `R` reruns failed workflows, `o` opens in browser, `P`/`S`/`F` jump to Pins/Sync/Features for the PR's base branch, `r` refreshes.
- **2 Pins** — configured branches with per-branch ✓/✗ status, summary strip, `↓` indicators for feature branches behind `main`, next-step guidance, and a scrollable detail view ordered `openslides-meta` (`openslides-go` first) then `openslides-go`.
  On terminals ≥ 84 columns wide both panes sit side by side; narrower terminals collapse cleanly into a single-pane drill-down. `j/k` navigates, `enter`/`l`/`→` moves into pin details and `h`/`←`/`esc` returns to the branch list, `/` filters branches, `f` cycles `All`/`Issues`/`Active`, `s` toggles the `STALE` category, `space` marks individual pins (`x` clears), `p` opens (or updates) a PR for the selected pin (or branch from the list), `P` plans PRs for all/marked lagging pins of the branch (with non-blocking order warnings when prerequisites lag), `o` opens an in-flight `◷` PR in the browser, `S` jumps directly to **Sync** prefilled with the selected branch, `F` jumps to **Features** filtered to the branch, `c` rechecks the branch, `a` rechecks all, `r` reloads the branch list.
- **3 Sync** — form with full cursor editing and bracketed paste for branch + optional go/meta targets (`i`/`enter` to edit, `tab`/`enter` next field, `esc` done), plus Dry-run (`d`) and Combined go+meta (`c`) toggles. `p` computes the dependency-ordered plan (showing prerequisite warnings if the feature branch is behind `main` or `openslides-go`'s meta pin lags), `x` executes (with confirmation), `P`/`F` jump to Pins/Features, and `PgUp`/`PgDn`/mouse wheel scroll the plan, results, and log output.
- **4 Features** — `feature/*` branches of the main repo and its submodules ordered by dependency tier (`openslides-meta` → `openslides-go` → services → `OpenSlides`) with ahead/behind state relative to `main`, relative commit age, summary strip, order guidance banner, `/` live filter, and `f` (`All`/`Behind`). Stale branches (default 90 days) stay hidden by default; `s` toggles them. `space` marks branches (`x` clears), `u` updates marked branches in dependency order (or the selected branch) and `U` updates all visible behind branches, `P`/`S` jump to Pins/Sync for the selected branch, `o` opens the PR of the latest result in the browser, `r` refreshes.
- **5 Docker** — shown only when `/etc/docker/daemon.json` configures at least one `registry-mirrors` entry. Lists the open dependabot Docker image PRs with their check status, the version currently pinned on the base branch (`node:24.21-alpine → 24.24-alpine` in the image column), and probes each configured mirror (registry v2 manifest API) for the updated image tag: `✔ n/m` when a mirror serves it, `✗` when none does yet, `?` on probe errors. `f` cycles the availability filter (`All`/`Available`/`Not available`). Multi-select merging: `space` marks a PR, `A` marks/unmarks all mergeable visible PRs, `x` clears the marks, and `m` merges the marked PRs (or the selected one when nothing is marked) after a confirmation dialog, with head-branch cleanup. Expanded details show the per-mirror verdict and the full check breakdown. `j/k`/`g/G` navigate, `enter`/`l`/`→` expand, `h`/`←` collapse, `/` filters, `o` opens the PR, `r` refreshes.
- **Activity Log** — `v` toggles the bottom activity drawer (API requests, actions, and sync/feature progress); `V` focuses it so `j/k`, `g/G`, `PgUp`/`PgDn`, and mouse wheel scroll through history, `f` filters (`all`/`actions`/`api`/`errors`), and `c` clears it.
- **Confirmation dialogs & SSH passphrases** — destructive actions (merging PRs, live syncs, pushing to org branches) default focus to **Cancel** (`Tab`/`←`/`→` switches buttons, `Enter` activates focused button, `y` confirms, `n`/`Esc` cancels). SSH passphrase prompts appear inline with masked input and bracketed paste support.

Global keys: `1`-`4` (plus `5` for Docker when mirrors are configured)/`tab`/`shift+tab` switch tabs, `v`/`V` toggle/focus Activity Log, `?` scrollable help overlay, `esc` back/clear filter/close overlay, `q`/`ctrl+c` quit. Mouse clicks (tabs, panes, PR rows) and scroll wheel are supported where the terminal provides them.

### Terminal Compatibility

- **Required**: Interactive TTY, UTF-8 locale, minimum grid **48×8** (below that, a resize hint is shown; below 84 columns Pins switches to single-pane drill-down).
- **Color & Accessibility**: Automatically adapts to dark and light terminal backgrounds, degrades cleanly on 16-color terminals, and respects `NO_COLOR` and `TERM=dumb` (all states pair symbols with labels and bold/reverse emphasis).
- **Enhanced (optional)**: Mouse cell motion, bracketed paste, alternate screen, window title, and terminal progress indicator (OSC 9;4).
- **Limitations**: BiDi / right-to-left (RTL) text layout depends on the terminal emulator; the application does not reorder RTL strings internally.

## Configuration

Defaults target the `OpenSlides` org. See `internal/config/config.go` for
branch patterns, bot logins, head prefixes, remote scheme (`ssh`/`https`)
and the merge method. Environment: `GITHUB_TOKEN`, `OSH_ORG`.

## Development

```sh
go test ./...
go vet ./...
```
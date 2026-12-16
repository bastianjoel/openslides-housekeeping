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

Run `openslides-housekeeping` (no arguments). Four panes, switchable with
`1`/`2`/`3`/`4`, `tab`/`shift+tab`:

- **PRs** — update PRs with check status.
  `j/k` select, `enter` expand or collapse the details — commit
  range from base to head with the head commit's date, the PR URL and the
  per-check breakdown (which checks are still running or failed, worst
  first; tagged required/optional when the branch protection is visible)
  —, `space` marks a PR for bulk merging (●), `m` merges the marked
  PRs one after another (or the single selected PR when nothing is
  marked; with confirmation, only when the required checks passed —
  blocked PRs are listed as skipped), `x` clears the marks, `o` open in
  browser, `r` refresh manually. The footer shows when the list was last updated.
- **Pins** — all configured branches with per-branch ✓/✗ status and a
  detail report of every pin. Branches without commits for more than three
  months are listed under a `STALE` category. Navigation is two-level:
  `j/k` walks the branch list, `enter` opens the pin details of that
  branch where `j/k` moves between the pins, and `esc` returns
  to the branch list. `o` opens (or updates) the update PR for exactly the
  selected pin's repository — pushed to your fork, with confirmation and a
  skip reason when the branch does not exist in that repo —, `p` plans the
  openslides-go update PRs for **all** repos of the branch in one go
  (skipping repos that are up to date or lack the branch), `c` rechecks
  the selected branch,
  `a` rechecks all and `r` reloads the branch list (picks up branches
  created after startup). Checks run on the initial load and then only
  manually;
  the footer shows the time of the last report. Non-blocking observations
  (e.g. openslides-go tracking an older meta commit while the services
  agree) are listed as ⚠ warnings and do not count as issues. Lagging
  services that already have an open update PR show a ◷ clock with the PR
  number in front of their name instead of ✗, with the PR URL listed
  below it (useful when opening a browser does not work). Every pin shows
  the committer date of its pinned commit next to the hash.
- **Sync** — form for branch + optional go/meta targets. `p` builds the
  plan, `d` toggles dry-run, `c` toggles combined go+meta PRs (one PR per
  repo that lags on both pins), `x` executes (with confirmation), `i` edits a
  field, `v` toggles verbose logging (every git/go command and its output
  appears in the progress log — useful for long syncs).
- **Feature Update** — all `feature/*` branches of the main repo **and its
  submodule repos** (e.g. `feature/vote` in openslides-client) with their
  ahead/behind state relative to `main`, tagged with their repo and grouped
  by branch name. Stale branches (no commits for `stale_after`, default
  90 days) stay hidden so they do not clutter the list or sneak into
  "update all"; `s` reveals them. `j/k` select, `x` updates the selected
  branch and `u` all visible branches behind, each with confirmation: the
  tool merges `main` into the branch locally (in a throwaway clone), opens
  (or reuses) the fork PR — assigned to you — waits for the required CI
  checks of the branch's merge commit (non-required checks may fail), asks
  once more and only then pushes the merge commit to the org
  feature branch (fast-forward only — no force). Trivial conflicts resolve
  on their own: a meta submodule pin keeps the feature side (aligning pins
  is the sync's job) and generated files are regenerated from it in
  openslides-go. Manual conflicts, red CI or a declined confirmation stop
  the update before anything is written to the org repo. `r` refreshes the
  list, `o` opens the PR of the last result, `v` toggles the log.
- **SSH passphrases** — when a sync step needs to push over SSH and your
  key is passphrase-protected, the TUI shows a passphrase prompt inline
  (type it in, `enter` confirms, `esc` cancels). No agent required.

Global keys: `?` help, `q`/`esc` quit, `ctrl+c` quit. The UI needs at
least 48×8 columns; below that it asks for a resize instead of rendering
a cramped layout.

## Configuration

Defaults target the `OpenSlides` org. See `internal/config/config.go` for
branch patterns, bot logins, head prefixes, remote scheme (`ssh`/`https`)
and the merge method. Environment: `GITHUB_TOKEN`, `OSH_ORG`.

## Development

```sh
go test ./...
go vet ./...
```
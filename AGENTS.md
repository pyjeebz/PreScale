# PreScale

A single Go binary that finds what breaks when an app goes from 1 request to 1,000. It records one working request, replays many copies while controlling the app's outside calls, and gives back a seed that reproduces the failure.

**The idea is boundary determinism.** PreScale controls what happens at the edges of an app (HTTP, LLM APIs, later Postgres). It doesn't control the app's own clock, threads or random numbers, and must never claim to.

## Commands

| Command | What it does |
| --- | --- |
| `prescale record [--port N] [--flow name] -- <command>` | Runs the app, captures one working request and the calls it causes, masks secrets, and writes `.prescale/flows/<name>.json` |
| `prescale amplify [--at 100x] [--faults <profile>] [--seed N] [--json]` | Replays copies on a schedule fixed by the seed. On a failure, writes `.prescale/<seed>.json` |
| `prescale replay --seed N [--json]` | Reruns that schedule against the current code |
| `prescale mcp` | Serves `prescale_list_flows`, `prescale_amplify`, `prescale_replay` and `prescale_inspect_seed` over stdio |
| `prescale comment [--id name]` | Turns a JSON result on stdin into a pull request comment. Only the GitHub Action needs it, so the usage text leaves it out |

## Exit codes

| Code | Meaning | What to do |
| --- | --- | --- |
| 0 | Pass. The seam was reached and every rule held | Safe to call it fixed |
| 1 | Fail. A rule broke | Read `.prescale/<seed>.json` and fix the code |
| 2 | Usage or settings error | Fix the command or `prescale.yaml` |
| 3 | The app crashed or can't be reached | Check that the app starts |
| 4 | Inconclusive. The fault or seam was never reached, or not by every request | **Not fixed.** Check whether the route changed or the app returned early, or record again |

A fix can keep the app under a limit, so the limit never trips. That is a real pass if the seam was reached. Report it with `reason: "limit_not_reached"`, `seam_reached: true`, `limit_tripped: false` and `peak_in_flight`.

## Two kinds of run

- **`load-threshold`** (the default) injects nothing. Simulated services enforce real ceilings: one call more than `max_in_flight` gets a 429, and none before it does. The run sweeps up from 1 copy and reports the smallest number that fails.
- **A named fault profile** applies exact single faults, with 1 copy unless `--at` says otherwise. Report the trigger as `fault(<type>)` and never blame concurrency. Built in: `webhook-dup`, `timeout`, `disconnect`, `rate-limit` and `server-error`. All but the first are tried on each recorded call in turn. `prescale.yaml` can add more.

If something already breaks at 1, say 1.

`--at 100x` means up to 100 copies at the same moment. The app is started fresh for every attempt, so nothing it remembers carries over.

## Copies

Copy 1 is the recorded request. In later copies, IDs such as `cart_id` get a number on the end, so they are different customers. The same IDs tell PreScale which copy made a call. Set `amplify.vary` to choose the fields. If the app rejects made-up IDs, all copies are sent the same.

A route that needs a login gets it from `target.replay_headers`, filled in from an environment variable and never saved.

## Rules

- **Never decide a fault by chance.** Derive it from the seed and the identity of the call, not from the order of random draws. Otherwise a fix that adds one call shifts every later fault.
- **Never order releases by goroutine timing.** Use `(virtual_ts_ms, seq)`. `seq` is given out when an event is processed. Ties are broken by a seeded rank, never by what arrived first.
- **Never trust a run with `Disturbed` above 0.** The machine was too slow for the app's own timeout. Run it again, and call it inconclusive if that keeps happening.
- **Never trust a single pass with `Starved` set.** The machine was too busy to be sure of the order, so it has to pass twice. See `level` in `internal/runner/level.go`.
- **Never let `amplify` or `replay` reach a real outside service.** A call with no recording gets a clear error, not a pass-through. A client that skips the proxy is caught by `internal/seam/http/node.cjs` in Node, and noticed by `internal/runner/lookout.go` on Linux and Windows, which stops the run. It looks from the app's first moment, because a connection made then can carry every later call. Never turn either into a warning.
- **Never save a raw secret.** `internal/store` masks on every save. Don't write files around it. What PreScale repeats of an app's output goes through `Redactor.Output`.
- **Never mask a live call differently from a recorded one.** `describe` in `internal/seam/http/stubs.go` masks the address and the body as `internal/store` does, with `Redactor.Call`. Otherwise a replay can't find the recorded answer. Masking a second time must change nothing. A recording also masks a value wherever else it turns up; see `Learn` in `internal/redact/known.go`, and `recorded` in `stubs.go` for a live call that can't know that.
- **Never report a breaking number under load that broke only once** without saying so. See `sweep` in `internal/runner/runner.go`.
- **Never let a request that stopped early count towards a pass.** Each one has to make the recorded calls that change something, or have a good reason not to. See `missed` in `internal/runner/reach.go`.
- **Never guess what an ID looks like, or whose call it is.** Compare a call word by word with the recorded ones; see `internal/seam/http/shape.go`. If the app does several things at once and a call has no ID in it, count the calls of all requests together; see `unsure` in `internal/runner/level.go`. If one call has the IDs of two copies in it, the run is `mixed_up`.
- **Never let a replay go by other rules or another recording** without a note that says so. See `changes` in `internal/runner/runner.go`.
- **Never print a vague failure.** Each one names the seed, the breaking number, the seam and a recovery hint.
- **No telemetry.**
- v0.1 tests HTTP servers only. Put an agent behind a route such as `POST /run`.

**Not in v0.1:** a dashboard or `prescale view`, accounts, hosted storage, Docker, Redis, cost maths, standalone scripts, or trace imports.

## Layout

```text
cmd/prescale/                  commands, flags and exit codes
internal/config/               prescale.yaml
internal/redact/               secret masking
internal/store/                .prescale/ files and their schema
internal/runner/               starts the app, sweeps upward, judges the result
internal/detector/             duplicates, retry storms and runaway agents
internal/scheduler/            decides when each call is answered, and how
internal/seam/http/            the proxy: records calls, then answers them from the recording
internal/seam/llm/             AI provider errors and tool calls
internal/seam/pg/              the Postgres proxy: orders statements and learns what became of them
internal/report/               the JSON result, shared by --json and MCP
internal/mcp/                  the MCP server and its four tools
internal/prcomment/            turns a JSON result into a pull request comment
internal/playground/           small model apps and a short search, for the playground
cmd/playground/                the same for a browser, as WebAssembly
action.yml, action/            the GitHub Action, its scripts, and tests for them and install.sh
install.sh, install.ps1        the installers for people; the action uses the first
.goreleaser.yaml               what a release holds
landing-page/                  the page at prescale.dev and its playground, in Next.js
site/                          what else prescale.dev serves, and the script that publishes it all
.github/workflows/             ci.yml checks every push; release.yml builds a release for a tag
docs/                          prescale.dev/docs, built by Mintlify; llms.txt is for agents
examples/buggy-checkout-agent/ the example app with three planted bugs
```

## Systems

Linux, macOS and Windows, each on amd64 and arm64. What differs is in files ending in `_unix.go`, `_linux.go`, `_windows.go` and `_other.go` in `internal/runner`.

- An app is started in a group of its own, so that everything it starts is stopped with it: a process group, or a job object on Windows.
- On Windows, commands in the settings run in `cmd.exe`, and connections are refused, not queued, when an app is busy. See `sender` in `internal/runner/app.go`.
- `install.ps1` has to work in Windows PowerShell 5.1. It runs inside the user's own window, so it must never call `exit`.
- Tests that need a port use `internal/testport`.

## How the order stays the same

Read the comment at the top of `internal/scheduler/scheduler.go` before changing it. In short: give the app one thing at a time and wait for its reaction, let the clock jump only when nothing in the app could be running on its own timer, and round the app's own delays down to 50 ms.

## Known gaps

- A Go app never uses a proxy for `localhost`, so its calls to other services on this machine are missed. Names ending in `.localhost` work.
- On macOS and Windows, Go apps ignore `SSL_CERT_FILE`, so their HTTPS calls fail while recording.
- Python's `aiohttp` ignores the proxy without `trust_env=True`. So do an `httpx` client with a transport of its own and a Go `http.Transport` without `Proxy: http.ProxyFromEnvironment`.
- A call that skips the proxy is noticed on Linux and Windows only, not on macOS. One to a service on the same machine can be too quick to see, or use a connection from the app's start, which isn't mentioned.
- The first call that skips the proxy can arrive before the app is stopped, because connections are listed every 20 ms.
- On a very busy machine, one listing can take a second or more. A call that skips the proxy and is over by then goes unnoticed, and nothing says so.
- WebSockets, HTTP/2-only services and gRPC aren't supported.
- A webhook with a signature is turned away, because the signature is masked and the copies differ. Switch the check off in test mode.
- Secrets in a request's body or address are masked, so a login route itself can't be replayed.
- A secret in a path, or under a harmless name such as `key`, is only masked if its shape is known, or if the recording also has it in a place where it is masked. See `docs/reference/privacy.mdx`.
- A body compressed with anything but gzip can't be searched for secrets. A call's own body is then left out, with a note. If it is the request or an answer, nothing is saved.
- PreScale refuses a database address outside this machine or network, and replaces paid services' keys. For an address the app reads from its own `.env` file, it notices the connection instead, but not on macOS.
- A local database keeps what replays write to it. Set `target.reset_cmd`.
- Postgres is the only database whose calls are put in order. An app that builds its address from settings such as `DB_HOST` gets past the proxy; a note says so, but not on macOS.
- An app that waits a random time before a retry can still act in a different order.
- If calls have no ID in them, a request that skips one can go unnoticed while the service refuses others. `missed` then can't tell who was refused, and who never asked. See `atOnce` in `internal/runner/reach.go`.

## The Postgres seam

Read the comments on `conn` and `pass` in `internal/seam/pg/conn.go` before changing it. Statements really run; the proxy only decides when. To make one fail, it sends the database something that can't work and swaps the text of the error, so transactions end up in a real state. Never answer in the database's place.

- A write counts once it is committed. `Statement.NoEffect` says so, after the run.
- Reads, `BEGIN`, `COMMIT` and `ROLLBACK` don't count as reaching the code under test, unless the recording has nothing else. See `matters` in `internal/runner/database.go`.
- Test against a real database too: `PRESCALE_TEST_POSTGRES=postgres://postgres@127.0.0.1:5432/test go test ./internal/seam/pg`. It must let that user in without a password, and the test replaces the tables `a` and `b_once`.

## The GitHub Action and releases

- Inputs and results reach the scripts as environment variables. Never write `${{ }}` inside a `run:` text: a pull request could run commands that way.
- Only `action/comment.sh` gets the token, and the app under test has stopped by then.
- `install.sh` and `install.ps1` depend on the archive names in `.goreleaser.yaml`. `action/check-dist.sh` checks that they fit.
- To release: push a tag such as `v0.1.0`. `release.yml` runs all of CI and makes a draft. Read it, then press Publish on GitHub. Only the owner does this.
- Homebrew is off until the repository has a `TAP_GITHUB_TOKEN` secret that can write to `pyjeebz/homebrew-tap`. Try the cask on a Mac first: macOS may block it, because the program isn't signed by Apple.
- Before tagging, check that the README is right for that release, because the archives contain it. After publishing, run `site/deploy.sh --prod`.

## prescale.dev

It is the Vercel project `prescale`, which isn't connected to GitHub. Only `site/deploy.sh` publishes it.

- The page is `landing-page`. What it says has to be true: check a claim against the code before you add it.
- Colours, for the page and the docs: greys and one blue, as on s2.dev. They are in `landing-page/src/app/globals.css`, `docs/docs.json` and `docs/style.css`. In the playground and the drawings, blue is only for what broke. Both use the fonts Newsreader for headings and Geist for text.
- `/playground` runs the real scheduler and rules in the browser, on models of apps in `internal/playground/shops.go`. The code that visitors see is in `landing-page/src/data/playground.ts`: change both together. Run `landing-page/scripts/engine.sh` once before `npm run dev`, and deploy after a change to the scheduler or the rules.
- `/install` and `/install.ps1` are copies of the installers here, made when it deploys. After changing one, deploy, or people get the old one. `site/deploy.sh --check` says whether they match.
- Anything that replaces this has to keep those two addresses, `google6807ca6b7ad051b5.html` (it proves who owns the site to Google) and the routes in `site/vercel.json`.
- `/docs` comes from Mintlify, which builds the `docs` folder on every push to `main`.
- `/dashboard` still belongs to the earlier PreScale. Another project serves it.

## The docs

One page for each topic in `docs`, listed in `docs/docs.json`. Say each thing in one place, and link to it from the others.

- Show only output that PreScale really printed, and commands that you ran. `cmd/prescale/docs_test.go` checks the flags and settings, and that no setting or JSON field is missing.
- When a page moves, add a redirect to `docs/docs.json`.
- Before a push, in `docs`: `npx mint@latest validate --no-build` and `npx mint@latest broken-links --check-anchors --check-redirects`.

## Build order

Do these in order. Don't start one until the one before it passes.

- [x] 1. Scaffold, redaction, store and settings
- [x] 2. Example app
- [x] 3. Scheduler, HTTP seam and LLM seam
- [x] 4. `record`, `amplify` and `replay`, with the duplicate, retry and agent-loop detectors
- [x] 5. Gate: 100 of 100 reruns of a failing seed give the same status, `breaking_concurrency` and violation types (`TestSameSeedSameAnswer`)
- [x] 6. MCP server, README and `docs/llms.txt`
- [x] 7a. Postgres seam and the pool starvation detector
- [x] 7b. GitHub Action, CI, releases and the install scripts

## Check your work

```bash
gofmt -l .
go vet ./...
go test -race -p 1 ./...
```

`-p 1` runs one package at a time. Many tests start real apps and depend on timing, so they get in each other's way without it. On a machine with 3 or 4 processors, add `-parallel 1`, as CI does.

Targets: binary under 25 MB, startup under 50 ms, one replay of the example app under 3 seconds.

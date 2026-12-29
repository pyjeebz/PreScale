# PreScale reference

Start with the [README](../README.md) if you're new. This page lists everything.

## Commands

Every command except `mcp` takes `--json`. Every command that reads settings takes `--config <file>`; without it, PreScale uses `prescale.yaml` if there is one.

### `prescale record [--port N] [--flow name] -- <command>`

Starts the app, waits for one request on PreScale's port (19090), passes it on, and saves it with the calls it caused. A reply of 400 or above isn't saved.

| Flag | Meaning | Default |
| --- | --- | --- |
| `--port` | The port the app listens on | From `target.base_url`, so 8080 |
| `--flow` | A name for the recording | From the request's path: `/api/orders` becomes `api-orders` |

A request that arrives before the app is ready waits for it. Everything after `--` is the command that starts the app. It can be left out if `target.start_cmd` is set.

### `prescale amplify [--at 100x] [--faults name] [--seed N] [--flow name]`

Looks for the smallest number of copies that breaks a rule. It doubles the number until something breaks, then narrows it down. The app is started fresh for each attempt.

| Flag | Meaning | Default |
| --- | --- | --- |
| `--at` | Try up to this many copies at once, from `1x` to `1000x` | `amplify.default_multiplier`; 1 with a fault profile |
| `--faults` | A fault profile | `amplify.fault_profile` |
| `--seed` | Fixes the schedule | Random, and printed |
| `--flow` | The recording to use | The only one, or `flow` in the settings |

### `prescale replay --seed N`

Runs a saved failure again against the code as it is now, with the limits and faults it was found with, even if `prescale.yaml` has changed since.

### `prescale mcp`

Serves four tools to a coding agent over stdin and stdout: `prescale_list_flows`, `prescale_amplify`, `prescale_replay` and `prescale_inspect_seed`. It works with MCP versions 2025-06-18, 2025-11-25 and 2026-07-28. Only one run goes at a time. A run stops when the agent cancels it, when it takes longer than `max_seconds` (120 unless the agent asks for more), or when the agent's program ends.

### `prescale init` and `prescale version`

`init` writes a starter `prescale.yaml` and never overwrites one. `version` prints the version.

## Exit codes

| Code | Status | What to do |
| --- | --- | --- |
| 0 | `pass` | Every rule held |
| 1 | `fail` | Read the violation, fix the code, replay the seed |
| 2 | `error` | Fix the command or the settings |
| 3 | `error` | The app crashed or can't be reached. Check that it starts |
| 4 | `inconclusive` | Nothing was proved. See the reasons below |

## Fault profiles

`load-threshold` is the default. It causes no faults: the pretend services only enforce `limits`.

| Built in | What goes wrong |
| --- | --- |
| `webhook-dup` | The recorded request is delivered twice |
| `timeout` | One outside call gets its answer very late. The service did the work |
| `disconnect` | One outside call loses its connection |
| `rate-limit` | One kind of outside call always gets a 429 |
| `server-error` | One kind of outside call always gets a 500. For a database statement, it is a serialization failure (`40001`) |

All but the first are tried on each recorded call in turn. The result names the call that broke something. `disconnect` and `server-error` are also tried on each statement that changes something, and on `COMMIT`.

You can add your own under `faults`. Each fault has:

| Key | Meaning |
| --- | --- |
| `type` | `timeout`, `status_429`, `status_500`, `latency`, `disconnect`, `duplicate_webhook` or `db_pause` |
| `match` | The start of the call it applies to, such as `POST /v1/orders` or `INSERT orders`. Empty means every call |
| `call` | Which matching call of each request, counting from 1. 0 means all of them |
| `delay_ms` | How long, for `timeout`, `latency` and `db_pause` |

`db_pause` only applies to database statements. If the app makes none, the run is inconclusive.

## Settings

Everything in `prescale.yaml` is optional except `schema_version`. This file shows every key with its default, unless a comment says otherwise. A key PreScale doesn't know is an error, so a typo can't switch a check off.

```yaml
schema_version: "1"
flow: checkout                  # example; by default, the only recording there is

target:
  base_url: "http://127.0.0.1:8080"
  start_cmd: "npm start"        # example; by default, the command that was recorded
  healthcheck: "/healthz"       # example; by default, the app is ready once its port is open
  reset_cmd: "./reset-db.sh"    # example; runs before a recording and before every attempt
  replay_headers:               # example; filled in from your environment, never saved
    authorization: "Bearer ${TEST_TOKEN}"

seams:
  http_proxy_port: 19090        # where record waits for your request
  llm_upstream_match: [api.openai.com, api.anthropic.com]
  postgres:
    listen_port: 15432          # where the app's connections go; if taken, another port is used
    max_pool_size: 10           # transactions that can be open at once; the next one waits

amplify:
  default_multiplier: 100
  seed_budget: 1                # how many seeds to try before calling it a pass
  fault_profile: load-threshold
  vary: [cart_id]               # example; the default is the list below

limits:                         # what each pretend service allows; 0 means no limit
  max_in_flight: 10             # one more call at once than this gets a 429
  rpm: 0                        # calls per minute
  retry_after_ms: 1000          # what a 429 asks the app to wait
  slow_above: 8                 # with more calls at once than this, answers slow down
  slow_step_ms: 20              # by this much for each extra call

faults:                         # example
  late-orders:
    - { type: timeout, match: "POST /v1/orders", call: 1, delay_ms: 5000 }

invariants:
  max_retry_amplification: 3    # tries of one call before it counts as a storm
  allow_duplicate_side_effects: false
  ignore_duplicates: ["POST /v1/logs"]   # example; calls that may repeat
  max_pool_wait_ms: 500         # longest wait for a database connection; 0 turns the rule off
  max_agent_repeated_tool_calls: 3

redact:                         # extra names to mask
  headers: [x-internal-user]    # example
  json_fields: [email]          # example
```

**`amplify.vary`.** Unless you set it, these fields differ between copies: `idempotency_key`, `id`, `uuid`, `guid`, `cart_id`, `order_id`, `checkout_id`, `payment_id`, `transaction_id`, `request_id`, `x_request_id`, `event_id`, `message_id`, `session_id`, `conversation_id`, `thread_id` and `job_id`. If the app turns the new IDs away, all copies are sent the same, and a note says so. An empty list makes them all the same.

**AI services.** A call counts as an AI call if its host is in `llm_upstream_match`, or if its path ends in `/v1/messages`, `/chat/completions` or `/v1/responses`.

**Commands.** `start_cmd` and `reset_cmd` run in `sh`, or in `cmd.exe` on Windows. There, write `%DATABASE_URL%` instead of `$DATABASE_URL`.

**Databases.** PreScale looks for Postgres addresses in the environment, and then in `.env.development.local`, `.env.local`, `.env.development` and `.env`. It knows URLs such as `postgres://`, `postgresql+asyncpg://` and `jdbc:postgresql://`, settings such as `host=localhost dbname=shop`, and `PGHOST` with `PGPORT`. The app gets the same address with only the host and port changed, and without TLS. Drivers' own housekeeping, such as `SET`, `SELECT 1` and reads of Postgres's own tables, isn't recorded or delayed.

## The rules

| Violation | It broke the rule because |
| --- | --- |
| `duplicate_side_effect` | A POST, a PATCH or an INSERT happened more often than in the recording. Repeats with the same `Idempotency-Key` count once. An INSERT only counts if it added a row that was committed, and one with `ON CONFLICT ... DO UPDATE` doesn't count |
| `retry_amplification` | One request tried the same call more than `max_retry_amplification` times, and some tries failed |
| `pool_starvation` | One request waited longer than `max_pool_wait_ms` for a database connection, counting the app's own pool. The message names the call that others made while holding theirs. In a replay, the wait has to be at least 10% under the limit to count as fixed |
| `agent_loop_runaway` | The model was led to ask for the same tool with the same input more than `max_agent_repeated_tool_calls` times |

## Why a run is inconclusive

| Reason | What happened | What to do |
| --- | --- | --- |
| `seam_unmatched` | The app made a call that isn't in the recording, or none that matters. Reading from the database isn't enough | If the change was on purpose, record again. If the app remembers earlier runs, set `target.reset_cmd` |
| `early_error` | The app turned the request away before calling anything | For a login, set `target.replay_headers`. If IDs are looked up, set `amplify.vary` |
| `fault_not_triggered` | The call that should have failed was never made | Check whether the route changed, or record again |
| `machine_too_slow` | The app gave up on calls that PreScale wasn't holding back | Close other programs and try again. App timeouts under about 200 ms are too short to test |

`limit_not_reached` can come with a pass. The app stayed under every limit. After a fix, that is a real pass.

## The JSON result

`amplify --json` and `replay --json` print one object. The MCP tools return the same, with a `verdict` in words on top.

| Field | Meaning |
| --- | --- |
| `status` | `pass`, `fail` or `inconclusive` |
| `exit_code` | The same as the command's |
| `seed`, `flow_name` | What was run |
| `config.breaking_concurrency` | The smallest number of copies that breaks, or 0 |
| `config.multiplier`, `config.fault_profile`, `config.limits`, `config.faults` | What was asked for |
| `config.identical_copies` | Whether all copies had the recorded IDs |
| `outcome.trigger` | `load`, `fault(<type>)`, or `none` when it breaks by itself |
| `outcome.reason` | Explains an inconclusive run, and some passes |
| `outcome.seam_reached` | Whether the app made its outside calls |
| `outcome.limit_tripped` | Whether a pretend service said "too many" |
| `outcome.peak_in_flight` | The most calls at once to one service |
| `outcome.min_failing_concurrency` | Always equal to `config.breaking_concurrency` |
| `passed_up_to` | The largest number of copies that passed |
| `summary` | Totals: `total_logical_requests`, `total_seam_calls`, `max_retry_factor`, `duplicate_side_effects`, `pool_starvation_events` |
| `violations` | Each has `id`, `type`, `severity`, `seam`, `operation`, `logical_request_id`, `event_ids`, `message` and `recovery_hint` |
| `minimal_trace_ref` | The file with every event |
| `replay_command` | How to run it again |
| `advice`, `notes` | What it means, and other things worth knowing |
| `duration_ms`, `prescale_version`, `schema_version` | About the run itself |

When there is no result, the object has `status` set to `error`, with `exit_code`, `error` and often a `hint`.

## The GitHub Action

`uses: pyjeebz/PreScale@<version>` installs PreScale, runs one command, writes the result to the job summary and comments on the pull request. It runs on Linux and macOS machines, not on Windows ones. The recording has to be in the repository, and the app has to be ready to start: install its packages or build it in an earlier step.

| Input | Meaning | Default |
| --- | --- | --- |
| `args` | An `amplify` or `replay` command with its flags, separated by spaces. Quotes have no meaning here | `amplify --at 50x --seed 1` |
| `working-directory` | The folder with `.prescale` and `prescale.yaml` | The repository |
| `comment` | `false` leaves pull requests alone | `true` |
| `allow-inconclusive` | `true` lets the check pass with exit code 4 | `false` |
| `version` | The release to install | The version after the `@`, or else the newest |
| `binary` | A `prescale` that is already on the machine. Nothing is downloaded then | |
| `github-token` | Used only for the comment | The job's own token |

| Output | Meaning |
| --- | --- |
| `status` | `pass`, `fail`, `inconclusive` or `error` |
| `seed` | The seed. Empty if there was no result |
| `exit-code` | PreScale's own exit code |

- The comment needs `permissions: pull-requests: write`. GitHub never gives that to a pull request from a fork. The check still works there, and the result is in the job summary.
- A pass doesn't comment, unless there is a comment from an earlier failure to update.
- Each check in a workflow has a comment of its own. It is recognised by the workflow, the job, the matrix, the folder and the `args`.
- If you pin the action to a commit instead of a version, set `version` too. Otherwise it installs the newest release.
- Don't use it with `pull_request_target`. That would run a stranger's code with your secrets.

For Postgres, add a service container and pass its address to the app:

```yaml
jobs:
  prescale:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: postgres:17
        env: { POSTGRES_PASSWORD: test }
        ports: ["5432:5432"]
        options: --health-cmd pg_isready --health-interval 2s --health-retries 30
    env:
      DATABASE_URL: postgres://postgres:test@localhost:5432/postgres
```

## Files

| File | What it is | Commit it? |
| --- | --- | --- |
| `.prescale/flows/<name>.json` | A recording, with secrets masked | Yes, if others should run it. Look through it first |
| `.prescale/<seed>.json` | A failure, with every event in order | Yes, to keep it as a test |
| `.prescale/runs/<seed>.json` | The newest replay of a seed | No |

In an event, `virtual_ts_ms` is simulated time, and `status` is `ok`, `429`, `500`, `disconnect` or `timeout`. A `timeout` means the app stopped waiting, though the service did the work. A database statement that failed has Postgres's own code instead, such as `23505`.

Under load, the smallest number of copies has to break twice before it is reported. If nothing breaks twice, the failure is still reported, with a note. On a machine that is very busy, a pass has to happen twice too.

## Known gaps

- Only HTTP servers can be tested. Put a script or an agent behind a route.
- WebSockets, gRPC and other HTTP/2-only services aren't supported.
- On macOS and Windows, Go apps ignore the certificate setting, so their HTTPS calls fail while recording.
- On macOS, PreScale can't notice calls that get past it.
- On Linux and Windows, a call that gets past PreScale to a service on the same machine can be too quick to notice.
- Postgres is the only database that PreScale controls. A replay lets the app use others, and can't order those calls.
- An app that builds its database address from settings such as `DB_HOST` connects past PreScale. On Linux and Windows, a note says so. Set `PGHOST` or `DATABASE_URL` instead.
- PreScale recognises ordinary SQL. A change made inside a database function shows up as a read, such as `SELECT place_order`.
- A signed webhook is turned away in a replay, because the signature is masked and the copies differ. Switch the check off in test mode.
- A login route itself can't be replayed, because the password in its body is masked.
- One request or response can be up to 10 MB.

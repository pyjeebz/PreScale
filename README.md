# PreScale

**Everything works at n = 1. Find what breaks at 1,000, before you deploy.**

You test a checkout by buying one mug. It works. Then fifty people buy a mug at the same moment, the payment service says "slow down", and your code answers by asking twelve times as often.

PreScale finds that on your own machine. It is like a fire drill for one request: it records the request once, then sends many copies through your app at the same moment, and plays the part of every outside service itself. No card is charged and no AI model is called.

```console
$ prescale amplify --at 100x --seed 4819
checking that the app still works the way it was recorded
  pass       1 copy
  pass       2 copies
  pass       4 copies
  pass       8 copies
  fail       16 copies
  fail       12 copies
  pass       10 copies
  fail       11 copies
FAIL  seed 4819  breaks at 11 copies  cause: load, over the limit of 10 calls at once  (1.0s)
      fine with up to 10

      retry_amplification  (http, req_7)
        One request called POST /v1/charges 12 times. The limit is 3x.
        fix: After a 429, wait as long as Retry-After says before trying again, and stop after 2 or 3 tries.

      saved  .prescale/4819.json
      after a fix, run:  prescale replay --seed 4819
```

The seed is the useful part. It brings back the same failure every time, so you can fix the code and prove that it's fixed.

**[Read the docs](https://prescale.dev/docs)**

## Try it

You need Go 1.26 or later, because the example is built from source:

```bash
git clone https://github.com/pyjeebz/PreScale && cd PreScale
go build -o prescale ./cmd/prescale
go build -o shop ./examples/buggy-checkout-agent
```

The example is a small shop with three bugs planted on purpose. It works offline. On Windows, build `prescale.exe` and `shop.exe`, and send the request with `Invoke-RestMethod`, as shown [below](#use-it-on-your-own-app).

**1. Record one request that works.** PreScale starts the app and waits.

```bash
./prescale record -- ./shop
```

In a second terminal, buy a mug. Port 19090 is PreScale, which passes the request on to the shop:

```bash
curl -d '{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}' http://127.0.0.1:19090/checkout
```

**2. Look for trouble.** The first command sends many customers at once, the second delivers the same request twice, and the third makes answers come too late:

```bash
./prescale amplify --at 100x --seed 4819
./prescale amplify --faults webhook-dup
./prescale amplify --faults timeout
```

**3. Fix it and prove it.** In `examples/buggy-checkout-agent/checkout.go`, change `chargeAttempts` from 12 to 3. Build the shop again, then:

```console
$ ./prescale replay --seed 4819
PASS  seed 4819  11 copies at once  (0.5s)
      most calls at once to one service: 11
      The same trouble happened again, and every rule held.
      note: 1 of 11 requests got an error reply. No rule covers that, but your users would see it.
```

The storm is gone. The note is honest about what's left: one customer still sees an error, because the shop gives up without waiting.

## Install it

There is no release yet, so build it as above. Once there is one, these install it.

Linux, macOS and WSL:

```bash
curl -fsSL https://prescale.dev/install | sh
```

Windows 10 and 11, in PowerShell:

```powershell
irm https://prescale.dev/install.ps1 | iex
```

Both check the download, and neither asks for administrator rights. `prescale` goes in `~/.local/bin`, or in `%LOCALAPPDATA%\Programs\prescale` on Windows, where that folder is also added to your `PATH`. Set `PRESCALE_INSTALL_DIR` to choose another folder, or `PRESCALE_VERSION` for an older release.

## Use it on your own app

Your app has to be an HTTP server that you can start with one command. Here it listens on port 3000:

```bash
prescale record --port 3000 -- npm start
prescale amplify --at 50x
```

While `record` waits, send your app one normal request through port 19090. In PowerShell, that can be `Invoke-RestMethod -Method Post -ContentType application/json -Body '{"cart_id":"cart_1"}' http://127.0.0.1:19090/checkout`.

`prescale init` writes a `prescale.yaml` with the settings people change most. Every setting is in [the docs](https://prescale.dev/docs/reference/settings).

**How calls are caught.** PreScale starts your app with settings that send its outside calls to PreScale instead. For HTTPS it makes a certificate that only your app trusts, for that run only. Nothing on your system changes.

| Your app uses | Caught |
| --- | --- |
| Node: `fetch`, axios, got, undici, Stripe's library, your own agents | Yes |
| Python: requests, httpx, boto3 | Yes |
| Python: aiohttp | Only with `trust_env=True` |
| Python: httpx with a transport of your own | No |
| Go: the default client | Yes, except calls to `localhost`. A name ending in `.localhost` works |
| Go: an `http.Transport` of your own | Only with `Proxy: http.ProxyFromEnvironment` |
| WebSockets, gRPC and other HTTP/2-only services | No |

On Linux and Windows, PreScale also watches for connections that get past it. If your app reaches the internet directly, PreScale stops the run and says where the connection went, because copies of that call would be real. On macOS it can't watch, so check that `record` lists every call you expect.

**Logins.** Secrets are never saved, so tell PreScale where to find one for replays:

```yaml
schema_version: "1"
target:
  replay_headers:
    authorization: "Bearer ${TEST_TOKEN}"
```

**Postgres.** PreScale also sits between your app and its Postgres database. Statements really run, one at a time, in an order the seed decides. It finds the address in `DATABASE_URL`, `PGHOST` or any variable with a `postgres://` address, in your terminal or in the app's `.env` file.

- Use a local test database. An address on the internet is refused, because copies would really write to it.
- Set `target.reset_cmd` to a command that empties the tables, such as `psql "$DATABASE_URL" -c "TRUNCATE orders"`. PreScale runs it before a recording and before each attempt. Otherwise rows from the last run can change the next one.
- Other databases aren't controlled. The app can use them, and the same advice applies.

**Copies.** Copy 1 is your recorded request. In the others, IDs such as `cart_id` get a number on the end, so they are different customers. Choose the fields with `amplify.vary`.

## Read the result

| Result | Exit code | Meaning |
| --- | --- | --- |
| `PASS` | 0 | Every rule held |
| `FAIL` | 1 | A rule broke, and the seed is saved |
| usage error | 2 | The command or the settings need fixing |
| environment error | 3 | The app crashed or can't be reached |
| `INCONCLUSIVE` | 4 | Nothing was proved. **It isn't a pass** |

Inconclusive matters. If a "fix" makes the app return early, the bug never gets a chance to appear. PreScale says so instead of turning green.

There are two kinds of run:

- **Load** is the default. The pretend services have real limits: with 10 calls allowed at once, the 11th gets a 429 and the 10th never does. The result is the smallest number of copies that breaks.
- **Faults** do one exact thing wrong, such as one late answer, with one copy. If one copy is enough to break something, PreScale says 1 and names the fault. It doesn't blame load.

## What it finds

| Problem | Example |
| --- | --- |
| `duplicate_side_effect` | The answer was late, the app tried again, and now there are two orders |
| `retry_amplification` | One busy moment turns into twelve times the traffic |
| `agent_loop_runaway` | A tool fails, nobody tells the model, and it asks for the same tool 25 times |
| `pool_starvation` | Requests queue for a database connection, because others hold theirs while waiting for a payment |

A row only counts once it is committed. An insert that was rolled back, or that `ON CONFLICT` turned away, isn't a duplicate.

## Use it with a coding agent

`prescale mcp` gives an agent four tools: list what is recorded, look for a failure, see how it happened, and replay it after a fix. Start the agent in your project's folder.

For Claude Code:

```bash
claude mcp add prescale -- prescale mcp
```

For Codex:

```bash
codex mcp add prescale -- prescale mcp
```

Other programs take the same thing as JSON, in a file such as `.mcp.json`:

```json
{ "mcpServers": { "prescale": { "command": "prescale", "args": ["mcp"] } } }
```

`prescale` has to be on your `PATH`; otherwise use its full path. A run can take two minutes and Codex stops waiting after one, so set `tool_timeout_sec = 180` for it. Agents that work in a terminal can use `--json` and [llms.txt](https://prescale.dev/llms.txt) instead.

## Use it on pull requests

Commit `.prescale/flows`, and GitHub can check every pull request. This works once there is a release:

```yaml
name: PreScale
on: pull_request

permissions:
  contents: read
  pull-requests: write          # so that it can comment

jobs:
  prescale:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - run: npm ci             # whatever your app needs before it can start
      - uses: pyjeebz/PreScale@v0.1.0
        with:
          args: amplify --at 50x --seed 1
      - uses: pyjeebz/PreScale@v0.1.0
        if: always()            # run it even if the first check failed
        with:
          args: amplify --faults webhook-dup --seed 1
```

If something breaks, the check fails, and a comment says what broke and how to reproduce it. The next run updates that comment. Always give a seed, so that every run tests the same schedule.

An inconclusive result fails the check too, because it proves nothing. All the settings are in [the docs](https://prescale.dev/docs/guides/pull-requests).

## Privacy

- Everything stays on your machine. PreScale has no account, no server and no telemetry.
- Passwords, tokens, cookies and API keys are masked before anything is saved. Names, emails and other ordinary data are **not** masked, so record with made-up customers or add fields under `redact`.
- SQL is saved without its values.
- During replays, keys for paid services in your app's environment are swapped for stand-ins.
- Recordings are in `.prescale/flows` and failures in `.prescale/<seed>.json`. Commit them if you want teammates and CI to replay them. `.prescale/runs` is scratch data.

## What it isn't

- **Not a load tester.** It doesn't measure speed or capacity. Use k6 or similar for that.
- **Not a full simulation.** It controls what happens at the edges of your app: which outside call is answered when, and how. It doesn't control your app's own threads, clock or random numbers. An app that waits a random time before a retry can still act in a different order.

## Licence

[MIT](LICENSE). The program also contains code from Go and from a YAML library, under [their own licences](THIRD_PARTY_NOTICES.md).

export const REPO_URL = "https://github.com/pyjeebz/PreScale";

// Set this to true on the day of the first release. Until then, the install commands stop
// with a message, and the page says so.
export const RELEASED = false;

export const INSTALL_UNIX = "curl -fsSL https://prescale.dev/install | sh";
export const INSTALL_WINDOWS = "irm https://prescale.dev/install.ps1 | iex";
export const INSTALL_COPIED = RELEASED
  ? "Copied install command ✓"
  : "Copied ✓ It works once v0.1.0 is out";

/** The command for the visitor's own system. Call it on a click, not while rendering. */
export function installCommand() {
  return /Windows/i.test(navigator.userAgent) ? INSTALL_WINDOWS : INSTALL_UNIX;
}

export const EXAMPLE_CMD =
  "git clone https://github.com/pyjeebz/PreScale && cd PreScale && go run ./examples/buggy-checkout-agent";

export const AGENT_PROMPT = `Use PreScale (prescale mcp) to find concurrency, retry, and fault bugs in this service:
1. Call prescale_list_flows, then prescale_amplify.
2. On FAIL (exit 1), call prescale_inspect_seed to read the virtual-time trace and recovery hint.
3. Patch the bug, rebuild if compiled, and call prescale_replay with the exact same seed.
4. Only report fixed on PASS (exit 0). Never treat INCONCLUSIVE (exit 4) as fixed.`;

export interface BoundaryItem {
  title: string;
  sub: string;
  desc: string;
  meta: string;
  hasDetail: boolean;
}

export const BOUNDARIES: BoundaryItem[] = [
  {
    title: "HTTP APIs",
    sub: "MITM proxy · zero pass-through",
    desc: "Records one live request through a local proxy, masks secrets on save, and serves every replayed copy offline. Unmatched calls fail cleanly.",
    meta: "INTERNAL/SEAM/HTTP · ZERO LIVE CALLS",
    hasDetail: true,
  },
  {
    title: "LLM Providers",
    sub: "OpenAI & Anthropic tool seams",
    desc: "Parses tool calls and provider errors deterministically so runaway agent loops reproduce on a single seed without spending a cent on tokens.",
    meta: "INTERNAL/SEAM/LLM · ZERO TOKEN SPEND",
    hasDetail: true,
  },
  {
    title: "Postgres Seam",
    sub: "Wire-level ordering & pool limits",
    desc: "Statements really execute against your local Postgres; the proxy controls ordering, pool slots, and fault injection without faking SQL.",
    meta: "INTERNAL/SEAM/PG · REAL TRANSACTIONS",
    hasDetail: true,
  },
  {
    title: "MCP Server",
    sub: "4 tools over stdio for agents",
    desc: "Serves prescale_list_flows, prescale_amplify, prescale_replay, and prescale_inspect_seed directly to Claude Code, Cursor, and other agents.",
    meta: "PRESCALE MCP · AGENT FIX LOOP",
    hasDetail: true,
  },
  {
    title: "Seeded Order",
    sub: "(virtual_ts, seq) deterministic",
    desc: "Feeds the app one event at a time and snaps delays to a 50ms clock grid. Ties break by seeded rank, never by goroutine arrival timing.",
    meta: "INTERNAL/SCHEDULER · 100/100 REPLAY",
    hasDetail: true,
  },
  {
    title: "Zero Live Calls",
    sub: "Unmatched calls fail cleanly",
    desc: "A call without a recording gets an error, never a pass-through. On Linux and Windows, a client that bypasses the proxy stops the run.",
    meta: "NO CARD CHARGED · NO MODEL CALLED",
    hasDetail: true,
  },
  {
    title: "Secret Redaction",
    sub: "Masked on every save",
    desc: "Authorization headers, cookies, API keys, tokens, and passwords are redacted automatically inside internal/store before anything hits disk.",
    meta: "INTERNAL/REDACT · NAMES AND EMAILS ARE KEPT",
    hasDetail: true,
  },
  {
    title: "Single Go Binary",
    sub: "< 25 MB · no telemetry",
    desc: "Zero accounts, zero hosted storage, zero Docker required. Starts in under 50ms and runs an example replay in under 3 seconds.",
    meta: "OFFLINE-FIRST · MIT LICENSE",
    hasDetail: false,
  },
];

export type CodeTabKey = "record" | "amplify" | "replay" | "mcp" | "yaml" | "ci";

export interface CodeTab {
  key: CodeTabKey;
  label: string;
  code: string;
}

export const CODE_TABS: CodeTab[] = [
  {
    key: "record",
    label: "RECORD",
    code: `# Start your app behind PreScale's local boundary proxy.
# Send one normal request; PreScale captures the flow & masks secrets.
prescale record --port 8080 --flow checkout -- ./my-checkout-app

# Send one working request through port 19090:
curl -d '{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}' \\
  http://127.0.0.1:19090/checkout

# Saved to .prescale/flows/checkout.json. Secrets are masked, but names
# and emails aren't, so look through it before you commit it.`,
  },
  {
    key: "amplify",
    label: "AMPLIFY",
    code: `# Sweep concurrency from 1x up to 100x under deterministic ceilings.
# Finds the smallest breaking copy count and writes .prescale/<seed>.json.
prescale amplify --flow checkout --at 100x --seed 4819

# Or inject an exact single fault (never random):
prescale amplify --flow checkout --faults timeout
prescale amplify --flow checkout --faults webhook-dup`,
  },
  {
    key: "replay",
    label: "REPLAY",
    code: `# After fixing the handler, rerun the exact failing schedule:
prescale replay --seed 4819 --json

# Exit codes (public contract for CI & coding agents):
#   0  pass          seam reached & every invariant held
#   1  fail          a rule broke; seed saved
#   4  inconclusive  fault/seam never reached. NOT fixed`,
  },
  {
    key: "mcp",
    label: "MCP",
    code: `// Add PreScale to Claude Code, Cursor, or any MCP client:
{
  "mcpServers": {
    "prescale": {
      "command": "prescale",
      "args": ["mcp"]
    }
  }
}

// Exposes: prescale_list_flows, prescale_amplify,
//          prescale_replay, prescale_inspect_seed`,
  },
  {
    key: "yaml",
    label: "PRESCALE.YAML",
    code: `schema_version: "1"
target:
  base_url: "http://127.0.0.1:8080"
  reset_cmd: "./scripts/reset-test-db.sh"
limits:
  max_in_flight: 10      # call #11 always gets 429
  retry_after_ms: 1000
seams:
  postgres:
    max_pool_size: 10
invariants:
  max_retry_amplification: 3
  allow_duplicate_side_effects: false
  max_pool_wait_ms: 500`,
  },
  {
    key: "ci",
    label: "CI",
    code: `# .github/workflows/prescale.yml
- name: Run PreScale deterministic gate
  uses: pyjeebz/PreScale@v0.1.0
  with:
    args: amplify --flow checkout --at 100x --seed 4819
  # Posts a structured PR comment with breaking concurrency,
  # violation hint, and a one-line local reproduce command.`,
  },
];

export type DetectorId = "duplicate" | "retry" | "agent" | "pool" | "faults";

export interface DetectorItem {
  id: DetectorId;
  title: string;
  folio: string;
  teaser: string;
  eyebrow: string;
  diagramTitle: string;
  hint: string;
}

export const DETECTORS: DetectorItem[] = [
  {
    id: "duplicate",
    title: "Duplicate side effects",
    folio: "1",
    teaser:
      "Timeouts or duplicate webhook deliveries that charge a card or insert a row twice without an idempotency key.",
    eyebrow: "DETECTOR 01 · DUPLICATE_SIDE_EFFECT",
    diagramTitle: "Duplicate order on timeout retry",
    hint: "HINT · Send the same Idempotency-Key derived from cart_id on every try",
  },
  {
    id: "retry",
    title: "Retry storms",
    folio: "2",
    teaser:
      "Tight retry loops that ignore Retry-After on 429 ceilings and multiply traffic past your limit.",
    eyebrow: "DETECTOR 02 · RETRY_AMPLIFICATION",
    diagramTitle: "Tight retry loop under 429 ceiling",
    hint: "HINT · Honor Retry-After header, add backoff & stop after 2–3 tries",
  },
  {
    id: "agent",
    title: "Runaway agent loops",
    folio: "3",
    teaser:
      "Swallowed tool errors that leave an LLM invoking the exact same tool call over and over.",
    eyebrow: "DETECTOR 03 · AGENT_LOOP_RUNAWAY",
    diagramTitle: "Swallowed tool error triggers loop",
    hint: "HINT · Return tool errors to the model & exit after 2–3 failures",
  },
  {
    id: "pool",
    title: "Postgres pool starvation",
    folio: "4",
    teaser:
      "Holding a database transaction open across slow external HTTP or LLM calls until queued queries starve.",
    eyebrow: "DETECTOR 04 · POOL_STARVATION",
    diagramTitle: "Transaction held across slow HTTP call",
    hint: "HINT · Move POST /v1/charges outside the database transaction",
  },
  {
    id: "faults",
    title: "Deterministic fault profiles",
    folio: "5",
    teaser:
      "Exact single faults, never decided by chance: timeout, disconnect, webhook-dup, rate-limit and server-error.",
    eyebrow: "FAULT PROFILES · ZERO RANDOMNESS",
    diagramTitle: "Exact fault derived from (seed, call identity)",
    hint: "HINT · Adding a call in a fix never shifts which later calls fault",
  },
];

export interface TerminalLine {
  text: string;
  tone: "primary" | "muted" | "subtle" | "warn" | "fault" | "blue" | "pass";
  bold?: boolean;
  isCmd?: boolean;
  cursor?: boolean;
}

export const TERMINAL_LINES: TerminalLine[] = [
  { text: "$ prescale amplify --at 100x --seed 4819", tone: "primary", isCmd: true },
  { text: "checking that the app still works the way it was recorded", tone: "subtle" },
  { text: "  pass       1 copy", tone: "muted" },
  { text: "  pass       2 copies", tone: "muted" },
  { text: "  pass       4 copies", tone: "muted" },
  { text: "  pass       8 copies", tone: "muted" },
  { text: "  fail       16 copies", tone: "warn" },
  { text: "  fail       12 copies", tone: "warn" },
  { text: "  pass       10 copies", tone: "muted" },
  { text: "  fail       11 copies", tone: "fault" },
  {
    text: "FAIL  seed 4819  breaks at 11 copies  cause: load, over the limit of 10 calls at once  (1.0s)",
    tone: "fault",
    bold: true,
  },
  { text: "      fine with up to 10", tone: "muted" },
  { text: "      retry_amplification  (http, req_7)", tone: "primary" },
  { text: "        One request called POST /v1/charges 12 times. The limit is 3x.", tone: "primary" },
  {
    text: "        fix: After a 429, wait as long as Retry-After says before trying again, and stop after 2 or 3 tries.",
    tone: "blue",
  },
  { text: "      saved  .prescale/4819.json", tone: "subtle" },
  { text: "", tone: "primary" },
  { text: "# after changing 12 tries to 3", tone: "subtle" },
  { text: "$ prescale replay --seed 4819", tone: "primary", isCmd: true },
  { text: "PASS  seed 4819  11 copies at once  (0.2s)", tone: "pass", bold: true },
  { text: "      The same trouble happened again, and every rule held.", tone: "pass", cursor: true },
];

export const SPECS: { label: string; value: string }[] = [
  { label: "Replay consistency (same seed)", value: "100 / 100" },
  { label: "Single Go binary size", value: "< 25 MB" },
  { label: "Cold startup overhead", value: "< 50 ms" },
  { label: "Example checkout replay", value: "< 3 sec" },
  { label: "Strict exit code contract", value: "0 · 1 · 2 · 3 · 4" },
];

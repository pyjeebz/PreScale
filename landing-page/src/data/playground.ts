// The shops of the playground. Each is the code of a model in internal/playground/shops.go,
// so a change here needs the same change there. The first value of a choice is the bug.

/** Part of a line: plain text, or something the visitor can change by clicking it. */
export type Part = string | { choice: string; label: string; text: Record<string, string> };

export interface Shop {
  id: string;
  title: string;
  teaser: string;
  bug: string;
  most: number;
  start: Record<string, string>;
  /** A choice that belongs to the command and not to the code. */
  faults?: { value: string; label: string }[];
  code: Part[][];
}

export const SEED = 4819;

export const SHOPS: Shop[] = [
  {
    id: "storm",
    title: "Retry storm",
    teaser: "The bank says slow down. The shop doesn't.",
    bug: "One customer pays fine, and so do ten. The bank takes 10 payments at once and answers number 11 with a 429.",
    most: 20,
    start: { tries: "12", wait: "no", start: "run" },
    code: [
      ['app.post("/checkout", async (req, res) => {'],
      [
        "  ",
        {
          choice: "start",
          label: "Return early",
          text: { run: '// return res.send("ok")', return: 'return res.send("ok")' },
        },
      ],
      ["  let paid = false"],
      ["  for (let i = 0; i < ", { choice: "tries", label: "Number of tries", text: { "12": "12", "3": "3" } }, " && !paid; i++) {"],
      ["    const r = await charge(req.cart)"],
      ["    if (r.status !== 429) paid = true"],
      ["    else ", { choice: "wait", label: "Wait before the next try", text: { no: "continue", yes: "await sleep(r.retryAfter)" } }],
      ["  }"],
      ["  if (!paid) return res.sendStatus(503)"],
      ["  await saveOrder(req.cart)"],
      ['  res.send("ok")'],
      ["})"],
    ],
  },
  {
    id: "double",
    title: "Double order",
    teaser: "One click, two orders.",
    bug: "Webhooks can arrive twice, and an answer can get lost. If the shop then does its work again, the customer gets two of everything.",
    most: 1,
    start: { key: "none", faults: "webhook-dup" },
    faults: [
      { value: "webhook-dup", label: "webhook-dup" },
      { value: "timeout", label: "timeout" },
    ],
    code: [
      ['app.post("/checkout", async (req, res) => {'],
      ["  const { cart } = req.body"],
      [""],
      ["  // twice() waits 250 ms, then tries once more"],
      ["  await twice(() =>"],
      ["    charge(cart, { key: `charge-${cart.id}` }))"],
      ["  await twice(() =>"],
      [
        "    saveOrder(cart, { ",
        { choice: "key", label: "Idempotency key", text: { none: "key: undefined", cart: "key: `order-${cart.id}`" } },
        " }))",
      ],
      [""],
      ['  res.send("ok")'],
      ["})"],
    ],
  },
  {
    id: "agent",
    title: "Runaway agent",
    teaser: "The tool fails. Nobody tells the model.",
    bug: "The model asks for the stock, the stock service is down, and the error is thrown away. So the model asks again, and every turn costs money.",
    most: 1,
    start: { error: "drop", turns: "25" },
    code: [
      ['app.post("/agent", async (req, res) => {'],
      ["  const chat = [req.body.question]"],
      ["  for (let i = 0; i < ", { choice: "turns", label: "Most turns", text: { "25": "25", "3": "3" } }, "; i++) {"],
      ["    const reply = await askModel(chat)"],
      ["    if (reply.done) return res.send(reply.text)"],
      ["    try {"],
      ["      chat.push(await checkStock(reply.sku))"],
      ["    } catch (err) {"],
      ["      ", { choice: "error", label: "What happens to the error", text: { drop: "// ignore it", tell: "chat.push(toolError(err))" } }],
      ["    }"],
      ["  }"],
      ["  res.sendStatus(502)"],
      ["})"],
    ],
  },
  {
    id: "pool",
    title: "Empty pool",
    teaser: "Everyone waits for a database connection.",
    bug: "There are 10 database connections. Each customer holds one while the bank thinks for 300 ms, so the rest of the queue waits.",
    most: 40,
    start: { charge: "inside" },
    code: [
      ['app.post("/orders", async (req, res) => {'],
      ["  const { cart } = req.body"],
      ["  // after a 429, charge() waits and tries again"],
      ["  ", { choice: "charge", label: "Move the payment into the transaction", text: { outside: "await charge(cart)" } }],
      ["  await db.transaction(async (tx) => {"],
      ["    ", { choice: "charge", label: "Move the payment out of the transaction", text: { inside: "await charge(cart)" } }],
      ["    await tx.insert(orders, cart)"],
      ["  })"],
      ['  res.send("ok")'],
      ["})"],
    ],
  },
];

/** What a link to the playground says after the #, such as storm/4819/tries=3. */
export function toHash(shop: Shop, seed: number, choices: Record<string, string>) {
  const changed = Object.keys(shop.start)
    .filter((name) => choices[name] !== shop.start[name])
    .map((name) => `${name}=${choices[name]}`);
  return ["#" + shop.id, seed, ...changed].join("/");
}

/** Reads such a link. Anybody can edit one, so whatever doesn't fit is left out. */
export function fromHash(hash: string) {
  const [id, seed, ...changed] = hash.replace(/^#/, "").split("/");
  const shop = SHOPS.find((s) => s.id === id);
  if (!shop) return null;
  const choices = { ...shop.start };
  for (const part of changed) {
    const [name, value] = part.split("=");
    if (values(shop, name).includes(value)) choices[name] = value;
  }
  return { shop, choices, seed: /^\d{1,9}$/.test(seed ?? "") ? Number(seed) : SEED };
}

/** All values of a choice. */
export function values(shop: Shop, name: string): string[] {
  if (name === "faults") return shop.faults?.map((f) => f.value) ?? [];
  const parts = shop.code.flat().filter((p) => typeof p !== "string" && p.choice === name);
  return parts.flatMap((p) => Object.keys((p as Exclude<Part, string>).text));
}

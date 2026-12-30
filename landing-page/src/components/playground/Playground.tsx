"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { INSTALL_COPIED, installCommand } from "@/data/content";
import { fromHash, SEED, type Shop, SHOPS, toHash } from "@/data/playground";
import { type EngineRequest, type Failure, type Result, type Step, useEngine } from "@/lib/engine";
import { useSite } from "@/lib/site";
import { FooterSection } from "../FooterSection";
import { Navbar } from "../Navbar";
import { Toast } from "../Toast";
import { Search } from "./Search";
import { ShopCode } from "./ShopCode";
import { Trace } from "./Trace";

/** Each attempt stays on the screen this long, or the search is over before it is seen. */
const PACE_MS = 260;

const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms));
const calm = () => window.matchMedia("(prefers-reduced-motion: reduce)").matches;

interface Run {
  replay: boolean;
  steps: Step[];
  result: Result | null;
  error: string;
}

const people = (n: number) => (n === 1 ? "1 customer" : `${n} customers`);

/** The outcome in one big line and one small one. */
function verdict(run: Run, result: Result, most: number) {
  if (result.status === "fail") {
    if (run.replay) return ["Same seed, same break", result.violations?.[0]?.message ?? ""];
    const what = most === 1 ? "Breaks at 1 copy" : `Breaks at ${result.copies} copies`;
    return [what, result.violations?.[0]?.message ?? ""];
  }
  if (result.status === "inconclusive") return ["Can't tell. Not fixed.", result.advice];
  if (!run.replay) return [most === 1 ? "Nothing broke" : `Fine with up to ${result.copies} copies`, result.advice || "Every rule held."];
  return ["Fixed", result.advice];
}

export function Playground() {
  const { isDark, toggleTheme, toast, copy } = useSite();
  const { state, run: ask } = useEngine();
  const [shop, setShop] = useState<Shop>(SHOPS[0]);
  const [choices, setChoices] = useState(SHOPS[0].start);
  const [seed, setSeed] = useState(SEED);
  const [seedText, setSeedText] = useState(String(SEED));
  const [run, setRun] = useState<Run | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [found, setFound] = useState<Step[]>([]); // the search that found the failure
  const turn = useRef(0);
  const panel = useRef<HTMLDivElement | null>(null);
  const stage = useRef<HTMLDivElement | null>(null);

  const start = useCallback(
    async (request: EngineRequest) => {
      const mine = ++turn.current;
      const show = (next: (r: Run) => Run) => turn.current === mine && setRun((r) => (r ? next(r) : r));
      setRun({ replay: !!request.replay, steps: [], result: null, error: "" });

      // The outcome is at the bottom, and on a phone the code is above all of it.
      const wide = window.matchMedia("(min-width: 1024px)").matches;
      if (wide) panel.current?.scrollIntoView({ block: "nearest" });
      else stage.current?.scrollIntoView({ block: "start" });

      const steps: Step[] = [];
      let shown = Promise.resolve();
      try {
        const result = await ask(request, (step) => {
          steps.push(step);
          shown = shown.then(async () => {
            if (turn.current !== mine) return;
            show((r) => ({ ...r, steps: [...r.steps, step] }));
            await sleep(calm() ? 0 : PACE_MS);
          });
        });
        await shown;
        show((r) => ({ ...r, result }));
        if (turn.current === mine && !request.replay && result.status === "fail") {
          setFound(steps);
          setFailure({ copies: result.copies, faults: result.faults, rule: result.violations?.[0]?.type ?? "" });
        }
      } catch (e) {
        show((r) => ({ ...r, error: (e as Error).message }));
      }
    },
    [ask]
  );

  const search = useCallback(
    (s: Shop, c: Record<string, string>, n: number) => {
      setFailure(null);
      setSeed(n);
      setSeedText(String(n));
      window.history.replaceState(null, "", toHash(s, n, c));
      start({ shop: s.id, choices: c, seed: n });
    },
    [start]
  );

  // Somebody who sends a link wants the other person to see what happens, so it starts by itself.
  useEffect(() => {
    const open = () => {
      const link = fromHash(window.location.hash);
      if (!link) return;
      setShop(link.shop);
      setChoices(link.choices);
      search(link.shop, link.choices, link.seed);
    };
    open();
    window.addEventListener("hashchange", open);
    return () => window.removeEventListener("hashchange", open);
  }, [search]);

  const pick = (s: Shop) => {
    turn.current++;
    setShop(s);
    setChoices(s.start);
    setRun(null);
    setFailure(null);
    window.history.replaceState(null, "", toHash(s, seed, s.start));
  };

  const change = (name: string, value: string) => {
    const next = { ...choices, [name]: value };
    setChoices(next);
    window.history.replaceState(null, "", toHash(shop, seed, next));
    if (name === "faults") return search(shop, next, seed);
    if (failure) start({ shop: shop.id, choices: next, seed, replay: failure });
    else if (run) search(shop, next, seed);
  };

  const typedSeed = () => {
    const n = /^\d{1,9}$/.test(seedText) ? Number(seedText) : seed;
    if (n !== seed) search(shop, choices, n);
    else setSeedText(String(seed));
  };

  const result = run?.result ?? null;
  const running = !!run && !result && !run.error;
  const attempt = result ?? run?.steps.at(-1) ?? null;
  const [title, detail] = run && result ? verdict(run, result, shop.most) : ["", ""];
  const tone = !result ? "" : result.status === "fail" ? "var(--ps-fault)" : result.status === "pass" ? "var(--ps-pass)" : "var(--ps-warn)";
  const exit = !result ? "" : result.status === "pass" ? "exit 0" : result.status === "fail" ? "exit 1" : "exit 4";

  return (
    <div className="min-h-screen w-full">
      <Navbar isDark={isDark} onToggleTheme={toggleTheme} onCopy={copy} />

      <main className="mx-auto max-w-7xl px-4 pb-28 pt-10 sm:px-6 sm:pt-12">
        <div className="mb-10 text-center">
          <h1 className="font-serif-display mb-4 whitespace-nowrap text-[min(13vw,76px)] font-normal leading-[1.03]">Break the shop</h1>
          <p className="mx-auto max-w-[460px] text-base lg:max-w-none leading-[1.6] sm:text-lg" style={{ color: "var(--ps-muted-fg)" }}>
            Pick a bug and run PreScale on it. Then fix the code, and the same seed runs again to see if it held.
          </p>
        </div>

        <div ref={panel} className="scroll-mt-[76px] border" style={{ borderColor: "var(--ps-border)" }}>
          <div className="grid grid-cols-2 lg:grid-cols-4" role="group" aria-label="Pick a bug">
            {SHOPS.map((s, i) => (
              <button
                key={s.id}
                type="button"
                aria-pressed={s.id === shop.id}
                onClick={() => pick(s)}
                className={`shop-tab hover-surface relative cursor-pointer border-b px-4 py-5 text-left sm:px-5 ${i % 2 ? "" : "border-r"} ${i < 3 ? "lg:border-r" : ""}`}
                style={{ borderColor: "var(--ps-border)" }}
              >
                <span className="mb-1 block text-[15px] font-medium">{s.title}</span>
                <span className="block text-xs leading-relaxed" style={{ color: "var(--ps-muted-fg)" }}>
                  {s.teaser}
                </span>
              </button>
            ))}
          </div>

          <div className="grid lg:grid-cols-[minmax(0,5fr)_minmax(0,7fr)]">
            {/* The code */}
            <div className="flex min-w-0 flex-col border-b lg:border-b-0 lg:border-r" style={{ borderColor: "var(--ps-border)" }}>
              <p className="border-b px-5 py-4 text-sm leading-relaxed" style={{ borderColor: "var(--ps-border)", color: "var(--ps-muted-fg)" }}>
                {shop.bug}
              </p>
              <ShopCode shop={shop} choices={choices} onChange={change} />
              <p className="mt-auto px-5 pb-5 text-xs leading-relaxed" style={{ color: "var(--ps-subtle-fg)" }}>
                Click the <span className="code-chip-example">marked code</span> to change it.
              </p>
            </div>

            {/* What PreScale does with it */}
            <div ref={stage} className="flex min-w-0 scroll-mt-[76px] flex-col">
              <div
                className="font-mono-code flex flex-wrap items-center gap-x-2 gap-y-2 border-b px-5 py-3.5 text-[12px] sm:text-[13px]"
                style={{ borderColor: "var(--ps-border)" }}
              >
                <span aria-hidden="true" style={{ color: "var(--ps-subtle-fg)" }}>
                  $
                </span>
                {run?.replay ? (
                  <span>prescale replay</span>
                ) : (
                  <>
                    <span>prescale amplify</span>
                    {shop.faults ? (
                      <label className="inline-flex items-center gap-2">
                        --faults
                        <select
                          value={choices.faults}
                          onChange={(e) => change("faults", e.target.value)}
                          className="code-chip cursor-pointer appearance-none bg-transparent"
                        >
                          {shop.faults.map((f) => (
                            <option key={f.value} value={f.value}>
                              {f.label}
                            </option>
                          ))}
                        </select>
                      </label>
                    ) : (
                      <span>{shop.most > 1 ? `--at ${shop.most}x` : "--faults server-error"}</span>
                    )}
                  </>
                )}
                <label className="inline-flex items-center gap-2">
                  --seed
                  <input
                    value={seedText}
                    onChange={(e) => setSeedText(e.target.value.replace(/\D/g, "").slice(0, 9))}
                    onBlur={typedSeed}
                    onKeyDown={(e) => e.key === "Enter" && e.currentTarget.blur()}
                    inputMode="numeric"
                    size={Math.max(4, seedText.length)}
                    className="code-chip w-auto bg-transparent"
                    style={{ width: `${Math.max(4, seedText.length) + 1.4}ch` }}
                  />
                </label>
                <button
                  type="button"
                  aria-label="Try another seed"
                  title="Another seed"
                  onClick={() => search(shop, choices, 1000 + Math.floor(Math.random() * 9000))}
                  disabled={state !== "ready"}
                  className="pressable hover-surface flex h-8 w-8 cursor-pointer items-center justify-center rounded-full disabled:cursor-default disabled:opacity-40"
                >
                  <svg width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.3" aria-hidden="true">
                    <rect x="2" y="2" width="12" height="12" rx="2.6" />
                    <path d="M5.4 5.4h.01M10.6 5.4h.01M8 8h.01M5.4 10.6h.01M10.6 10.6h.01" strokeWidth="1.9" strokeLinecap="round" />
                  </svg>
                </button>
                <button
                  type="button"
                  onClick={() => search(shop, choices, seed)}
                  disabled={state !== "ready" || running}
                  className="pressable hover-dim ml-auto h-8 cursor-pointer rounded-full px-4 font-sans text-sm font-semibold disabled:cursor-default disabled:opacity-50"
                  style={{ backgroundColor: "var(--ps-primary)", color: "var(--ps-primary-fg)", fontFamily: "var(--font-geist-sans)" }}
                >
                  {state === "loading" ? "Loading…" : running ? "Running…" : run ? "Search again" : "Run"}
                </button>
              </div>

              <div className="flex flex-1 flex-col px-5 pb-5 pt-4">
                {run &&
                  (run.replay ? (
                    <Search steps={found} most={shop.most} replay={result?.status ?? null} />
                  ) : (
                    <Search steps={run.steps} most={shop.most} />
                  ))}
                {attempt ? (
                  <Trace
                    key={result ? `${turn.current}` : "searching"}
                    attempt={attempt}
                    play={!!result}
                  />
                ) : (
                  <div className="flex min-h-[420px] flex-1 flex-col items-center justify-center text-center text-sm" style={{ color: "var(--ps-muted-fg)" }}>
                    {state === "broken" || run?.error ? (
                      <span role="alert">{run?.error || "PreScale couldn't start in this browser."}</span>
                    ) : running ? (
                      <span>{state === "loading" ? "Loading PreScale" : "Sending the first copy"}</span>
                    ) : (
                      <span className="max-w-[300px] leading-relaxed">
                        PreScale sends more and more copies of one request, until something breaks.
                      </span>
                    )}
                  </div>
                )}
              </div>

            </div>
          </div>

          <div className="min-h-[132px] border-t" style={{ borderColor: "var(--ps-border)" }} aria-live="polite">
            {result && (
              <div key={turn.current} className="verdict-in grid gap-3 px-5 py-6 lg:grid-cols-[minmax(0,5fr)_minmax(0,7fr)] lg:gap-0 lg:px-0">
                <div className="flex flex-wrap items-baseline justify-between gap-x-4 lg:block lg:px-5">
                  <h2 className="font-serif-display text-[32px] font-normal leading-[1.1] sm:text-[38px]" style={{ color: tone }}>
                    {title}
                  </h2>
                  <span className="font-mono-code text-[11px] lg:mt-2 lg:block" style={{ color: "var(--ps-subtle-fg)" }}>
                    {exit}
                  </span>
                </div>
                <div className="max-w-[640px] space-y-1.5 text-sm leading-relaxed lg:px-5 lg:pt-2">
                  <p>{detail}</p>
                  {result.status === "fail" && <p style={{ color: "var(--ps-blue)" }}>{result.violations?.[0]?.recovery_hint}</p>}
                  {result.status === "pass" && result.errors > 0 && (
                    <p style={{ color: "var(--ps-muted-fg)" }}>
                      {people(result.errors)} of {result.copies} still got an error page, though. Can you get that to zero?
                    </p>
                  )}
                </div>
              </div>
            )}
          </div>
        </div>

        <div className="mt-6 flex flex-wrap items-start justify-between gap-x-10 gap-y-5">
          <p className="max-w-[620px] text-sm leading-relaxed" style={{ color: "var(--ps-muted-fg)" }}>
            The scheduler and the rules here are PreScale&apos;s own, compiled for the browser. The shop is a small model of the
            code you see. The command line tool does the same to your real app, through a proxy.
          </p>
          <div className="flex flex-wrap gap-2.5">
            <button
              type="button"
              onClick={() => copy(window.location.origin + "/playground" + toHash(shop, seed, choices), "Copied link ✓ It opens with this seed")}
              className="pressable hover-surface h-10 cursor-pointer rounded-full border px-5 text-sm font-semibold"
              style={{ borderColor: "var(--ps-border-strong)" }}
            >
              Copy link to this run
            </button>
            <button
              type="button"
              onClick={() => copy(installCommand(), INSTALL_COPIED)}
              className="pressable hover-dim h-10 cursor-pointer rounded-full px-5 text-sm font-semibold"
              style={{ backgroundColor: "var(--ps-primary)", color: "var(--ps-primary-fg)" }}
            >
              Run it on your app
            </button>
          </div>
        </div>
      </main>

      <FooterSection onCopy={copy} />
      <Toast message={toast} />
    </div>
  );
}

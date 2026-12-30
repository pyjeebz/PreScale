"use client";

import { useMemo, useState } from "react";
import type { Attempt, TraceEvent } from "@/lib/engine";

/**
 * How one call looks. Only what broke the rule is blue. The rest is told apart by how dark
 * or how filled it is. The order here is the order of the legend.
 */
const KINDS = {
  broken: { label: "broke the rule", fill: "var(--ps-blue)" },
  blocker: { label: "kept it waiting", fill: "var(--ps-bg)", stroke: "var(--ps-blue)" },
  refused: { label: "turned away (429)", fill: "var(--ps-fg)" },
  failed: { label: "failed on purpose", fill: "var(--ps-bg)", stroke: "var(--ps-fg)" },
  queued: { label: "waiting for a connection", fill: "url(#waiting)" },
  call: { label: "answered", fill: "var(--ps-bar)" },
  holding: { label: "holding a connection", fill: "color-mix(in srgb, var(--ps-fg) 13%, transparent)" },
} satisfies Record<string, { label: string; fill: string; stroke?: string }>;

const strokeOf = (kind: Kind) => ("stroke" in KINDS[kind] ? (KINDS[kind] as { stroke: string }).stroke : undefined);

type Kind = keyof typeof KINDS;

interface Bar {
  event: TraceEvent;
  kind: Kind;
  row: number;
  from: number;
  to: number;
}

const HEIGHT = 290;
const LABEL = 148;

/**
 * Lays out the events: one row for each customer, or for each service if there is just one.
 * Calls to one service at the same time get rows of their own, so that both can be seen.
 */
function layOut({ events, violations }: Attempt) {
  const all = events ?? [];
  const broken = new Set(violations?.[0]?.event_ids);
  const culprit = violations?.[0]?.logical_request_id;
  const single = new Set(all.map((e) => e.logical_request_id)).size < 2;
  const keyOf = (e: TraceEvent) => (single ? e.operation : e.logical_request_id);
  const lanes = new Map<string, number[]>(); // when each row of a service is free again
  const laneOf = new Map<string, number>();
  for (const e of all) {
    const ends = lanes.get(keyOf(e)) ?? [];
    const free = single ? ends.findIndex((end) => end <= e.virtual_ts_ms) : 0;
    const lane = free < 0 ? ends.length : free;
    ends[lane] = e.virtual_ts_ms + e.duration_ms;
    lanes.set(keyOf(e), ends);
    laneOf.set(e.id, lane);
  }
  const rows = [...lanes].flatMap(([key, ends]) => ends.map((_, lane) => ({ key, lane })));
  const first = new Map<string, number>();
  rows.forEach(({ key, lane }, i) => lane === 0 && first.set(key, i));
  const rowOf = (e: TraceEvent) => (first.get(keyOf(e)) ?? 0) + (laneOf.get(e.id) ?? 0);
  const end = Math.max(1, ...all.map((e) => e.virtual_ts_ms + e.duration_ms));

  const bars: Bar[] = [];
  const began = new Map<string, number>();
  for (const event of all) {
    if (event.direction === "inbound" && !single) continue;
    const from = event.virtual_ts_ms;
    const to = from + event.duration_ms;
    const at = { event, row: rowOf(event), from, to };
    if (event.operation === "BEGIN") began.set(event.logical_request_id, to);
    if (event.operation === "COMMIT") {
      const start = began.get(event.logical_request_id) ?? from;
      bars.unshift({ ...at, from: start, kind: "holding" }); // drawn first, so below the calls
    }
    let kind: Kind = "call";
    if (broken.has(event.id)) kind = event.logical_request_id === culprit ? "broken" : "blocker";
    else if (event.status === "429") kind = "refused";
    else if (event.injected_fault && event.injected_fault !== "duplicate_webhook") kind = "failed";
    else if (event.waited_ms) kind = "queued";
    bars.push({ ...at, kind });
  }
  const guilty = new Set(all.filter((e) => broken.has(e.id) && e.logical_request_id === culprit).map(keyOf));
  return { all, rows, rowOf, bars, end, single, guilty };
}

function step(end: number) {
  const rough = end / 5;
  const ten = 10 ** Math.floor(Math.log10(rough));
  return [1, 2, 5, 10].map((n) => n * ten).find((n) => n >= rough) ?? rough;
}

interface TraceProps {
  attempt: Attempt;
  /** Draws it from left to right, instead of all at once. */
  play: boolean;
}

export function Trace({ attempt, play }: TraceProps) {
  const [over, setOver] = useState<number | null>(null);
  const { all, rows, rowOf, bars, end, single, guilty } = useMemo(() => layOut(attempt), [attempt]);

  const height = Math.min(single ? 40 : 30, HEIGHT / rows.length);
  const top = (HEIGHT - height * rows.length) / 2;
  const percent = (ms: number) => `${(ms / end) * 100}%`;
  const ticks: number[] = [];
  for (let ms = 0; ms <= end * 0.94; ms += step(end)) ticks.push(ms);
  const kinds = (Object.keys(KINDS) as Kind[]).filter((k) => bars.some((b) => b.kind === k));
  const hovered = over === null ? null : bars[over];

  return (
    <figure className="m-0">
      <div className="relative flex" style={{ height: HEIGHT }}>
        <div className="relative w-[92px] shrink-0 sm:w-[var(--label)]" style={{ "--label": `${LABEL}px` } as React.CSSProperties}>
          {rows.map(({ key, lane }, i) =>
            lane === 0 && (height >= 13 || guilty.has(key)) ? (
              <div
                key={key}
                className="font-mono-code absolute right-3 max-w-full truncate text-[10px] leading-none sm:text-[11px]"
                style={{
                  top: top + height * (i + 0.5) - 5,
                  color: guilty.has(key) ? "var(--ps-fg)" : "var(--ps-subtle-fg)",
                  fontWeight: guilty.has(key) ? 600 : 400,
                }}
              >
                {single ? key.replace(/^(GET|POST) /, "") : key}
              </div>
            ) : null
          )}
        </div>

        <div className="relative min-w-0 flex-1">
          <svg
            className="absolute inset-0 h-full w-full overflow-visible"
            role="img"
            aria-label={`The calls of ${attempt.copies === 1 ? "1 customer" : `${attempt.copies} customers`} over ${end} ms.`}
            onPointerLeave={() => setOver(null)}
          >
            <defs>
              <pattern id="waiting" width="4" height="4" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
                <rect width="1.4" height="4" fill="var(--ps-bar)" />
              </pattern>
            </defs>
            {ticks.map((ms) => (
              <line key={ms} x1={percent(ms)} x2={percent(ms)} y1="0" y2="100%" stroke="var(--ps-border)" />
            ))}
            <g className={play ? "trace-play" : undefined}>
              {!single &&
                all
                  .filter((e) => e.direction === "inbound")
                  .map((e, i) => {
                    const y = top + height * (rowOf(e) + 0.5);
                    const to = e.virtual_ts_ms + e.duration_ms;
                    return (
                      <g key={e.id + i}>
                        <line x1={percent(e.virtual_ts_ms)} x2={percent(to)} y1={y} y2={y} stroke="var(--ps-border-strong)" />
                        {e.status.startsWith("5") && (
                          <text x={percent(to)} dx="7" y={y + 3.5} className="font-mono-code text-[10px]" fill="var(--ps-muted-fg)">
                            {e.status}
                          </text>
                        )}
                      </g>
                    );
                  })}
              {bars.map((b, i) => {
                const thick = b.kind === "holding" ? 0.86 : b.kind === "broken" ? 0.66 : 0.42;
                const h = Math.max(2, Math.min(height * thick, b.kind === "holding" ? 26 : 20));
                return (
                  <rect
                    key={b.event.id + b.kind}
                    x={percent(b.from)}
                    style={{ width: `max(3px, ${percent(b.to - b.from)})` }} // a quick call must still be seen
                    y={top + height * (b.row + 0.5) - h / 2}
                    height={h}
                    rx={Math.min(2, h / 2)}
                    fill={KINDS[b.kind].fill}
                    fillOpacity={over === null || over === i ? 1 : 0.55}
                    stroke={strokeOf(b.kind) ?? "var(--ps-bg)"}
                    strokeWidth={b.kind === "holding" ? 0 : 1}
                    onPointerEnter={() => setOver(i)}
                  />
                );
              })}
            </g>
          </svg>
          {play && <div aria-hidden="true" className="trace-head absolute inset-y-0 w-px" />}
        </div>
      </div>

      <div className="font-mono-code relative ml-[92px] h-6 border-t pt-1.5 text-[10px] sm:ml-[148px]" style={{ borderColor: "var(--ps-border-strong)", color: "var(--ps-subtle-fg)" }}>
        {ticks.map((ms, i) => (
          <span key={ms} className="absolute" style={{ left: percent(ms), transform: i ? "translateX(-50%)" : undefined }}>
            {i ? ms : "0 ms"}
          </span>
        ))}
      </div>

      <figcaption className="mt-3 flex min-h-[20px] flex-wrap gap-x-4 gap-y-1 text-xs" style={{ color: "var(--ps-muted-fg)" }}>
        {hovered ? (
          <span className="font-mono-code text-[11px]">
            {hovered.event.logical_request_id} · {hovered.event.operation} · {hovered.from} to {hovered.to} ms ·{" "}
            {hovered.kind === "holding" ? "holding a connection" : hovered.event.waited_ms ? `waited ${hovered.event.waited_ms} ms` : hovered.event.status}
          </span>
        ) : (
          kinds.map((k) => (
            <span key={k} className="inline-flex items-center gap-1.5">
              <svg width="13" height="9" aria-hidden="true">
                <rect x="0.5" y="0.5" width="12" height="8" rx="2" fill={KINDS[k].fill} stroke={strokeOf(k) ?? "none"} />
              </svg>
              {KINDS[k].label}
            </span>
          ))
        )}
      </figcaption>
    </figure>
  );
}

"use client";

import type { Status, Step } from "@/lib/engine";

interface SearchProps {
  steps: Step[];
  most: number;
  /** During a replay: how it went, or null while it runs. Only the last attempt is replayed. */
  replay?: Status | null;
}

/**
 * The attempts of a search so far: on a ruler of copies, or as a list of faults. Hollow is a
 * pass and filled is a failure. Only the newest failure is blue.
 */
export function Search({ steps, most, replay }: SearchProps) {
  const last = steps.length - 1;
  const again = replay !== undefined;
  const look = (s: Step, i: number) => {
    const status = again && i === last ? replay : s.status;
    return {
      status,
      color: i !== last ? "var(--ps-muted-fg)" : status === "fail" ? "var(--ps-blue)" : "var(--ps-fg)",
      opacity: again && i !== last ? 0.4 : 1,
    };
  };

  if (most === 1) {
    return (
      <div className="font-mono-code mb-3 flex min-h-[52px] flex-wrap items-center gap-2 text-[11px]">
        {steps.map((s, i) => {
          const { status, color, opacity } = look(s, i);
          return (
            <span
              key={i}
              className="step-in inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1"
              style={{ borderColor: "var(--ps-border-strong)", color: i === last ? "var(--ps-fg)" : "var(--ps-muted-fg)", opacity }}
            >
              <span
                aria-hidden="true"
                className="h-[7px] w-[7px] rounded-full border transition-colors duration-200"
                style={{ borderColor: color, backgroundColor: status === "pass" && !again ? "transparent" : color }}
              />
              {status ?? "again"} · {s.fault}
            </span>
          );
        })}
      </div>
    );
  }

  // Doubling takes even steps on this scale, and halving is still easy to see. What passed has
  // its number below the line, and what failed above it. A number that a newer one would
  // cover is left out.
  const at = (n: number) => Math.log2(n) / Math.log2(most);
  const covered = (s: Step, i: number) =>
    steps.some((o, j) => j > i && o.status === s.status && Math.abs(at(o.copies) - at(s.copies)) < 0.045);
  return (
    <div className="font-mono-code relative mx-3 mb-3 h-[52px] text-[11px]" aria-hidden="true">
      <div className="absolute inset-x-0 top-[26px] h-px" style={{ backgroundColor: "var(--ps-border-strong)" }} />
      {steps.map((s, i) => {
        const { status, color, opacity } = look(s, i);
        return (
          <div key={s.copies} className="step-in absolute inset-y-0" style={{ left: `${at(s.copies) * 100}%`, color }}>
            <span
              className="absolute left-0 top-[20px] block h-[13px] w-[13px] -translate-x-1/2 rounded-full border-[1.5px] transition-colors duration-200"
              style={{
                borderColor: opacity < 1 ? "color-mix(in srgb, currentColor 40%, var(--ps-bg))" : "currentColor",
                backgroundColor:
                  s.status === "pass" || status === null
                    ? "var(--ps-bg)"
                    : `color-mix(in srgb, currentColor ${opacity < 1 ? 40 : 100}%, var(--ps-bg))`,
                boxShadow: i === last ? "0 0 0 4px color-mix(in srgb, currentColor 22%, transparent)" : undefined,
              }}
            />
            {!covered(s, i) && (
              <span
                className="absolute left-0 -translate-x-1/2 leading-none"
                style={{ top: s.status === "pass" ? 40 : 2, fontWeight: i === last ? 600 : 400, opacity, color: i === last ? "var(--ps-fg)" : undefined }}
              >
                {s.copies}
              </span>
            )}
          </div>
        );
      })}
    </div>
  );
}

"use client";

import { type Part, type Shop, values } from "@/data/playground";

interface ShopCodeProps {
  shop: Shop;
  choices: Record<string, string>;
  onChange: (name: string, value: string) => void;
}

/** The shop's code. The marked parts change when they are clicked. */
export function ShopCode({ shop, choices, onChange }: ShopCodeProps) {
  // A line whose changeable part has moved somewhere else isn't there at all.
  const lines = shop.code.filter((line) =>
    line.every((part) => typeof part === "string" || part.text[choices[part.choice]] !== undefined)
  );

  const draw = (part: Part, i: number) => {
    if (typeof part === "string") {
      const comment = part.trimStart().startsWith("//");
      return (
        <span key={i} style={comment ? { color: "var(--ps-subtle-fg)" } : undefined}>
          {part}
        </span>
      );
    }
    const all = values(shop, part.choice);
    const now = choices[part.choice];
    const next = all[(all.indexOf(now) + 1) % all.length];
    const changed = now !== shop.start[part.choice];
    return (
      <button
        key={part.choice + now}
        type="button"
        onClick={() => onChange(part.choice, next)}
        aria-label={`${part.label}. Now: ${part.text[now]}. Click to change it.`}
        className="code-chip cursor-pointer"
        data-changed={changed}
      >
        {part.text[now]}
      </button>
    );
  };

  return (
    <div className="font-mono-code overflow-x-auto py-4 text-[12px] leading-[2] sm:text-[13px]">
      {lines.map((line, n) => (
        <div key={n} className="flex w-max min-w-full whitespace-pre pr-5">
          <span
            aria-hidden="true"
            className="w-11 shrink-0 select-none pr-4 text-right opacity-50"
            style={{ color: "var(--ps-subtle-fg)" }}
          >
            {n + 1}
          </span>
          <code className="font-mono-code">{line.map(draw)}</code>
        </div>
      ))}
    </div>
  );
}

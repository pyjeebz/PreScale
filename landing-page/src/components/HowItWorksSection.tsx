"use client";

import { CODE_TABS, type CodeTabKey } from "@/data/content";
import { TraceLatticeCanvas } from "./TraceLatticeCanvas";

interface HowItWorksSectionProps {
  isDark: boolean;
  activeTab: CodeTabKey;
  onSelectTab: (tab: CodeTabKey) => void;
  onCopy: (text: string, label: string) => void;
}

function renderHighlightedCode(code: string) {
  return code.split("\n").map((line, i) => {
    const trimmed = line.trim();
    if (trimmed.startsWith("#") || trimmed.startsWith("//")) {
      return (
        <div key={i} style={{ color: "var(--ps-subtle-fg)" }}>
          {line || " "}
        </div>
      );
    }

    const parts = line.split(/(prescale\s+\w+|"[^"]*")/g);
    return (
      <div key={i}>
        {parts.map((part, j) => {
          const isAccent =
            part.startsWith("prescale ") || (part.startsWith('"') && part.endsWith('"'));
          return isAccent ? (
            <span key={j} style={{ color: "var(--ps-blue)" }}>
              {part}
            </span>
          ) : (
            <span key={j}>{part}</span>
          );
        })}
        {line === "" && " "}
      </div>
    );
  });
}

/**
 * What the copy button gives. The shell of a new Mac runs a pasted comment as a command, and
 * JSON has no comments.
 */
function withoutComments(code: string) {
  return code
    .split("\n")
    .filter((line) => !/^(#|\/\/)/.test(line) && line !== "")
    .join("\n");
}

export function HowItWorksSection({
  isDark,
  activeTab,
  onSelectTab,
  onCopy,
}: HowItWorksSectionProps) {
  const current = CODE_TABS.find((t) => t.key === activeTab) ?? CODE_TABS[1];

  return (
    <section id="how-it-works" className="relative overflow-hidden py-20 sm:py-24">
      <div className="mx-auto max-w-7xl px-4 text-center sm:px-6">
        <div
          className="mb-3 text-xs uppercase tracking-[0.12em]"
          style={{ color: "var(--ps-muted-fg)" }}
        >
          HOW IT WORKS
        </div>
        <h2 className="font-serif-display mb-4 text-5xl font-normal leading-[1.05] sm:text-[76px]">
          One flow, every seam
        </h2>
        <p
          className="mx-auto max-w-md text-base sm:text-lg"
          style={{ color: "var(--ps-muted-fg)" }}
        >
          Record with a proxy. Amplify with a seed.
        </p>
      </div>

      {/* Full-Width Deterministic Trace Lattice Canvas Bridge */}
      <div className="relative my-10 h-[270px] w-full">
        <TraceLatticeCanvas isDark={isDark} />
      </div>

      {/* Editorial Small-Caps Bridge Statement */}
      <div className="mx-auto mb-12 max-w-xl px-4 text-center">
        <p className="text-lg leading-relaxed sm:text-xl">
          PreScale is to <span className="small-caps">concurrency bugs</span> what a stack trace is to{" "}
          <span className="small-caps">crashes</span>.
        </p>
      </div>

      {/* 6-Tab Code Switcher */}
      <div id="code-switcher" className="mx-auto max-w-3xl px-4">
        <div
          role="tablist"
          aria-label="PreScale CLI and configuration examples"
          className="mb-4 flex items-center justify-start gap-5 overflow-x-auto whitespace-nowrap pb-1 text-xs uppercase tracking-[0.1em] sm:justify-center sm:gap-7"
        >
          {CODE_TABS.map((tab) => {
            const active = tab.key === activeTab;
            return (
              <button
                key={tab.key}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => onSelectTab(tab.key)}
                className="pressable cursor-pointer border-b-[1.5px] pb-2"
                style={{
                  color: active ? "var(--ps-fg)" : "var(--ps-muted-fg)",
                  borderColor: active ? "var(--ps-fg)" : "transparent",
                }}
              >
                {tab.label}
              </button>
            );
          })}
        </div>

        <div
          className="relative rounded-xl border p-5 sm:p-6"
          style={{
            backgroundColor: "var(--ps-muted)",
            borderColor: "var(--ps-border)",
          }}
        >
          <button
            type="button"
            onClick={() => onCopy(withoutComments(current.code), `Copied ${current.label} snippet ✓`)}
            aria-label={`Copy ${current.label} snippet`}
            className="pressable hover-surface absolute right-4 top-4 cursor-pointer rounded-md border p-1.5 opacity-75 hover:opacity-100"
            style={{
              borderColor: "var(--ps-border)",
              color: "var(--ps-muted-fg)",
            }}
          >
            <svg width="15" height="15" viewBox="0 0 16 16" fill="none" aria-hidden="true">
              <rect
                x="5.5"
                y="5.5"
                width="7.5"
                height="7.5"
                rx="1.5"
                stroke="currentColor"
                strokeWidth="1.3"
              />
              <path
                d="M3.5 10.5H3C2.45 10.5 2 10.05 2 9.5V3C2 2.45 2.45 2 3 2H9.5C10.05 2 10.5 2.45 10.5 3V3.5"
                stroke="currentColor"
                strokeWidth="1.3"
              />
            </svg>
          </button>

          <pre className="font-mono-code m-0 overflow-x-auto pr-8 text-[13px] leading-[1.8]">
            {renderHighlightedCode(current.code)}
          </pre>
        </div>
      </div>
    </section>
  );
}

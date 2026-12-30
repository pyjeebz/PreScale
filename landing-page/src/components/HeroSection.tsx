"use client";

import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import {
  AGENT_PROMPT,
  BOUNDARIES,
  EXAMPLE_CMD,
  INSTALL_COPIED,
  INSTALL_UNIX,
  INSTALL_WINDOWS,
  RELEASED,
  type BoundaryItem,
} from "@/data/content";
import { OpticalRayFanCanvas } from "./OpticalRayFanCanvas";

interface HeroSectionProps {
  isDark: boolean;
  onJumpMcp: () => void;
  onCopy: (text: string, label: string) => void;
}

export function HeroSection({ isDark, onJumpMcp, onCopy }: HeroSectionProps) {
  const gridRef = useRef<HTMLDivElement | null>(null);
  const aboveRef = useRef<HTMLAnchorElement | null>(null);
  const dropdownRef = useRef<HTMLDivElement | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const [activeBoundary, setActiveBoundary] = useState<{
    item: BoundaryItem;
    col: number;
  } | null>(null);

  useEffect(() => {
    const onPointerDown = (e: PointerEvent) => {
      if (dropdownRef.current && !dropdownRef.current.contains(e.target as Node)) {
        setMenuOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setMenuOpen(false);
        setActiveBoundary(null);
      }
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  return (
    <section
      id="top"
      className="relative flex min-h-[calc(100svh-72px)] flex-col justify-between overflow-hidden"
    >
      <OpticalRayFanCanvas isDark={isDark} gridRef={gridRef} aboveRef={aboveRef} />

      {/* Center Hero Copy */}
      <div className="relative z-30 mx-auto my-auto max-w-2xl px-4 pb-16 pt-16 text-center sm:pt-24">
        <Link
          ref={aboveRef}
          href="/playground"
          className="mb-5 inline-flex items-center gap-1.5 text-sm hover:underline"
          style={{ color: "var(--ps-muted-fg)" }}
        >
          <span aria-hidden="true">↳</span>
          <span>{RELEASED ? "" : "First release coming soon. "}Try it in your browser</span>
        </Link>

        <h1 className="font-serif-display hero-reveal mb-5 text-5xl font-normal leading-[1.03] sm:text-[80px]">
          1 request to 1,000.
        </h1>

        <p
          className="mx-auto mb-8 max-w-[440px] text-base leading-[1.6] sm:text-lg"
          style={{ color: "var(--ps-muted-fg)" }}
        >
          Record one working request. Replay copies deterministically until it breaks, and get a seed that reproduces it.
        </p>

        {/* Dual CTAs */}
        <div className="relative inline-flex flex-wrap items-center justify-center gap-2.5">
          <div ref={dropdownRef} className="relative">
            <button
              type="button"
              aria-expanded={menuOpen}
              aria-haspopup="menu"
              onClick={() => setMenuOpen((o) => !o)}
              className="pressable hover-dim inline-flex h-10 cursor-pointer items-center gap-2 rounded-full px-5 text-sm font-semibold"
              style={{
                backgroundColor: "var(--ps-primary)",
                color: "var(--ps-primary-fg)",
              }}
            >
              <span>Get started</span>
              <svg
                width="13"
                height="13"
                viewBox="0 0 16 16"
                fill="none"
                aria-hidden="true"
                className="transition-transform duration-150"
                style={{ transform: menuOpen ? "rotate(180deg)" : "rotate(0deg)" }}
              >
                <path
                  d="M4 6L8 10L12 6"
                  stroke="currentColor"
                  strokeWidth="1.6"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              </svg>
            </button>

            {menuOpen && (
              <div
                role="menu"
                className="popover-enter absolute left-0 top-12 z-40 w-[380px] max-w-[calc(100vw-32px)] rounded-xl border p-2 text-left shadow-2xl"
                style={{
                  backgroundColor: "var(--ps-card)",
                  borderColor: "var(--ps-border-strong)",
                }}
              >
                {[
                  { title: "Install on Linux or macOS", command: INSTALL_UNIX },
                  { title: "Install on Windows", command: INSTALL_WINDOWS },
                ].map((install) => (
                  <button
                    key={install.command}
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      setMenuOpen(false);
                      onCopy(install.command, INSTALL_COPIED);
                    }}
                    className="hover-surface flex w-full cursor-pointer items-start justify-between gap-2 rounded-lg p-2.5 text-left"
                  >
                    <div>
                      <div className="text-sm font-semibold">{install.title}</div>
                      <div
                        className="font-mono-code mt-0.5 text-xs"
                        style={{ color: "var(--ps-muted-fg)" }}
                      >
                        {install.command}
                      </div>
                    </div>
                    <span className="text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                      ↗
                    </span>
                  </button>
                ))}

                <button
                  type="button"
                  role="menuitem"
                  onClick={() => {
                    setMenuOpen(false);
                    onCopy(EXAMPLE_CMD, "Copied example run command ✓");
                  }}
                  className="hover-surface flex w-full cursor-pointer items-start justify-between gap-2 rounded-lg p-2.5 text-left"
                >
                  <div>
                    <div className="text-sm font-semibold">Run example checkout app</div>
                    <div className="mt-0.5 text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                      3 planted bugs · passes at 1x, breaks at 11x
                    </div>
                  </div>
                  <span className="text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                    ↗
                  </span>
                </button>

                <button
                  type="button"
                  role="menuitem"
                  onClick={() => {
                    setMenuOpen(false);
                    onJumpMcp();
                  }}
                  className="hover-surface flex w-full cursor-pointer items-start justify-between gap-2 rounded-lg p-2.5 text-left"
                >
                  <div>
                    <div className="text-sm font-semibold">Connect MCP server</div>
                    <div className="mt-0.5 text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                      prescale mcp · Claude Code, Cursor &amp; agents
                    </div>
                  </div>
                  <span className="text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                    ↗
                  </span>
                </button>
              </div>
            )}
          </div>

          <button
            type="button"
            onClick={() => onCopy(AGENT_PROMPT, "Copied agent prompt ✓")}
            className="pressable hover-dim inline-flex h-10 cursor-pointer items-center gap-2 rounded-full border px-5 text-sm font-semibold"
            style={{
              backgroundColor: "var(--ps-pill-bg)",
              borderColor: "var(--ps-border-strong)",
              color: "var(--ps-fg)",
              backdropFilter: "blur(6px)",
              WebkitBackdropFilter: "blur(6px)",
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
            <span>Copy agent prompt</span>
          </button>
        </div>
      </div>

      {/* Bottom-of-Fold 4x2 Boundaries & Guarantees Hairline Matrix */}
      <div className="relative z-10 mx-auto w-full max-w-7xl px-4 pb-8 sm:px-6">
        <div className="mb-3 text-sm sm:pl-4" style={{ color: "var(--ps-muted-fg)" }}>
          Boundaries &amp; guarantees
        </div>

        <div className="relative">
          {activeBoundary && (
            <div
              className="popover-enter-up pointer-events-none absolute bottom-full z-40 mb-3 hidden w-[320px] rounded-xl border p-4 shadow-2xl sm:block"
              style={{
                backgroundColor: "var(--ps-card)",
                borderColor: "var(--ps-border-strong)",
                left: `${Math.min(Math.max(activeBoundary.col * 25, 1), 68)}%`,
              }}
            >
              <div className="mb-2 flex items-center justify-between">
                <span className="text-sm font-semibold">{activeBoundary.item.title}</span>
                <span className="text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                  ↗
                </span>
              </div>
              <p className="mb-3 text-[13px] leading-relaxed">{activeBoundary.item.desc}</p>
              <div
                className="font-mono-code text-[11px] uppercase tracking-wider"
                style={{ color: "var(--ps-muted-fg)" }}
              >
                {activeBoundary.item.meta}
              </div>
            </div>
          )}

          <div
            ref={gridRef}
            className="grid grid-cols-2 border sm:grid-cols-4"
            style={{ borderColor: "var(--ps-border)" }}
          >
            {BOUNDARIES.map((b, i) => {
              const isBottomRowDesktop = i >= 4;
              const isLastColDesktop = i % 4 === 3;
              return (
                <div
                  key={b.title}
                  onMouseEnter={() =>
                    b.hasDetail && setActiveBoundary({ item: b, col: i % 4 })
                  }
                  onMouseLeave={() => setActiveBoundary(null)}
                  onClick={() =>
                    b.hasDetail &&
                    setActiveBoundary((cur) =>
                      cur?.item.title === b.title ? null : { item: b, col: i % 4 }
                    )
                  }
                  className="hover-surface relative px-4 py-7 text-center transition-colors"
                  style={{
                    borderBottom: isBottomRowDesktop
                      ? "none"
                      : "1px solid var(--ps-border)",
                    borderRight: isLastColDesktop
                      ? "none"
                      : "1px solid var(--ps-border)",
                  }}
                >
                  <div className="mb-1 text-[15px] font-medium">{b.title}</div>
                  <div className="text-xs" style={{ color: "var(--ps-muted-fg)" }}>
                    {b.sub}
                  </div>
                  {b.hasDetail && (
                    <span
                      className="absolute right-2.5 top-2.5 opacity-45"
                      aria-hidden="true"
                    >
                      <svg width="11" height="11" viewBox="0 0 12 12" fill="none">
                        <path
                          d="M1.5 3H10.5M1.5 6H8.5M1.5 9H6"
                          stroke="currentColor"
                          strokeWidth="1.2"
                          strokeLinecap="round"
                        />
                      </svg>
                    </span>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      </div>
    </section>
  );
}

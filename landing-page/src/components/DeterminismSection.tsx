"use client";

import Link from "next/link";
import { useCallback, useEffect, useRef, useState } from "react";
import { SPECS, TERMINAL_LINES, type TerminalLine } from "@/data/content";

const TONE_COLOR: Record<TerminalLine["tone"], string> = {
  primary: "var(--ps-fg)",
  muted: "var(--ps-muted-fg)",
  subtle: "var(--ps-subtle-fg)",
  warn: "var(--ps-warn)",
  fault: "var(--ps-fault)",
  blue: "var(--ps-blue)",
  pass: "var(--ps-pass)",
};

export function DeterminismSection() {
  const sectionRef = useRef<HTMLElement | null>(null);
  const timersRef = useRef<number[]>([]);
  const [visibleCount, setVisibleCount] = useState(0);
  const hasPlayedRef = useRef(false);

  const playAnimation = useCallback(() => {
    timersRef.current.forEach((id) => window.clearTimeout(id));
    timersRef.current = [];

    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      setVisibleCount(TERMINAL_LINES.length);
      return;
    }

    setVisibleCount(0);
    let delay = 80;
    TERMINAL_LINES.forEach((line, idx) => {
      const t = window.setTimeout(() => {
        setVisibleCount(idx + 1);
      }, delay);
      timersRef.current.push(t);
      delay += line.isCmd ? 420 : 120;
    });
  }, []);

  useEffect(() => {
    const el = sectionRef.current;
    if (!el) return;

    const io = new IntersectionObserver(
      (entries) => {
        if (entries[0]?.isIntersecting && !hasPlayedRef.current) {
          hasPlayedRef.current = true;
          playAnimation();
        }
      },
      { threshold: 0.2 }
    );
    io.observe(el);

    return () => {
      io.disconnect();
      timersRef.current.forEach((id) => window.clearTimeout(id));
    };
  }, [playAnimation]);

  return (
    <section id="determinism" ref={sectionRef} className="py-20 sm:py-24">
      <div className="mx-auto max-w-7xl px-4 sm:px-6">
        <div className="mb-14 text-center">
          <div
            className="mb-3 text-xs uppercase tracking-[0.12em]"
            style={{ color: "var(--ps-muted-fg)" }}
          >
            DETERMINISM
          </div>
          <h2 className="font-serif-display mb-4 whitespace-nowrap text-[min(9.6vw,76px)] font-normal leading-[1.05]">
            Same seed, same break
          </h2>
          <p className="text-base sm:text-lg" style={{ color: "var(--ps-muted-fg)" }}>
            Verify every fix locally or in CI with{" "}
            <code className="font-mono-code text-sm underline underline-offset-4">
              prescale replay --seed 4819
            </code>
            .
          </p>
        </div>

        {/* Monochrome macOS Live-Typing Terminal (768px) */}
        <div
          className="mx-auto mb-14 max-w-3xl overflow-hidden rounded-xl border"
          style={{
            backgroundColor: "var(--ps-muted)",
            borderColor: "var(--ps-border)",
          }}
        >
          <div
            className="flex items-center justify-between border-b px-4 py-3"
            style={{ borderColor: "var(--ps-border)" }}
          >
            <div className="flex items-center gap-1.5" aria-hidden="true">
              <span
                className="h-2.5 w-2.5 rounded-full"
                style={{ backgroundColor: "currentColor", opacity: 0.2 }}
              />
              <span
                className="h-2.5 w-2.5 rounded-full"
                style={{ backgroundColor: "currentColor", opacity: 0.2 }}
              />
              <span
                className="h-2.5 w-2.5 rounded-full"
                style={{ backgroundColor: "currentColor", opacity: 0.2 }}
              />
            </div>
            <span className="text-xs" style={{ color: "var(--ps-muted-fg)" }}>
              prescale
            </span>
            <button
              type="button"
              onClick={playAnimation}
              className="pressable cursor-pointer text-xs opacity-75 hover:opacity-100"
              style={{ color: "var(--ps-muted-fg)" }}
            >
              ↻ Replay
            </button>
          </div>

          <div className="font-mono-code min-h-[348px] overflow-x-auto whitespace-pre p-5 text-[12px] leading-[1.7] sm:p-6 sm:text-[13px]">
            {TERMINAL_LINES.slice(0, visibleCount).map((line, i) => (
              <div
                key={i}
                style={{
                  color: TONE_COLOR[line.tone],
                  fontWeight: line.bold ? 600 : 400,
                }}
              >
                {line.text || " "}
                {line.cursor && (
                  <span
                    className="cursor-block ml-1.5"
                    style={{ backgroundColor: "var(--ps-pass)" }}
                  />
                )}
              </div>
            ))}
          </div>
        </div>

        {/* 512px Dotted-Leader Specs Table */}
        <div className="mx-auto max-w-[512px] space-y-4 text-sm sm:text-[15px]">
          {SPECS.map((s) => (
            <div key={s.label} className="flex items-center">
              <span>{s.label}</span>
              <span className="dotted-leader" />
              <span
                className="font-mono-code text-xs"
                style={{ color: "var(--ps-muted-fg)" }}
              >
                {s.value}
              </span>
            </div>
          ))}
        </div>

        <div className="mt-12 flex flex-wrap justify-center gap-x-8 gap-y-3">
          <Link
            href="/playground"
            className="text-sm hover:underline"
            style={{ color: "var(--ps-muted-fg)" }}
          >
            Try it in the playground →
          </Link>
          <a
            href="/docs/how-it-works"
            className="text-sm hover:underline"
            style={{ color: "var(--ps-muted-fg)" }}
          >
            Read how boundary determinism works →
          </a>
        </div>
      </div>
    </section>
  );
}

"use client";

import { useState } from "react";
import { DETECTORS, REPO_URL } from "@/data/content";
import { DetectorSchematicSvg } from "./DetectorSchematics";

export function DetectorsSection({ isDark }: { isDark: boolean }) {
  const [selectedIdx, setSelectedIdx] = useState(0);
  const active = DETECTORS[selectedIdx] ?? DETECTORS[0];

  return (
    <section id="detectors" className="relative py-20 sm:py-24">
      <div className="mx-auto max-w-7xl px-4 sm:px-6">
        <div className="mx-auto mb-16 max-w-xl text-center">
          <div
            className="mb-3 text-xs uppercase tracking-[0.12em]"
            style={{ color: "var(--ps-muted-fg)" }}
          >
            DETECTORS
          </div>
          <h2 className="font-serif-display mb-4 text-5xl font-normal leading-[1.04] sm:text-[76px]">
            Four failure modes,
            <br />
            one binary
          </h2>
          <p className="text-base sm:text-lg" style={{ color: "var(--ps-muted-fg)" }}>
            Real bugs that pass at 1 request and break in production. Hover any row to inspect the seam trace.
          </p>
        </div>

        <div className="relative mx-auto flex max-w-[1060px] flex-col items-start justify-center gap-12 lg:flex-row">
          {/* Editorial Dotted-Leader Index (512px) */}
          <div className="mx-auto w-full max-w-[512px] space-y-7 lg:mx-0">
            {DETECTORS.map((d, idx) => {
              const isSelected = idx === selectedIdx;
              return (
                <button
                  key={d.id}
                  type="button"
                  onMouseEnter={() => setSelectedIdx(idx)}
                  onFocus={() => setSelectedIdx(idx)}
                  onClick={() => setSelectedIdx(idx)}
                  className="group block w-full cursor-pointer text-left"
                >
                  <div className="mb-1.5 flex items-center">
                    <span
                      className={`text-base font-medium underline-offset-4 ${
                        isSelected ? "underline" : "group-hover:underline"
                      }`}
                    >
                      {d.title}
                    </span>
                    <span className="dotted-leader" />
                    <span
                      className="font-mono-code text-xs"
                      style={{ color: isSelected ? "var(--ps-fg)" : "var(--ps-muted-fg)" }}
                    >
                      {d.folio}
                    </span>
                  </div>
                  <p
                    className="pr-5 text-[13px] leading-relaxed"
                    style={{ color: "var(--ps-muted-fg)" }}
                  >
                    {d.teaser}
                  </p>
                </button>
              );
            })}
          </div>

          {/* Sharp-Cornered (0px) 480px Technical Schematic Preview */}
          <div
            className="mx-auto w-full max-w-[480px] rounded-none border p-6 shadow-2xl lg:sticky lg:top-28 lg:mx-0"
            style={{
              backgroundColor: "var(--ps-card)",
              borderColor: "var(--ps-border-strong)",
            }}
          >
            <div
              className="font-mono-code mb-1 text-[11px] uppercase tracking-[0.1em]"
              style={{ color: "var(--ps-muted-fg)" }}
            >
              {active.eyebrow}
            </div>
            <div className="font-serif-sm mb-4 text-2xl">{active.diagramTitle}</div>
            <div className="mb-3 w-full overflow-x-auto">
              <DetectorSchematicSvg id={active.id} isDark={isDark} />
            </div>
            <div
              className="font-mono-code border-t pt-2.5 text-xs"
              style={{
                borderColor: "var(--ps-border)",
                color: "var(--ps-muted-fg)",
              }}
            >
              {active.hint}
            </div>
          </div>
        </div>

        <div className="mt-14 text-center">
          <a
            href={`${REPO_URL}/tree/main/examples/buggy-checkout-agent`}
            target="_blank"
            rel="noreferrer"
            className="text-sm hover:underline"
            style={{ color: "var(--ps-muted-fg)" }}
          >
            Explore the buggy-checkout-agent example →
          </a>
        </div>
      </div>
    </section>
  );
}

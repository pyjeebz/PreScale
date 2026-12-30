"use client";

import { AGENT_PROMPT, INSTALL_COPIED, installCommand, REPO_URL } from "@/data/content";
import { ConvergingSeedGateCanvas } from "./ConvergingSeedGateCanvas";
import { PreScaleMark } from "./PreScaleMark";

interface FooterSectionProps {
  onCopy: (text: string, label: string) => void;
}

const FOOTER_COLUMNS = [
  {
    heading: "Product",
    links: [
      { label: "Docs", href: "/docs" },
      { label: "Quickstart", href: "/docs/quickstart" },
      { label: "Playground", href: "/playground" },
      { label: "Example App", href: `${REPO_URL}/tree/main/examples/buggy-checkout-agent` },
      { label: "Fault Profiles", href: "/docs/reference/faults" },
      { label: "Exit Codes", href: "/docs/reference/results#exit-codes" },
    ],
  },
  {
    heading: "Integrations",
    links: [
      { label: "MCP Server", href: "/docs/guides/coding-agents" },
      { label: "GitHub Action", href: "/docs/guides/pull-requests" },
      { label: "llms.txt", href: "/llms.txt" },
      { label: "prescale.yaml", href: "/docs/reference/settings" },
    ],
  },
  {
    heading: "Seams",
    links: [
      { label: "HTTP Proxy", href: `${REPO_URL}/tree/main/internal/seam/http` },
      { label: "LLM Providers", href: `${REPO_URL}/tree/main/internal/seam/llm` },
      { label: "Postgres Seam", href: `${REPO_URL}/tree/main/internal/seam/pg` },
      { label: "Detectors", href: `${REPO_URL}/tree/main/internal/detector` },
    ],
  },
  {
    heading: "Project",
    links: [
      { label: "GitHub", href: REPO_URL },
      { label: "Releases", href: `${REPO_URL}/releases` },
      { label: "Known Gaps", href: "/docs/reference/support#known-gaps" },
      { label: "MIT License", href: `${REPO_URL}/blob/main/LICENSE` },
    ],
  },
];

export function FooterSection({ onCopy }: FooterSectionProps) {
  return (
    <footer
      className="relative overflow-hidden text-[#FBFBFB]"
      style={{
        backgroundColor: "var(--ps-footer-bg)",
        paddingBottom: "env(safe-area-inset-bottom, 0px)",
      }}
    >
      <ConvergingSeedGateCanvas />

      <div className="relative z-10 mx-auto max-w-7xl px-4 pb-16 pt-28 sm:px-6 sm:pt-36">
        {/* Final CTA */}
        <div className="mb-28 text-center">
          <div className="font-mono-code mb-3 text-xs text-[#B8B8B8] opacity-75">
            seed: 4819 · exit 0
          </div>
          <h2 className="font-serif-display mb-4 whitespace-nowrap text-[min(9vw,78px)] font-normal leading-[1.04] text-white">
            Find the breaking point.
          </h2>
          <p className="mb-8 text-base text-[#B8B8B8] sm:text-lg">
            Offline, deterministic, and built for humans and coding agents.
          </p>
          <div className="inline-flex flex-wrap items-center justify-center gap-2.5">
            <button
              type="button"
              onClick={() => onCopy(installCommand(), INSTALL_COPIED)}
              className="pressable h-10 cursor-pointer rounded-full bg-[#E9E9E9] px-5 text-sm font-semibold text-[#252525] hover:opacity-90"
            >
              Install CLI →
            </button>
            <button
              type="button"
              onClick={() => onCopy(AGENT_PROMPT, "Copied agent prompt ✓")}
              className="pressable h-10 cursor-pointer rounded-full border border-white/20 bg-white/5 px-5 text-sm font-semibold text-[#FBFBFB] backdrop-blur hover:bg-white/10"
            >
              Copy agent prompt
            </button>
          </div>
        </div>

        {/* 5-Column Open-Source Footer (No Social Links) */}
        <div className="grid grid-cols-2 gap-10 pb-14 sm:grid-cols-3 lg:grid-cols-5">
          <div className="col-span-2 sm:col-span-1">
            <div className="flex items-center gap-2.5">
              <PreScaleMark inverted size={26} />
              <span className="font-medium text-white">PreScale</span>
            </div>
          </div>

          {FOOTER_COLUMNS.map((col) => (
            <div key={col.heading} className="space-y-2.5 text-sm">
              <div className="mb-3 font-semibold text-white">{col.heading}</div>
              {col.links.map((link) => (
                <div key={link.label}>
                  <a
                    href={link.href}
                    {...(link.href.startsWith("/") ? {} : { target: "_blank", rel: "noreferrer" })}
                    className="text-[#B8B8B8] transition-colors hover:text-white"
                  >
                    {link.label}
                  </a>
                </div>
              ))}
            </div>
          ))}
        </div>

        <div className="flex flex-wrap items-center justify-between gap-4 border-t border-white/10 pt-7 text-xs text-[#B8B8B8]">
          <span>© 2026 PreScale · Offline-first boundary determinism</span>
          <span>No accounts · No hosted storage · No telemetry</span>
        </div>
      </div>
    </footer>
  );
}

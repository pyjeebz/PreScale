"use client";

import { useEffect, useState } from "react";
import { INSTALL_COPIED, installCommand, REPO_URL } from "@/data/content";
import { PreScaleMark } from "./PreScaleMark";

interface NavbarProps {
  isDark: boolean;
  onToggleTheme: () => void;
  onJumpMcp: () => void;
  onCopy: (text: string, label: string) => void;
}

export function Navbar({ isDark, onToggleTheme, onJumpMcp, onCopy }: NavbarProps) {
  const [scrolled, setScrolled] = useState(false);

  useEffect(() => {
    const onScroll = () => setScrolled(window.scrollY > 12);
    onScroll();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => window.removeEventListener("scroll", onScroll);
  }, []);

  const scrollTo = (id: string) => {
    document.getElementById(id)?.scrollIntoView({ behavior: "smooth" });
  };

  return (
    <nav
      className="sticky top-0 z-50 w-full transition-colors duration-200"
      style={{
        paddingTop: "env(safe-area-inset-top, 0px)",
        backgroundColor: scrolled ? "var(--ps-nav-blur)" : "transparent",
        backdropFilter: scrolled ? "blur(24px) saturate(150%)" : "none",
        WebkitBackdropFilter: scrolled ? "blur(24px) saturate(150%)" : "none",
        borderBottom: scrolled ? "1px solid var(--ps-border)" : "1px solid transparent",
      }}
    >
      <div className="mx-auto grid h-[72px] max-w-7xl grid-cols-[1fr_auto] items-center gap-4 px-4 sm:px-6 md:grid-cols-[1fr_auto_1fr]">
        {/* Left: Brand */}
        <a
          href="#top"
          onClick={(e) => {
            e.preventDefault();
            window.scrollTo({ top: 0, behavior: "smooth" });
          }}
          className="flex w-fit items-center gap-2.5 text-left"
        >
          <PreScaleMark size={26} />
          <span className="text-[15px] font-medium tracking-tight">PreScale</span>
        </a>

        {/* Center: 6 Ghost Pill Links */}
        <div className="hidden items-center gap-1 text-sm md:flex">
          <button
            type="button"
            onClick={() => scrollTo("how-it-works")}
            className="pressable hover-surface cursor-pointer rounded-full px-3.5 py-1.5"
          >
            How it works
          </button>
          <button
            type="button"
            onClick={() => scrollTo("detectors")}
            className="pressable hover-surface cursor-pointer rounded-full px-3.5 py-1.5"
          >
            Detectors
          </button>
          <button
            type="button"
            onClick={() => scrollTo("determinism")}
            className="pressable hover-surface cursor-pointer rounded-full px-3.5 py-1.5"
          >
            Determinism
          </button>
          <button
            type="button"
            onClick={onJumpMcp}
            className="pressable hover-surface cursor-pointer rounded-full px-3.5 py-1.5"
          >
            MCP
          </button>
          <a href="/docs" className="pressable hover-surface rounded-full px-3.5 py-1.5">
            Docs
          </a>
          <a
            href={REPO_URL}
            target="_blank"
            rel="noreferrer"
            className="pressable hover-surface rounded-full px-3.5 py-1.5"
          >
            GitHub
          </a>
        </div>

        {/* Right: Theme Toggle + Install Pill */}
        <div className="flex items-center justify-end gap-2.5">
          <button
            type="button"
            onClick={onToggleTheme}
            aria-label={isDark ? "Switch to light mode" : "Switch to dark mode"}
            className="pressable hover-surface flex h-9 w-9 cursor-pointer items-center justify-center rounded-full border"
            style={{ borderColor: "var(--ps-border)" }}
          >
            {isDark ? (
              <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                <path
                  d="M13.3 9.7A5.5 5.5 0 016.3 2.7a5.5 5.5 0 107 7z"
                  stroke="currentColor"
                  strokeWidth="1.35"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              </svg>
            ) : (
              <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                <circle cx="8" cy="8" r="2.8" stroke="currentColor" strokeWidth="1.35" />
                <path
                  d="M8 1.8v1.4M8 12.8v1.4M1.8 8h1.4M12.8 8h1.4M3.6 3.6l1 1M11.4 11.4l1 1M12.4 3.6l-1 1M4.6 11.4l-1 1"
                  stroke="currentColor"
                  strokeWidth="1.35"
                  strokeLinecap="round"
                />
              </svg>
            )}
          </button>

          <button
            type="button"
            onClick={() => onCopy(installCommand(), INSTALL_COPIED)}
            className="pressable hover-dim h-9 cursor-pointer rounded-full px-4 text-sm font-semibold"
            style={{
              backgroundColor: "var(--ps-primary)",
              color: "var(--ps-primary-fg)",
            }}
          >
            Install
          </button>
        </div>
      </div>
    </nav>
  );
}

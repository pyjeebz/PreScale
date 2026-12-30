"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { INSTALL_COPIED, installCommand, REPO_URL } from "@/data/content";
import { PreScaleMark } from "./PreScaleMark";

interface NavbarProps {
  isDark: boolean;
  onToggleTheme: () => void;
  onCopy: (text: string, label: string) => void;
  /** Given on the landing page only. The other pages link to it. */
  onJumpMcp?: () => void;
}

const LINKS = [
  { label: "How it works", href: "/#how-it-works" },
  { label: "Detectors", href: "/#detectors" },
  { label: "MCP", href: "/#mcp" },
  { label: "Docs", href: "/docs" },
  { label: "Playground", href: "/playground" },
];

const ICON_BUTTON =
  "pressable hover-surface flex h-10 w-10 cursor-pointer items-center justify-center rounded-full";

export function Navbar({ isDark, onToggleTheme, onCopy, onJumpMcp }: NavbarProps) {
  const [scrolled, setScrolled] = useState(false);
  const [open, setOpen] = useState(false);
  const home = onJumpMcp !== undefined;

  useEffect(() => {
    const onScroll = () => setScrolled(window.scrollY > 12);
    onScroll();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => window.removeEventListener("scroll", onScroll);
  }, []);

  // The menu of small screens covers the page, so the page must not scroll behind it.
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    const wide = window.matchMedia("(min-width: 768px)");
    const close = () => setOpen(false);
    document.body.style.overflow = "hidden";
    document.addEventListener("keydown", onKeyDown);
    wide.addEventListener("change", close);
    return () => {
      document.body.style.overflow = "";
      document.removeEventListener("keydown", onKeyDown);
      wide.removeEventListener("change", close);
    };
  }, [open]);

  const link = ({ label, href }: (typeof LINKS)[number], className: string) => {
    if (href === "/playground") {
      return (
        <Link key={href} href={href} aria-current={home ? undefined : "page"} onClick={() => setOpen(false)} className={className}>
          {label}
        </Link>
      );
    }
    return (
      <a
        key={href}
        href={href}
        onClick={(e) => {
          setOpen(false);
          if (href === "/#mcp" && onJumpMcp) {
            e.preventDefault();
            onJumpMcp();
          }
        }}
        className={className}
      >
        {label}
      </a>
    );
  };

  return (
    <nav className="sticky top-0 z-50 w-full" style={{ paddingTop: "env(safe-area-inset-top, 0px)" }}>
      {/* The page fades out under the header, so it needs no line below it. */}
      <div
        aria-hidden="true"
        className="nav-fade pointer-events-none absolute inset-x-0 top-0 -z-10 h-[112px] transition-opacity duration-200"
        style={{ opacity: scrolled && !open ? 1 : 0 }}
      />

      <div className="mx-auto grid h-[72px] max-w-7xl grid-cols-[1fr_auto] items-center gap-4 px-4 sm:px-6 md:grid-cols-[1fr_auto_1fr]">
        <Link
          href="/"
          aria-label="PreScale, home"
          onClick={(e) => {
            setOpen(false);
            if (home) {
              e.preventDefault();
              window.scrollTo({ top: 0, behavior: "smooth" });
            }
          }}
          className="flex w-fit items-center gap-2.5"
        >
          <PreScaleMark size={32} />
          <span className="text-xl font-semibold tracking-[-0.02em]">PreScale</span>
        </Link>

        <div className="hidden items-center gap-6 text-sm font-medium md:flex lg:gap-[38px]">
          {LINKS.map((l) => link(l, "nav-link py-2"))}
        </div>

        <div className="flex items-center justify-end gap-1">
          <a href={REPO_URL} target="_blank" rel="noreferrer" aria-label="PreScale on GitHub" className={ICON_BUTTON}>
            <svg width="18" height="18" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
              <path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27s1.36.09 2 .27c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8Z" />
            </svg>
          </a>

          <button
            type="button"
            onClick={onToggleTheme}
            aria-label={isDark ? "Switch to light mode" : "Switch to dark mode"}
            className={ICON_BUTTON}
          >
            <svg width="17" height="17" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.35" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              {isDark ? (
                <path d="M13.3 9.7A5.5 5.5 0 016.3 2.7a5.5 5.5 0 107 7z" />
              ) : (
                <path d="M8 10.8a2.8 2.8 0 100-5.6 2.8 2.8 0 000 5.6zM8 1.8v1.4M8 12.8v1.4M1.8 8h1.4M12.8 8h1.4M3.6 3.6l1 1M11.4 11.4l1 1M12.4 3.6l-1 1M4.6 11.4l-1 1" />
              )}
            </svg>
          </button>

          <button
            type="button"
            onClick={() => onCopy(installCommand(), INSTALL_COPIED)}
            className="pressable hover-dim ml-4 hidden h-8 cursor-pointer rounded-full px-4 text-sm font-semibold md:block"
            style={{ backgroundColor: "var(--ps-primary)", color: "var(--ps-primary-fg)" }}
          >
            Install
          </button>

          <button
            type="button"
            aria-label={open ? "Close the menu" : "Open the menu"}
            aria-expanded={open}
            aria-controls="nav-menu"
            onClick={() => setOpen((o) => !o)}
            className={`${ICON_BUTTON} -mr-2.5 md:hidden`}
          >
            <span aria-hidden="true" className="relative block h-3 w-[18px]">
              {[0, 1].map((i) => (
                <span
                  key={i}
                  className="absolute left-0 h-[1.5px] w-full bg-current transition-transform duration-200"
                  style={{
                    top: i ? 9 : 2,
                    transform: open ? `translateY(${i ? -3.5 : 3.5}px) rotate(${i ? -45 : 45}deg)` : "none",
                    transitionTimingFunction: "var(--ease-out)",
                  }}
                />
              ))}
            </span>
          </button>
        </div>
      </div>

      {open && (
        <div
          id="nav-menu"
          className="menu-enter absolute inset-x-0 top-full flex h-[calc(100dvh-72px-env(safe-area-inset-top,0px))] flex-col overflow-y-auto px-4 pb-8 pt-4 sm:px-6 md:hidden"
          style={{ backgroundColor: "var(--ps-bg)" }}
        >
          {LINKS.map((l) => link(l, "font-serif-display border-b border-[var(--ps-border)] py-4 text-[32px] leading-tight"))}
          <button
            type="button"
            onClick={() => {
              setOpen(false);
              onCopy(installCommand(), INSTALL_COPIED);
            }}
            className="pressable mt-8 h-12 shrink-0 cursor-pointer rounded-full text-base font-semibold"
            style={{ backgroundColor: "var(--ps-primary)", color: "var(--ps-primary-fg)" }}
          >
            Copy install command
          </button>
        </div>
      )}
    </nav>
  );
}

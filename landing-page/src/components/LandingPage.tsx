"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import type { CodeTabKey } from "@/data/content";
import { DetectorsSection } from "./DetectorsSection";
import { DeterminismSection } from "./DeterminismSection";
import { FooterSection } from "./FooterSection";
import { HeroSection } from "./HeroSection";
import { HowItWorksSection } from "./HowItWorksSection";
import { Navbar } from "./Navbar";
import { Toast } from "./Toast";

export function LandingPage() {
  const [isDark, setIsDark] = useState(true);
  const [codeTab, setCodeTab] = useState<CodeTabKey>("amplify");
  const [toast, setToast] = useState<string | null>(null);
  const toastTimer = useRef<number | null>(null);

  useEffect(() => {
    try {
      const saved = localStorage.getItem("prescale-theme");
      if (saved === "light") setIsDark(false);
    } catch {
      // Ignore storage access errors
    }
  }, []);

  const toggleTheme = useCallback(() => {
    setIsDark((prev) => {
      const nextDark = !prev;
      const root = document.documentElement;
      root.classList.toggle("dark", nextDark);
      root.classList.toggle("light", !nextDark);
      root.style.colorScheme = nextDark ? "dark" : "light";
      try {
        localStorage.setItem("prescale-theme", nextDark ? "dark" : "light");
      } catch {
        // Ignore
      }
      const themeMeta = document.querySelector('meta[name="theme-color"]');
      if (themeMeta) {
        themeMeta.setAttribute("content", nextDark ? "#252525" : "#ffffff");
      }
      return nextDark;
    });
  }, []);

  const copyWithToast = useCallback((text: string, label: string) => {
    navigator.clipboard?.writeText(text).catch(() => {});
    setToast(label);
    if (toastTimer.current) window.clearTimeout(toastTimer.current);
    toastTimer.current = window.setTimeout(() => setToast(null), 2200);
  }, []);

  const jumpToMcp = useCallback(() => {
    setCodeTab("mcp");
    document.getElementById("code-switcher")?.scrollIntoView({
      behavior: "smooth",
      block: "center",
    });
  }, []);

  return (
    <div className="min-h-screen w-full">
      <Navbar
        isDark={isDark}
        onToggleTheme={toggleTheme}
        onJumpMcp={jumpToMcp}
        onCopy={copyWithToast}
      />

      <main>
        <HeroSection
          isDark={isDark}
          onJumpMcp={jumpToMcp}
          onCopy={copyWithToast}
        />

        <HowItWorksSection
          isDark={isDark}
          activeTab={codeTab}
          onSelectTab={setCodeTab}
          onCopy={copyWithToast}
        />

        <DetectorsSection isDark={isDark} />

        <DeterminismSection />
      </main>

      <FooterSection onCopy={copyWithToast} />

      <Toast message={toast} />
    </div>
  );
}

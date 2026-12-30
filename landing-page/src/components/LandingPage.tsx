"use client";

import { useCallback, useEffect, useState } from "react";
import type { CodeTabKey } from "@/data/content";
import { useSite } from "@/lib/site";
import { DetectorsSection } from "./DetectorsSection";
import { DeterminismSection } from "./DeterminismSection";
import { FooterSection } from "./FooterSection";
import { HeroSection } from "./HeroSection";
import { HowItWorksSection } from "./HowItWorksSection";
import { Navbar } from "./Navbar";
import { Toast } from "./Toast";

export function LandingPage() {
  const { isDark, toggleTheme, toast, copy } = useSite();
  const [codeTab, setCodeTab] = useState<CodeTabKey>("amplify");

  const jumpToMcp = useCallback(() => {
    setCodeTab("mcp");
    document.getElementById("code-switcher")?.scrollIntoView({
      behavior: "smooth",
      block: "center",
    });
  }, []);

  // The header of the other pages links to /#mcp.
  useEffect(() => {
    if (window.location.hash === "#mcp") jumpToMcp();
  }, [jumpToMcp]);

  return (
    <div className="min-h-screen w-full">
      <Navbar
        isDark={isDark}
        onToggleTheme={toggleTheme}
        onJumpMcp={jumpToMcp}
        onCopy={copy}
      />

      <main>
        <HeroSection
          isDark={isDark}
          onJumpMcp={jumpToMcp}
          onCopy={copy}
        />

        <HowItWorksSection
          isDark={isDark}
          activeTab={codeTab}
          onSelectTab={setCodeTab}
          onCopy={copy}
        />

        <DetectorsSection isDark={isDark} />

        <DeterminismSection />
      </main>

      <FooterSection onCopy={copy} />

      <Toast message={toast} />
    </div>
  );
}

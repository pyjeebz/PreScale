"use client";

import { useCallback, useEffect, useRef, useState } from "react";

/** What every page shares: the light and dark theme, and copying with a short message. */
export function useSite() {
  const [isDark, setIsDark] = useState(true);
  const [toast, setToast] = useState<string | null>(null);
  const toastTimer = useRef<number | null>(null);

  useEffect(() => {
    try {
      if (localStorage.getItem("prescale-theme") === "light") setIsDark(false);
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
      document
        .querySelector('meta[name="theme-color"]')
        ?.setAttribute("content", nextDark ? "#252525" : "#ffffff");
      return nextDark;
    });
  }, []);

  const copy = useCallback((text: string, label: string) => {
    navigator.clipboard?.writeText(text).catch(() => {});
    setToast(label);
    if (toastTimer.current) window.clearTimeout(toastTimer.current);
    toastTimer.current = window.setTimeout(() => setToast(null), 2200);
  }, []);

  return { isDark, toggleTheme, toast, copy };
}

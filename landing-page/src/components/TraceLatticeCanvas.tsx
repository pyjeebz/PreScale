"use client";

import { useEffect, useRef } from "react";

interface TraceLatticeCanvasProps {
  isDark: boolean;
}

export function TraceLatticeCanvas({ isDark }: TraceLatticeCanvasProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    let rafId = 0;
    let visible = true;
    const start = performance.now();

    const resize = () => {
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      const rect = canvas.getBoundingClientRect();
      if (rect.width === 0 || rect.height === 0) return;
      canvas.width = Math.floor(rect.width * dpr);
      canvas.height = Math.floor(rect.height * dpr);
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    };

    const draw = (t: number) => {
      const rect = canvas.getBoundingClientRect();
      if (rect.width === 0 || rect.height === 0) return;
      const w = rect.width;
      const h = rect.height;
      const midX = w * 0.5;
      const padX = w < 640 ? 16 : 32;

      ctx.clearRect(0, 0, w, h);

      const lineCol = isDark ? "rgba(255,255,255,0.065)" : "rgba(37,37,37,0.08)";
      const rulerCol = isDark ? "rgba(255,255,255,0.34)" : "rgba(37,37,37,0.42)";
      const grey = isDark ? "#B8B8B8" : "#737373";
      const blue = isDark ? "#79A8FF" : "#1F62D0";
      const tickSpacing = w < 640 ? 44 : 62;

      // Quantized 50ms virtual-time clock lines on the right of SEAM
      ctx.strokeStyle = lineCol;
      ctx.lineWidth = 1;
      ctx.font = '10px var(--font-geist-mono), ui-monospace, monospace';
      ctx.fillStyle = rulerCol;
      ctx.textAlign = "center";

      let tick = 1;
      for (let x = midX + tickSpacing; x < w - padX; x += tickSpacing) {
        ctx.beginPath();
        ctx.moveTo(x, 26);
        ctx.lineTo(x, h - 18);
        ctx.stroke();
        if (tick <= 6) {
          ctx.fillText(`${tick * 50}ms`, x, 16);
        }
        tick++;
      }

      // Center vertical BOUNDARY SEAM gate
      ctx.strokeStyle = grey;
      ctx.globalAlpha = 0.62;
      ctx.lineWidth = 1.3;
      ctx.setLineDash([4, 4]);
      ctx.beginPath();
      ctx.moveTo(midX, 22);
      ctx.lineTo(midX, h - 14);
      ctx.stroke();
      ctx.setLineDash([]);
      ctx.fillStyle = grey;
      ctx.globalAlpha = 0.9;
      ctx.fillText("SEAM", midX, 14);
      ctx.globalAlpha = 1;

      const lanes = 7;
      const maxCols = Math.max(2, Math.floor((w - padX - midX) / tickSpacing));
      for (let i = 0; i < lanes; i++) {
        const y = 42 + i * 32;
        ctx.strokeStyle = lineCol;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(padX, y);
        ctx.lineTo(w - padX, y);
        ctx.stroke();

        // Left: uncontrolled concurrent spans
        const travel = Math.max(36, midX - padX - 52);
        const lx = padX + 4 + ((t * (42 + i * 9) + i * 73) % travel);
        ctx.strokeStyle = isDark ? "rgba(255,255,255,0.32)" : "rgba(37,37,37,0.32)";
        ctx.lineWidth = 1.6;
        ctx.beginPath();
        ctx.moveTo(lx, y);
        ctx.lineTo(Math.min(midX - 6, lx + 42), y);
        ctx.stroke();

        // Right: quantized 50ms deterministic spans
        const step = Math.floor((t * 1.25 + i * 0.55) % maxCols);
        const rx = midX + tickSpacing * (step + 1);
        if (rx < w - padX - 18) {
          const broke = i === 4 && step === Math.min(2, maxCols - 1);
          ctx.strokeStyle = broke ? blue : grey;
          ctx.lineWidth = broke ? 2.2 : 1.6;
          ctx.beginPath();
          ctx.moveTo(rx, y);
          ctx.lineTo(Math.min(w - padX, rx + Math.min(44, tickSpacing - 14)), y);
          ctx.stroke();
          ctx.fillStyle = broke ? blue : grey;
          ctx.fillRect(rx - 2, y - 2, 4, 4);
        }
      }
    };

    resize();
    const ro = new ResizeObserver(() => {
      resize();
      if (reduceMotion) draw(1.2);
    });
    ro.observe(canvas);

    const io = new IntersectionObserver(
      (entries) => {
        visible = entries[0]?.isIntersecting ?? true;
      },
      { threshold: 0.01 }
    );
    io.observe(canvas);

    if (reduceMotion) {
      draw(1.2);
    } else {
      const loop = (now: number) => {
        if (visible) draw((now - start) / 1000);
        rafId = requestAnimationFrame(loop);
      };
      rafId = requestAnimationFrame(loop);
    }

    return () => {
      cancelAnimationFrame(rafId);
      ro.disconnect();
      io.disconnect();
    };
  }, [isDark]);

  return (
    <canvas
      ref={canvasRef}
      aria-hidden="true"
      className="pointer-events-none block h-full w-full"
    />
  );
}

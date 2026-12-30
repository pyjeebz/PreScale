"use client";

import { useEffect, useRef } from "react";

export function ConvergingSeedGateCanvas() {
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
      const cx = w * 0.5;
      const apexY = 92;

      ctx.clearRect(0, 0, w, h);

      const grey = "#B8B8B8";
      const blue = "#79A8FF";

      for (let i = -5; i <= 5; i++) {
        const bx = cx + i * (w * 0.088);
        const tx = cx + i * 10;
        const grad = ctx.createLinearGradient(bx, h, tx, apexY);
        grad.addColorStop(0, "rgba(255,255,255,0.22)");
        grad.addColorStop(0.55, "rgba(121,168,255,0.30)");
        grad.addColorStop(1, "rgba(121,168,255,0)");
        ctx.strokeStyle = grad;
        ctx.lineWidth = i % 2 === 0 ? 1.2 : 0.75;
        ctx.beginPath();
        ctx.moveTo(bx, h);
        ctx.lineTo(tx, apexY);
        ctx.stroke();

        const p = reduceMotion ? 0.35 + (Math.abs(i) % 4) * 0.12 : (t * 0.28 + (i + 6) * 0.14) % 1;
        const px = bx + (tx - bx) * p;
        const py = h - (h - apexY) * p;
        ctx.fillStyle = p < 0.42 ? grey : blue;
        ctx.globalAlpha = reduceMotion ? 0.7 : Math.sin(p * Math.PI) * 0.8;
        ctx.fillRect(px - 2, py - 2, 4, 4);
        ctx.globalAlpha = 1;
      }
    };

    resize();
    const ro = new ResizeObserver(() => {
      resize();
      if (reduceMotion) draw(0);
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
      draw(0);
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
  }, []);

  return (
    <canvas
      ref={canvasRef}
      aria-hidden="true"
      className="pointer-events-none absolute inset-0 h-full w-full"
    />
  );
}

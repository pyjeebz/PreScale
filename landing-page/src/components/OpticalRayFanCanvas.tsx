"use client";

import { useEffect, useRef } from "react";

interface OpticalRayFanCanvasProps {
  isDark: boolean;
  gridRef: React.RefObject<HTMLDivElement | null>;
  /** The line of text that the rays start right below. */
  aboveRef: React.RefObject<HTMLElement | null>;
}

export function OpticalRayFanCanvas({ isDark, gridRef, aboveRef }: OpticalRayFanCanvasProps) {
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

      ctx.clearRect(0, 0, w, h);

      const gridEl = gridRef.current;
      let gridTopY = h - 220;
      let gridLeft = Math.max(24, (w - 1232) / 2);
      let gridW = Math.min(w - 48, 1232);
      const cols = w < 640 ? 2 : 4;

      if (gridEl) {
        const gr = gridEl.getBoundingClientRect();
        gridTopY = Math.max(300, gr.top - rect.top);
        gridLeft = gr.left - rect.left;
        gridW = gr.width;
      }

      const seams = Array.from({ length: cols + 1 }, (_, i) => gridLeft + (gridW * i) / cols);
      const above = aboveRef.current?.getBoundingClientRect();
      const seamY = above ? above.bottom - rect.top + 9 : Math.min(182, gridTopY * 0.28);
      const lineCol = isDark ? "rgba(255,255,255,0.10)" : "rgba(37,37,37,0.11)";
      const grey = isDark ? "#B8B8B8" : "#737373";
      const blue = isDark ? "#79A8FF" : "#1F62D0";
      const tint = (alpha: number) => (isDark ? `rgba(121,168,255,${alpha})` : `rgba(31,98,208,${alpha})`);

      // Single incoming beam from top edge to boundary seam
      const topGrad = ctx.createLinearGradient(0, 20, 0, seamY);
      topGrad.addColorStop(0, tint(0));
      topGrad.addColorStop(1, tint(0.85));
      ctx.strokeStyle = topGrad;
      ctx.lineWidth = 1.6;
      ctx.beginPath();
      ctx.moveTo(cx, 20);
      ctx.lineTo(cx, seamY);
      ctx.stroke();

      if (!reduceMotion) {
        const inP = (t * 0.52) % 1;
        ctx.fillStyle = blue;
        ctx.globalAlpha = Math.sin(inP * Math.PI) * 0.85;
        ctx.fillRect(cx - 1.5, 20 + inP * (seamY - 20) - 5, 3, 10);
        ctx.globalAlpha = 1;
      }

      // Horizontal boundary seam plane
      const hGrad = ctx.createLinearGradient(seams[0], 0, seams[seams.length - 1], 0);
      hGrad.addColorStop(0, tint(0));
      hGrad.addColorStop(0.5, tint(0.42));
      hGrad.addColorStop(1, tint(0));
      ctx.strokeStyle = hGrad;
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(seams[0], seamY);
      ctx.lineTo(seams[seams.length - 1], seamY);
      ctx.stroke();

      ctx.fillStyle = blue;
      ctx.globalAlpha = 0.72;
      ctx.fillRect(cx - 2.5, seamY - 2.5, 5, 5);
      ctx.globalAlpha = 1;

      // Symmetrical 1 -> N rays landing directly on the grid column seams
      const targets: { x: number; primary: boolean; idx: number }[] = [];
      for (let i = 0; i < seams.length; i++) {
        targets.push({ x: seams[i], primary: true, idx: i });
        if (i < seams.length - 1) {
          targets.push({ x: (seams[i] + seams[i + 1]) / 2, primary: false, idx: i });
        }
      }

      for (const tg of targets) {
        const g = ctx.createLinearGradient(cx, seamY, tg.x, gridTopY);
        g.addColorStop(0, tint(tg.primary ? 0.48 : 0.2));
        g.addColorStop(0.55, tg.primary ? tint(0.16) : lineCol);
        g.addColorStop(1, lineCol);
        ctx.strokeStyle = g;
        ctx.lineWidth = tg.primary ? 1.2 : 0.75;
        ctx.beginPath();
        ctx.moveTo(cx, seamY);
        ctx.lineTo(tg.x, gridTopY);
        ctx.stroke();

        if (tg.primary) {
          const p = reduceMotion ? 0.45 + (tg.idx % 3) * 0.14 : (t * 0.34 + tg.idx * 0.17) % 1;
          const px = cx + (tg.x - cx) * p;
          const py = seamY + (gridTopY - seamY) * p;
          const broke = tg.idx === seams.length - 2 && p > 0.52;
          ctx.fillStyle = broke ? blue : grey;
          ctx.globalAlpha = reduceMotion ? 0.75 : Math.sin(p * Math.PI) * 0.88;
          ctx.fillRect(px - 2, py - 2, 4, 4);
          ctx.globalAlpha = 1;
        }
      }
    };

    resize();
    const ro = new ResizeObserver(() => {
      resize();
      if (reduceMotion) draw(0);
    });
    ro.observe(canvas);
    if (gridRef.current) ro.observe(gridRef.current);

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
  }, [isDark, gridRef, aboveRef]);

  return (
    <canvas
      ref={canvasRef}
      aria-hidden="true"
      className="pointer-events-none absolute inset-0 h-full w-full"
    />
  );
}

"use client";

export function Toast({ message }: { message: string | null }) {
  if (!message) return null;

  return (
    <div
      role="status"
      aria-live="polite"
      className="popover-enter-up font-mono-code fixed bottom-5 right-5 z-50 rounded-full border px-4 py-2 text-xs shadow-2xl"
      style={{
        backgroundColor: "var(--ps-card)",
        borderColor: "var(--ps-border-strong)",
        color: "var(--ps-fg)",
        paddingBottom: "calc(0.5rem + env(safe-area-inset-bottom, 0px))",
      }}
    >
      {message}
    </div>
  );
}

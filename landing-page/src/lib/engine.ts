"use client";

import { useCallback, useEffect, useRef, useState } from "react";

// The shapes come from internal/playground and internal/store.

export interface TraceEvent {
  id: string;
  virtual_ts_ms: number;
  logical_request_id: string;
  seam: string;
  direction: "inbound" | "outbound";
  operation: string;
  injected_fault: string;
  duration_ms: number;
  status: string;
  waited_ms?: number;
}

export interface Violation {
  type: string;
  logical_request_id: string;
  event_ids: string[];
  message: string;
  recovery_hint: string;
}

export interface Fault {
  type: string;
  match: string;
}

export type Status = "pass" | "fail" | "inconclusive";

export interface Attempt {
  copies: number;
  status: Status;
  events: TraceEvent[] | null;
  violations: Violation[] | null;
}

export interface Step extends Attempt {
  fault: string;
}

export interface Result extends Attempt {
  reason: string;
  passed_up_to: number;
  cause: string;
  faults: Fault[] | null;
  advice: string;
  errors: number;
}

export interface Failure {
  copies: number;
  faults: Fault[] | null;
  rule: string;
}

export interface EngineRequest {
  shop: string;
  choices: Record<string, string>;
  seed: number;
  replay?: Failure;
}

interface Pending {
  id: number;
  onStep: (step: Step) => void;
  onDone: (result: Result) => void;
  onError: (message: string) => void;
}

const BROKEN = "PreScale couldn't start in this browser.";

/** PreScale itself, compiled for the browser. A new run stops the one before it. */
export function useEngine() {
  const [state, setState] = useState<"loading" | "ready" | "broken">("loading");
  const worker = useRef<Worker | null>(null);
  const pending = useRef<Pending | null>(null);

  useEffect(() => {
    const w = new Worker("/engine/worker.js");
    const broken = () => {
      setState("broken");
      pending.current?.onError(BROKEN);
    };
    w.onerror = broken;
    w.onmessage = ({ data }) => {
      if (data.kind === "ready") return setState("ready");
      if (data.kind === "broken") return broken();
      const p = pending.current;
      if (!p || p.id !== data.id) return;
      if (data.kind === "step") p.onStep(data.value);
      else if (data.kind === "result") p.onDone(data.value);
      else p.onError(data.value);
    };
    worker.current = w;
    return () => w.terminate();
  }, []);

  const run = useCallback(
    (request: EngineRequest, onStep: (step: Step) => void) =>
      new Promise<Result>((onDone, reject) => {
        const id = (pending.current?.id ?? 0) + 1;
        pending.current = { id, onStep, onDone, onError: (m) => reject(new Error(m)) };
        worker.current?.postMessage({ id, request });
      }),
    []
  );

  return { state, run };
}

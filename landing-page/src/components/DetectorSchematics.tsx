import type { DetectorId } from "@/data/content";

export function DetectorSchematicSvg({ id, isDark }: { id: DetectorId; isDark: boolean }) {
  const fg = isDark ? "#FBFBFB" : "#252525";
  const muted = isDark ? "#B8B8B8" : "#666666";
  const boxStroke = isDark ? "#666666" : "#999999";
  const boxFill = isDark ? "#252525" : "#F8F8F8";
  const failFill = isDark ? "#2E201C" : "#FEF2EE";
  const blueText = isDark ? "#79A8FF" : "#1F62D0";
  const divider = isDark ? "#444444" : "#DDDDDD";
  const font = "var(--font-geist-mono), ui-monospace, monospace";

  switch (id) {
    case "duplicate":
      return (
        <svg viewBox="0 0 432 154" className="h-auto w-full" fill="none">
          <rect x="4" y="16" width="96" height="44" stroke={boxStroke} fill={boxFill} />
          <text x="52" y="35" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            COPY 1
          </text>
          <text x="52" y="50" fill={muted} fontFamily={font} fontSize="9" textAnchor="middle">
            /checkout
          </text>
          <line x1="100" y1="30" x2="178" y2="30" stroke="#3B6FD8" strokeWidth="1.5" />
          <polygon points="178,26 186,30 178,34" fill="#3B6FD8" />
          <text x="145" y="21" fill={blueText} fontFamily={font} fontSize="8.5" textAnchor="middle">
            try 1 · timeout
          </text>
          <line
            x1="100"
            y1="48"
            x2="178"
            y2="108"
            stroke="#C04E2A"
            strokeWidth="1.5"
            strokeDasharray="4 3"
          />
          <polygon points="175,111 185,112 180,103" fill="#C04E2A" />
          <text x="108" y="108" fill="#C04E2A" fontFamily={font} fontSize="8.5" textAnchor="middle">
            try 2 · no key
          </text>
          <rect x="188" y="10" width="116" height="40" stroke="#3B6FD8" fill={boxFill} />
          <text x="246" y="28" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            POST /v1/orders
          </text>
          <text x="246" y="42" fill={blueText} fontFamily={font} fontSize="9" textAnchor="middle">
            committed #1
          </text>
          <rect x="188" y="92" width="116" height="40" stroke="#C04E2A" fill={failFill} />
          <text x="246" y="110" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            POST /v1/orders
          </text>
          <text x="246" y="124" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            committed #2
          </text>
          <line x1="304" y1="30" x2="338" y2="70" stroke={boxStroke} />
          <line x1="304" y1="112" x2="338" y2="76" stroke="#C04E2A" strokeWidth="1.2" />
          <rect x="338" y="46" width="90" height="54" stroke="#C04E2A" strokeWidth="1.5" fill={failFill} />
          <circle cx="352" cy="60" r="3.5" fill="#EF4444" />
          <text x="389" y="63" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            FAIL
          </text>
          <text x="383" y="80" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            2x side effect
          </text>
          <text x="383" y="92" fill={muted} fontFamily={font} fontSize="8" textAnchor="middle">
            expected 1x
          </text>
        </svg>
      );

    case "retry":
      return (
        <svg viewBox="0 0 432 154" className="h-auto w-full" fill="none">
          <rect x="4" y="44" width="94" height="56" stroke={boxStroke} fill={boxFill} />
          <text x="51" y="68" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            11 COPIES
          </text>
          <text x="51" y="84" fill={muted} fontFamily={font} fontSize="9" textAnchor="middle">
            t = 0 ms
          </text>
          <line x1="98" y1="72" x2="150" y2="72" stroke="#3B6FD8" strokeWidth="1.5" />
          <rect x="152" y="20" width="124" height="104" stroke={boxStroke} fill={boxFill} />
          <text x="214" y="40" fill={muted} fontFamily={font} fontSize="9" textAnchor="middle">
            SEAM CEILING
          </text>
          <line x1="166" y1="50" x2="262" y2="50" stroke={divider} />
          <text x="214" y="70" fill={blueText} fontFamily={font} fontSize="10" textAnchor="middle">
            1..10 → 200 OK
          </text>
          <text x="214" y="90" fill="#C04E2A" fontFamily={font} fontSize="10" textAnchor="middle">
            11th → 429
          </text>
          <text x="214" y="110" fill={muted} fontFamily={font} fontSize="8.5" textAnchor="middle">
            Retry-After: 1000ms
          </text>
          <path
            d="M276 88 C312 88 312 136 214 136 C130 136 120 112 120 92"
            stroke="#C04E2A"
            strokeWidth="1.4"
            strokeDasharray="3 3"
            fill="none"
          />
          <text x="220" y="150" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            12x immediate retries (0ms wait)
          </text>
          <line x1="276" y1="72" x2="324" y2="72" stroke="#C04E2A" strokeWidth="1.5" />
          <rect x="326" y="44" width="102" height="56" stroke="#C04E2A" strokeWidth="1.5" fill={failFill} />
          <circle cx="340" cy="60" r="3.5" fill="#EF4444" />
          <text x="380" y="63" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            12x STORM
          </text>
          <text x="377" y="84" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            limit is 3x
          </text>
        </svg>
      );

    case "agent":
      return (
        <svg viewBox="0 0 432 154" className="h-auto w-full" fill="none">
          <rect x="8" y="40" width="104" height="60" stroke="#3B6FD8" fill={boxFill} />
          <text x="60" y="64" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            LLM SEAM
          </text>
          <text x="60" y="80" fill={blueText} fontFamily={font} fontSize="9" textAnchor="middle">
            /v1/chat
          </text>
          <line x1="112" y1="56" x2="188" y2="56" stroke="#3B6FD8" strokeWidth="1.5" />
          <polygon points="188,52 196,56 188,60" fill="#3B6FD8" />
          <text x="152" y="48" fill={muted} fontFamily={font} fontSize="8.5" textAnchor="middle">
            check_stock
          </text>
          <rect x="198" y="40" width="110" height="60" stroke="#C04E2A" fill={failFill} />
          <text x="253" y="64" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            TOOL API
          </text>
          <text x="253" y="80" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            HTTP 500
          </text>
          <line
            x1="198"
            y1="84"
            x2="120"
            y2="84"
            stroke="#C04E2A"
            strokeWidth="1.5"
            strokeDasharray="3 3"
          />
          <polygon points="120,80 112,84 120,88" fill="#C04E2A" />
          <text x="155" y="100" fill="#C04E2A" fontFamily={font} fontSize="8.5" textAnchor="middle">
            error dropped
          </text>
          <path d="M253 100 C253 134 60 134 60 102" stroke="#C04E2A" strokeWidth="1.2" fill="none" />
          <text x="156" y="146" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            repeats identical tool call 25 times
          </text>
          <rect x="330" y="40" width="96" height="60" stroke="#C04E2A" strokeWidth="1.5" fill={failFill} />
          <circle cx="344" cy="56" r="3.5" fill="#EF4444" />
          <text x="382" y="59" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            RUNAWAY
          </text>
          <text x="378" y="80" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            25x &gt; max 3
          </text>
        </svg>
      );

    case "pool":
      return (
        <svg viewBox="0 0 432 154" className="h-auto w-full" fill="none">
          <text x="8" y="20" fill={muted} fontFamily={font} fontSize="9">
            PG POOL (max_pool_size = 10)
          </text>
          <rect x="8" y="30" width="296" height="24" stroke="#3B6FD8" fill={boxFill} />
          <rect x="10" y="32" width="44" height="20" fill="#3B6FD8" />
          <text x="32" y="46" fill="#FFFFFF" fontFamily={font} fontSize="8.5" textAnchor="middle">
            BEGIN
          </text>
          <rect x="58" y="32" width="198" height="20" fill="#C04E2A" fillOpacity="0.38" />
          <text x="157" y="45.5" fill={fg} fontFamily={font} fontSize="8.5" textAnchor="middle">
            held: POST /charge (820ms)
          </text>
          <rect x="260" y="32" width="42" height="20" fill="#3B6FD8" />
          <text x="281" y="46" fill="#FFFFFF" fontFamily={font} fontSize="8.5" textAnchor="middle">
            COMMIT
          </text>
          <rect x="8" y="68" width="296" height="24" stroke={boxStroke} fill={boxFill} />
          <rect x="10" y="70" width="238" height="20" fill="#C04E2A" fillOpacity="0.22" />
          <text x="129" y="84" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            REQ 11 QUEUED · waited 780ms &gt; 500ms
          </text>
          <rect x="8" y="106" width="296" height="24" stroke={boxStroke} fill={boxFill} />
          <text x="156" y="122" fill={muted} fontFamily={font} fontSize="9" textAnchor="middle">
            REQ 12..100 BACKLOGGED
          </text>
          <rect x="322" y="30" width="104" height="100" stroke="#C04E2A" strokeWidth="1.5" fill={failFill} />
          <circle cx="338" cy="48" r="3.5" fill="#EF4444" />
          <text x="378" y="51" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            STARVED
          </text>
          <text x="374" y="78" fill="#C04E2A" fontFamily={font} fontSize="11" textAnchor="middle">
            780 ms
          </text>
          <text x="374" y="96" fill={muted} fontFamily={font} fontSize="8.5" textAnchor="middle">
            limit: 500 ms
          </text>
          <text x="374" y="114" fill={muted} fontFamily={font} fontSize="8" textAnchor="middle">
            culprit: /charge
          </text>
        </svg>
      );

    case "faults":
      return (
        <svg viewBox="0 0 432 154" className="h-auto w-full" fill="none">
          <rect x="12" y="24" width="112" height="104" stroke={boxStroke} fill={boxFill} />
          <text x="68" y="48" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            PROFILES
          </text>
          <text x="68" y="70" fill={blueText} fontFamily={font} fontSize="9" textAnchor="middle">
            timeout
          </text>
          <text x="68" y="86" fill={blueText} fontFamily={font} fontSize="9" textAnchor="middle">
            webhook-dup
          </text>
          <text x="68" y="102" fill={blueText} fontFamily={font} fontSize="9" textAnchor="middle">
            disconnect
          </text>
          <text x="68" y="118" fill={blueText} fontFamily={font} fontSize="9" textAnchor="middle">
            rate-limit / 500
          </text>
          <line x1="124" y1="76" x2="178" y2="76" stroke="#C04E2A" strokeWidth="1.5" />
          <polygon points="178,72 186,76 178,80" fill="#C04E2A" />
          <rect x="188" y="44" width="116" height="64" stroke="#C04E2A" fill={failFill} />
          <text x="246" y="70" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            1 COPY · EXACT
          </text>
          <text x="246" y="88" fill="#C04E2A" fontFamily={font} fontSize="9" textAnchor="middle">
            trigger: fault(x)
          </text>
          <line x1="304" y1="76" x2="342" y2="76" stroke="#3B6FD8" strokeWidth="1.5" />
          <rect x="344" y="44" width="80" height="64" stroke="#3B6FD8" fill={boxFill} />
          <text x="384" y="72" fill={fg} fontFamily={font} fontSize="10" textAnchor="middle">
            SEED
          </text>
          <text x="384" y="90" fill={blueText} fontFamily={font} fontSize="10" textAnchor="middle">
            #4819
          </text>
        </svg>
      );
  }
}

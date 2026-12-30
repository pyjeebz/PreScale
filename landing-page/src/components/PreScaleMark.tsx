export function PreScaleMark({
  inverted = false,
  size = 26,
}: {
  inverted?: boolean;
  size?: number;
}) {
  const outerFill = inverted ? "#FBFBFB" : "var(--ps-fg)";
  const innerFill = inverted ? "#252525" : "var(--ps-bg)";
  const lineColor = inverted ? "#1F62D0" : "var(--ps-logo-blue)";

  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 28 28"
      fill="none"
      aria-hidden="true"
    >
      <rect x="1" y="1" width="26" height="26" rx="6" fill={outerFill} />
      <circle cx="7" cy="14" r="2.2" fill={innerFill} />
      <line
        x1="12.5"
        y1="5.5"
        x2="12.5"
        y2="22.5"
        stroke={lineColor}
        strokeWidth="2.1"
        strokeLinecap="round"
      />
      <path
        d="M15.5 9H22.5M15.5 14H22.5M15.5 19H22.5"
        stroke={innerFill}
        strokeWidth="2"
        strokeLinecap="round"
      />
    </svg>
  );
}

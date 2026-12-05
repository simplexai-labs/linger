import { useMemo } from "react";

import { cn } from "@/lib/cn";

import { encodeQrMatrix } from "./qr-code";

/** A QR code drawn as one SVG path, white on any surface. */
export function QrCodeGraphic({
  className,
  label,
  value,
}: {
  className?: string;
  label: string;
  value: string;
}) {
  const matrix = useMemo(() => encodeQrMatrix(value), [value]);
  const pathData = useMemo(() => {
    if (!matrix) return "";
    const parts: string[] = [];
    for (let r = 0; r < matrix.size; r += 1) {
      for (let c = 0; c < matrix.size; c += 1) {
        if (matrix.modules[r * matrix.size + c]) {
          parts.push(`M${String(c)},${String(r)}h1v1h-1z`);
        }
      }
    }
    return parts.join("");
  }, [matrix]);

  if (!matrix) return null;
  const pad = 4;
  const viewBox = `${String(-pad)} ${String(-pad)} ${String(matrix.size + pad * 2)} ${String(matrix.size + pad * 2)}`;

  return (
    <svg
      aria-label={label}
      className={cn("size-52 rounded-xl bg-white p-2", className)}
      role="img"
      shapeRendering="crispEdges"
      viewBox={viewBox}
    >
      <rect
        fill="#ffffff"
        height={matrix.size + pad * 2}
        width={matrix.size + pad * 2}
        x={-pad}
        y={-pad}
      />
      <path d={pathData} fill="#111111" />
    </svg>
  );
}

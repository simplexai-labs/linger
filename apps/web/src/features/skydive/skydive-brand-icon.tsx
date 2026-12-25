import { cn } from "@/lib/cn";

/**
 * Linger Skydive brand icon: speech bubble with negative-space cursor arrow.
 * Renders as a single transparent-cutout vector path using `currentColor` so it
 * adapts cleanly across light/dark surfaces at 14px–1024px.
 */
export function SkydiveBrandIcon({
  className = "size-4",
  decorative = true,
}: {
  className?: string;
  decorative?: boolean;
}) {
  return (
    <svg
      aria-hidden={decorative || undefined}
      aria-label={decorative ? undefined : "Linger Skydive"}
      className={cn("shrink-0 select-none", className)}
      fill="none"
      role={decorative ? undefined : "img"}
      viewBox="0 0 1024 1024"
    >
      <path
        d="M 720.1 863.9 A 424 424 0 0 1 338.1 869.1 L 166.2 948.0 L 229.5 793.0 A 424 424 0 1 1 822.6 789.1 L 660.0 568.5 L 833.5 568.0 L 356.2 308.4 L 475.5 754.1 L 567.0 656.0 Z"
        fill="currentColor"
      />
    </svg>
  );
}

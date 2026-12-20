import { useEffect, useRef, useState, type ReactNode } from "react";

export function Popover({
  trigger,
  children,
  width = "w-80",
  align = "left",
  label,
}: {
  trigger: (open: boolean) => ReactNode;
  children: (close: () => void) => ReactNode;
  width?: string;
  align?: "left" | "right";
  label: string;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    function onDown(e: MouseEvent) {
      const target = e.target as Element;
      if (ref.current?.contains(target)) return;
      if (target.closest?.("[data-popover-portal]")) return;
      setOpen(false);
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") setOpen(false);
    }
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  return (
    <div ref={ref} className="relative">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        aria-label={label}
        className="block"
      >
        {trigger(open)}
      </button>
      {open && (
        <div
          role="dialog"
          aria-label={label}
          className={`absolute top-full z-40 mt-2 max-h-[60vh] max-w-[calc(100vw-2rem)] overflow-y-auto rounded-md border border-edge bg-surface p-2 ${width} ${
            align === "right" ? "right-0" : "left-0"
          }`}
        >
          {children(() => setOpen(false))}
        </div>
      )}
    </div>
  );
}

export function Chip({
  icon,
  children,
  active = false,
  mono = false,
}: {
  icon?: ReactNode;
  children: ReactNode;
  active?: boolean;
  mono?: boolean;
}) {
  return (
    <span
      className={`inline-flex max-w-56 items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs transition-colors ${
        active
          ? "border-accent-muted bg-accent-soft text-accent"
          : "border-edge text-fg-3 hover:border-fg-4 hover:text-fg"
      } ${mono ? "font-mono" : "font-medium"}`}
    >
      {icon}
      <span className="truncate">{children}</span>
    </span>
  );
}

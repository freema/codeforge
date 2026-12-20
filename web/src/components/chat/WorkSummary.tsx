import { useState, type ReactNode } from "react";
import { ChevronRight } from "lucide-react";

export function WorkSummary({
  label,
  activity,
  active = false,
  tone = "default",
  defaultOpen = false,
  open: openProp,
  onOpenChange,
  children,
}: {
  label: ReactNode;
  activity?: ReactNode;
  active?: boolean;
  tone?: "default" | "danger";
  defaultOpen?: boolean;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  children?: ReactNode;
}) {
  const [openState, setOpenState] = useState(defaultOpen);
  const open = openProp ?? openState;
  function setOpen(next: (v: boolean) => boolean) {
    const value = next(open);
    setOpenState(value);
    onOpenChange?.(value);
  }
  const expandable = children != null && children !== false;

  return (
    <div className="min-w-0">
      <button
        type="button"
        onClick={() => expandable && setOpen((v) => !v)}
        aria-expanded={expandable ? open : undefined}
        disabled={!expandable}
        className={`group flex max-w-full items-center gap-2 rounded-md py-1 pr-2 text-left text-xs transition-colors ${
          tone === "danger" ? "text-danger" : "text-fg-3"
        } ${expandable ? "hover:text-fg" : "cursor-default"}`}
      >
        {active ? (
          <span className="animate-ember size-1.5 shrink-0 rounded-full bg-accent" />
        ) : null}
        <span className="truncate">
          {label}
          {activity ? <span className="text-fg-4"> · {activity}</span> : null}
        </span>
        {expandable && (
          <ChevronRight
            className={`size-3.5 shrink-0 transition-transform ${open ? "rotate-90" : ""}`}
          />
        )}
      </button>
      {expandable && open && (
        <div className="mt-2 mb-1 border-l-2 border-edge pl-3 text-sm">
          {children}
        </div>
      )}
    </div>
  );
}

import { useEffect, useRef, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { Ellipsis } from "lucide-react";

export function ChatMenu({
  children,
  label = "More actions",
}: {
  children: ReactNode;
  label?: string;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    function onDown(e: MouseEvent) {
      if (ref.current && !ref.current.contains(e.target as Node))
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
        aria-label={label}
        aria-expanded={open}
        title={label}
        className="rounded-md p-2 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg"
      >
        <Ellipsis className="size-4" />
      </button>
      {open && (
        <div
          role="menu"
          onClick={() => setOpen(false)}
          className="absolute top-full right-0 z-40 mt-1 w-64 overflow-hidden rounded-md border border-edge bg-surface py-1"
        >
          {children}
        </div>
      )}
    </div>
  );
}

export function ChatMenuItem({
  icon,
  children,
  onClick,
  href,
  external = false,
  disabled = false,
  tone = "default",
}: {
  icon?: ReactNode;
  children: ReactNode;
  onClick?: () => void;
  href?: string;
  external?: boolean;
  disabled?: boolean;
  tone?: "default" | "danger";
}) {
  const cls = `flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm transition-colors disabled:opacity-50 ${
    tone === "danger"
      ? "text-danger hover:bg-danger/10"
      : "text-fg-2 hover:bg-surface-alt hover:text-fg"
  }`;
  if (href && external) {
    return (
      <a
        role="menuitem"
        href={href}
        target="_blank"
        rel="noreferrer"
        className={cls}
      >
        {icon}
        {children}
      </a>
    );
  }
  if (href) {
    return (
      <Link role="menuitem" to={href} className={cls}>
        {icon}
        {children}
      </Link>
    );
  }
  return (
    <button
      role="menuitem"
      type="button"
      onClick={onClick}
      disabled={disabled}
      className={cls}
    >
      {icon}
      {children}
    </button>
  );
}

export function ChatMenuSection({ children }: { children: ReactNode }) {
  return (
    <div className="border-t border-edge py-1 first:border-t-0">{children}</div>
  );
}

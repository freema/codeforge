import { useEffect, useRef, type ReactNode } from "react";
import { ArrowUp, Loader2 } from "lucide-react";

export function Composer({
  value,
  onChange,
  onSubmit,
  placeholder = "Send a message",
  disabled = false,
  pending = false,
  canSubmit = true,
  allowEmpty = false,
  leading,
  footer,
  autoFocus = false,
  minRows = 1,
}: {
  value: string;
  onChange: (value: string) => void;
  onSubmit: () => void;
  placeholder?: string;
  disabled?: boolean;
  pending?: boolean;
  canSubmit?: boolean;
  allowEmpty?: boolean;
  leading?: ReactNode;
  footer?: ReactNode;
  autoFocus?: boolean;
  minRows?: number;
}) {
  const ref = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 240)}px`;
  }, [value]);

  const sendDisabled =
    disabled || pending || !canSubmit || (!allowEmpty && !value.trim());

  function submit() {
    if (!sendDisabled) onSubmit();
  }

  return (
    <div
      className={`rounded-3xl border border-edge bg-surface px-3 py-2 transition-colors focus-within:border-fg-4 ${
        disabled ? "opacity-70" : ""
      }`}
    >
      <div className="flex items-end gap-2">
        {leading && (
          <div className="flex shrink-0 items-center pb-1">{leading}</div>
        )}
        <textarea
          ref={ref}
          name="message"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={(e) => {
            if (
              e.key === "Enter" &&
              !e.shiftKey &&
              !e.nativeEvent.isComposing
            ) {
              e.preventDefault();
              submit();
            }
          }}
          rows={minRows}
          disabled={disabled}
          autoFocus={autoFocus}
          placeholder={placeholder}
          aria-label={placeholder}
          className="max-h-60 min-h-9 flex-1 resize-none bg-transparent px-1 py-2 text-sm leading-relaxed text-fg placeholder-fg-4 focus:outline-none disabled:cursor-not-allowed"
        />
        <button
          type="button"
          onClick={submit}
          disabled={sendDisabled}
          aria-label="Send"
          className="mb-1 flex size-8 shrink-0 items-center justify-center rounded-full bg-accent text-white transition-colors hover:bg-accent-hover disabled:bg-surface-alt disabled:text-fg-4"
        >
          {pending ? (
            <Loader2 className="size-4 animate-spin" />
          ) : (
            <ArrowUp className="size-4" />
          )}
        </button>
      </div>
      {footer && (
        <div className="flex flex-wrap items-center gap-1.5 px-1 pt-1 pb-0.5">
          {footer}
        </div>
      )}
    </div>
  );
}

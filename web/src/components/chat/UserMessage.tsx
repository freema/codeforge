import type { ReactNode } from "react";

export function UserMessage({
  children,
  meta,
}: {
  children: ReactNode;
  meta?: ReactNode;
}) {
  return (
    <div className="flex flex-col items-end gap-1">
      <div className="max-w-[85%] rounded-2xl rounded-br-md border border-edge bg-surface-alt px-4 py-2.5 text-sm leading-relaxed whitespace-pre-wrap break-words text-fg">
        {children}
      </div>
      {meta && (
        <div className="px-2 font-mono text-[10px] text-fg-4">{meta}</div>
      )}
    </div>
  );
}

import type { ReactNode } from "react";
import MarkdownText from "../MarkdownText";

export function AssistantMessage({
  text,
  children,
}: {
  text?: string;
  children?: ReactNode;
}) {
  return (
    <div className="min-w-0 text-sm leading-relaxed text-fg">
      {text ? <MarkdownText text={text} size="sm" /> : null}
      {children}
    </div>
  );
}

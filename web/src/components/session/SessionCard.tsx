import { useState } from "react";
import { Link } from "react-router";
import { ChevronRight, FileDiff, Loader2 } from "lucide-react";
import { useSession } from "../../hooks/useSession";
import MarkdownText from "../MarkdownText";
import { formatCost, formatTimeAgo } from "../../lib/formatters";
import { repoName, sessionTitle } from "../../lib/sessionText";
import { SessionStatusDot, sessionStatusLabel } from "./SessionStatusDot";
import type { Session, SessionSummary } from "../../types";

type CardSession = Session | SessionSummary;

function filesChanged(s: CardSession): number {
  const c = s.changes_summary;
  return c ? c.files_modified + c.files_created + c.files_deleted : 0;
}

function costOf(s: CardSession): number | undefined {
  return ("cost_usd" in s && s.cost_usd) || s.usage?.cost_usd || undefined;
}

export function SessionCard({
  session: given,
  sessionId,
  variant = "card",
  active = false,
  onNavigate,
}: {
  session?: CardSession;
  sessionId?: string;
  variant?: "card" | "row";
  active?: boolean;
  onNavigate?: () => void;
}) {
  const { data: fetched, isLoading } = useSession(
    given ? undefined : sessionId,
  );
  const session = given ?? fetched;
  const [open, setOpen] = useState(false);

  if (!session) {
    return isLoading ? (
      <div className="flex items-center gap-2 px-3 py-2 text-xs text-fg-4">
        <Loader2 className="size-3.5 animate-spin" />
        Loading session…
      </div>
    ) : null;
  }

  const title = sessionTitle(session);
  const files = filesChanged(session);
  const cost = costOf(session);

  if (variant === "row") {
    return (
      <Link
        to={`/sessions/${session.id}`}
        onClick={onNavigate}
        title={title}
        className={`flex min-w-0 items-center gap-2 rounded-md px-3 py-1.5 text-sm transition-colors ${
          active
            ? "bg-surface-alt font-medium text-fg"
            : "text-fg-2 hover:bg-surface-alt hover:text-fg"
        }`}
      >
        <SessionStatusDot status={session.status} />
        <span className="min-w-0 flex-1 truncate">{title}</span>
      </Link>
    );
  }

  const detail = session.error || session.result;

  return (
    <div className="rounded-md border border-edge bg-surface">
      <div className="flex items-center gap-3 px-3 py-2.5">
        <Link
          to={`/sessions/${session.id}`}
          onClick={onNavigate}
          className="min-w-0 flex-1"
        >
          <span className="block truncate text-sm font-medium text-fg hover:text-accent">
            {title}
          </span>
          <span className="mt-0.5 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 font-mono text-[11px] text-fg-3">
            <span className="inline-flex items-center gap-1.5">
              <SessionStatusDot status={session.status} />
              {sessionStatusLabel(session.status, session.waiting_for_quota)}
            </span>
            <span className="truncate">{repoName(session.repo_url)}</span>
            {session.iteration > 1 && <span>{session.iteration} turns</span>}
            {files > 0 && (
              <span className="inline-flex items-center gap-1">
                <FileDiff className="size-3" />
                {files} {files === 1 ? "file" : "files"}
              </span>
            )}
            {cost !== undefined && <span>{formatCost(cost)}</span>}
            <span className="text-fg-4">
              {formatTimeAgo(session.created_at)}
            </span>
          </span>
        </Link>
        {detail && (
          <button
            type="button"
            onClick={() => setOpen((v) => !v)}
            aria-expanded={open}
            aria-label={open ? "Collapse" : "Expand"}
            className="rounded-md p-1.5 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg"
          >
            <ChevronRight
              className={`size-4 transition-transform ${open ? "rotate-90" : ""}`}
            />
          </button>
        )}
      </div>
      {open && detail && (
        <div className="border-t border-edge px-3 py-2.5 text-fg-2">
          {session.error ? (
            <p className="font-mono text-xs text-danger">{session.error}</p>
          ) : (
            <MarkdownText text={detail} className="text-xs" />
          )}
        </div>
      )}
    </div>
  );
}

import { CircleAlert } from "lucide-react";
import { AssistantMessage, UserMessage, WorkSummary } from "../chat";
import { StreamEvents } from "./StreamEvents";
import { ChangesPanel } from "./ChangesPanel";
import { formatElapsed } from "../../lib/sessionText";
import type { Turn } from "../../lib/turns";
import type { QuotaWait } from "../../types";

const LIVE_STATUSES = [
  "cloning",
  "running",
  "reviewing",
  "creating_pr",
  "cancelling",
];

function seconds(turn: Turn, now: number): number | null {
  if (turn.usage?.duration_seconds) return turn.usage.duration_seconds;
  if (!turn.startedAt) return null;
  const start = new Date(turn.startedAt).getTime();
  const end = turn.endedAt ? new Date(turn.endedAt).getTime() : now;
  return Math.max(0, (end - start) / 1000);
}

function filesChanged(turn: Turn): number {
  const c = turn.changes;
  return c ? c.files_modified + c.files_created + c.files_deleted : 0;
}

function plural(n: number, one: string, many: string) {
  return `${n} ${n === 1 ? one : many}`;
}

function clock(ts?: string) {
  if (!ts) return undefined;
  return new Date(ts).toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function SessionTurn({
  turn,
  sessionId,
  isLast,
  showChanges,
  open,
  onOpenChange,
  waitingForQuota,
}: {
  turn: Turn;
  sessionId: string;
  isLast: boolean;
  showChanges: boolean;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  waitingForQuota?: QuotaWait;
}) {
  const live = isLast && LIVE_STATUSES.includes(turn.status);
  const queued = isLast && turn.status === "pending";
  const elapsed = seconds(turn, Date.now());
  const files = isLast ? filesChanged(turn) : 0;

  const parts: string[] = [];
  let activity: string | undefined;
  if (queued) {
    parts.push(waitingForQuota ? "Waiting for quota" : "Queued");
    if (waitingForQuota) {
      activity = `next attempt ${clock(waitingForQuota.next_attempt_at)}`;
    }
  } else if (live) {
    parts.push(turn.status === "cancelling" ? "Canceling…" : "Working…");
    activity = turn.activity || undefined;
  } else {
    const verb =
      turn.status === "failed"
        ? "Failed after"
        : turn.status === "canceled"
          ? "Canceled after"
          : "Worked for";
    parts.push(
      elapsed !== null
        ? `${verb} ${formatElapsed(elapsed)}`
        : verb.split(" ")[0]!,
    );
  }
  if (turn.steps > 0) parts.push(plural(turn.steps, "step", "steps"));
  if (files > 0) parts.push(`${plural(files, "file", "files")} changed`);

  const text = live ? turn.liveText : turn.finalText;
  const hasDetail = turn.events.length > 0 || (isLast && showChanges);

  return (
    <section
      id={`turn-${turn.number}`}
      className="flex scroll-mt-4 flex-col gap-3"
      aria-label={`Turn ${turn.number}`}
    >
      {turn.prompt && (
        <UserMessage meta={clock(turn.startedAt)}>{turn.prompt}</UserMessage>
      )}
      <div className="flex flex-col gap-2">
        <WorkSummary
          label={parts.join(" · ")}
          activity={activity}
          active={live}
          open={open}
          onOpenChange={onOpenChange}
        >
          {hasDetail ? (
            <div className="space-y-0.5 text-sm">
              <StreamEvents events={turn.events} isActive={live} />
              {isLast && showChanges && <ChangesPanel sessionId={sessionId} />}
            </div>
          ) : null}
        </WorkSummary>
        {text && <AssistantMessage text={text} />}
        {turn.error && (
          <p className="flex items-start gap-2 text-sm text-danger">
            <CircleAlert className="mt-0.5 size-4 shrink-0" />
            <span className="font-mono text-xs leading-relaxed">
              {turn.error}
            </span>
          </p>
        )}
      </div>
    </section>
  );
}

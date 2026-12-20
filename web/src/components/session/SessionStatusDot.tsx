import type { QuotaWait, SessionStatus } from "../../types";

const LIVE: SessionStatus[] = [
  "running",
  "cloning",
  "reviewing",
  "creating_pr",
];

const tone: Record<SessionStatus, string> = {
  pending: "bg-warn",
  cloning: "bg-info",
  running: "bg-accent",
  completed: "bg-ok",
  failed: "bg-danger",
  awaiting_instruction: "bg-accent",
  reviewing: "bg-info",
  creating_pr: "bg-info",
  pr_created: "bg-info",
  cancelling: "bg-warn",
  canceled: "bg-fg-4",
};

const label: Record<SessionStatus, string> = {
  pending: "Queued",
  cloning: "Cloning",
  running: "Running",
  completed: "Done",
  failed: "Failed",
  awaiting_instruction: "Awaiting input",
  reviewing: "Reviewing",
  creating_pr: "Creating PR",
  pr_created: "PR created",
  cancelling: "Canceling",
  canceled: "Canceled",
};

export function sessionStatusLabel(
  status: SessionStatus,
  waitingForQuota?: QuotaWait,
): string {
  if (status === "pending" && waitingForQuota) return "Waiting for quota";
  return label[status] ?? status;
}

export function SessionStatusDot({
  status,
  className = "",
}: {
  status: SessionStatus;
  className?: string;
}) {
  const animation =
    status === "running"
      ? "animate-ember"
      : LIVE.includes(status)
        ? "animate-soft-pulse"
        : "";
  return (
    <span
      className={`inline-block size-1.5 shrink-0 rounded-full ${tone[status] ?? "bg-fg-4"} ${animation} ${className}`}
    />
  );
}

export function SessionStatusText({
  status,
  waitingForQuota,
}: {
  status: SessionStatus;
  waitingForQuota?: QuotaWait;
}) {
  return (
    <span className="inline-flex items-center gap-1.5 font-mono text-[11px] text-fg-3">
      <SessionStatusDot status={status} />
      {sessionStatusLabel(status, waitingForQuota)}
    </span>
  );
}

import type {
  ChangesSummary,
  Iteration,
  Session,
  SessionStatus,
  StreamEvent,
  UsageInfo,
} from "../types";
import { extractToolFromRaw, getContent } from "./streamFormatters";

export interface Turn {
  number: number;
  prompt: string;
  startedAt?: string;
  endedAt?: string;
  status: SessionStatus;
  events: StreamEvent[];
  steps: number;
  finalText: string;
  liveText: string;
  activity: string;
  error?: string;
  changes?: ChangesSummary;
  usage?: UsageInfo;
}

function asRecord(data: unknown): Record<string, unknown> | null {
  return typeof data === "object" && data !== null
    ? (data as Record<string, unknown>)
    : null;
}

function iterationOf(event: StreamEvent): number | null {
  if (event.type !== "system") return null;
  if (event.event !== "user_instruction" && event.event !== "cli_started") {
    return null;
  }
  const n = Number(asRecord(event.data)?.iteration);
  return Number.isFinite(n) && n > 0 ? n : null;
}

function isStep(event: StreamEvent): boolean {
  if (event.type !== "stream") return false;
  const data = asRecord(event.data);
  if (data?.type === "tool_use") return true;
  if (data?.type === "tool_result") {
    const item = asRecord(asRecord(data.raw)?.item);
    return item?.type === "command_execution";
  }
  return false;
}

function basename(path: string): string {
  return path.split("/").pop() || path;
}

export function describeEvent(event: StreamEvent): string | null {
  const data = asRecord(event.data);
  if (event.type === "git") {
    if (event.event === "clone_started") return "Cloning repository";
    if (event.event === "clone_completed") return "Repository ready";
    return null;
  }
  if (event.type === "system") {
    if (event.event === "cli_started") return "Starting agent";
    if (event.event === "review_started") return "Reviewing changes";
    return null;
  }
  if (event.type !== "stream" || !data) return null;
  if (data.type === "thinking") return "Thinking";
  if (data.type === "text") return "Writing";
  if (data.type === "tool_result") {
    const item = asRecord(asRecord(data.raw)?.item);
    if (item?.type === "command_execution") return "Running a command";
    return null;
  }
  if (data.type !== "tool_use") return null;
  const { name = "", input } = extractToolFromRaw(
    asRecord(data.raw) ?? undefined,
  );
  const n = name.toLowerCase();
  const file =
    (input?.file_path as string | undefined) ??
    (input?.path as string | undefined);
  if (n === "todowrite") return "Updating the plan";
  if (n.includes("read"))
    return file ? `Reading ${basename(file)}` : "Reading files";
  if (n.includes("edit") || n.includes("write")) {
    return file ? `Editing ${basename(file)}` : "Editing files";
  }
  if (n.includes("bash") || n.includes("shell")) return "Running a command";
  if (n.includes("grep") || n.includes("glob") || n.includes("search")) {
    return "Searching the code";
  }
  if (n.startsWith("mcp__")) return `Using ${n.split("__")[1] ?? "a tool"}`;
  return name ? `Using ${name}` : "Working";
}

function lastText(events: StreamEvent[]): string {
  for (let i = events.length - 1; i >= 0; i--) {
    const e = events[i]!;
    const data = asRecord(e.data);
    if (e.type === "stream" && data?.type === "text") {
      const text = getContent(data);
      if (text.trim()) return text;
    }
  }
  return "";
}

function lastActivity(events: StreamEvent[]): string {
  for (let i = events.length - 1; i >= 0; i--) {
    const label = describeEvent(events[i]!);
    if (label) return label;
  }
  return "";
}

function errorOf(events: StreamEvent[]): string | undefined {
  for (let i = events.length - 1; i >= 0; i--) {
    const e = events[i]!;
    const data = asRecord(e.data);
    if (e.type === "system" && e.event === "task_failed") {
      return typeof data?.error === "string" ? data.error : "Session failed";
    }
    if (e.type === "system" && e.event === "task_timeout") {
      return "Session timed out";
    }
  }
  return undefined;
}

export function buildTurns(session: Session, events: StreamEvent[]): Turn[] {
  const buckets: StreamEvent[][] = [[]];
  const prompts = new Map<number, string>();
  let current = 0;

  for (const event of events) {
    const iteration = iterationOf(event);
    if (iteration !== null) {
      current = iteration - 1;
      if (event.event === "user_instruction") {
        const prompt = asRecord(event.data)?.prompt;
        if (typeof prompt === "string") prompts.set(iteration, prompt);
      }
    }
    while (buckets.length <= current) buckets.push([]);
    if (event.event !== "user_instruction") buckets[current]!.push(event);
  }

  const iterations: Iteration[] =
    session.iterations && session.iterations.length > 0
      ? session.iterations
      : [
          {
            number: 1,
            prompt: session.prompt,
            result: session.result,
            error: session.error,
            status: session.status,
            changes: session.changes_summary,
            usage: session.usage,
            started_at: session.started_at ?? session.created_at,
            ended_at: session.finished_at,
          },
        ];

  const count = Math.max(
    iterations.length,
    buckets.length,
    session.iteration || 1,
  );
  const turns: Turn[] = [];

  for (let i = 0; i < count; i++) {
    const it = iterations.find((x) => x.number === i + 1) ?? iterations[i];
    const isLast = i === count - 1;
    const bucket = buckets[i] ?? [];
    const status: SessionStatus = isLast
      ? session.status
      : (it?.status ?? "completed");
    const prompt =
      it?.prompt ??
      prompts.get(i + 1) ??
      (i === 0 ? session.prompt : (session.current_prompt ?? ""));
    const result =
      it?.result ?? (isLast && i === 0 ? session.result : undefined);
    const text = lastText(bucket);

    turns.push({
      number: i + 1,
      prompt,
      startedAt: it?.started_at ?? bucket[0]?.ts,
      endedAt: it?.ended_at,
      status,
      events: bucket,
      steps: bucket.filter(isStep).length,
      finalText: result || text,
      liveText: text,
      activity: lastActivity(bucket),
      error:
        it?.error ??
        (isLast && session.status === "failed" ? session.error : undefined) ??
        errorOf(bucket),
      changes: it?.changes,
      usage: it?.usage,
    });
  }

  return turns;
}

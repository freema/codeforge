import type { Session } from "../types";

export function sessionTitle(
  session: Pick<Session, "prompt" | "session_type">,
): string {
  const line = session.prompt
    .split("\n")
    .map((l) => l.trim())
    .find((l) => l.length > 0);
  if (line) return line.length > 80 ? `${line.slice(0, 80)}…` : line;
  switch (session.session_type) {
    case "review":
      return "Repository review";
    case "pr_review":
      return "PR review";
    case "knowledge":
      return "Knowledge update";
    default:
      return "Untitled session";
  }
}

export function repoPath(repoUrl: string): string {
  return repoUrl
    .replace(/^[a-z]+:\/\//, "")
    .replace(/^git@([^:]+):/, "$1/")
    .replace(/\.git$/, "")
    .replace(/\/$/, "");
}

export function repoName(repoUrl: string): string {
  return repoPath(repoUrl).split("/").pop() || repoUrl;
}

export function formatElapsed(seconds: number): string {
  if (seconds < 60) return `${Math.max(1, Math.round(seconds))}s`;
  const m = Math.floor(seconds / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  return `${h}h ${m % 60}m`;
}

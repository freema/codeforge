import { useMemo, useState } from "react";
import { useParams } from "react-router";
import {
  CalendarClock,
  CircleCheck,
  CircleStop,
  Copy,
  ExternalLink,
  FileDiff,
  GitPullRequest,
  Loader2,
  MessageSquare,
  RotateCcw,
  SearchCheck,
  Upload,
} from "lucide-react";
import { useSession } from "../hooks/useSession";
import { useSessionStream } from "../hooks/useSessionStream";
import {
  useCancelSession,
  useInstructSession,
  useCreatePR,
  usePushToPR,
  useReviewSession,
  usePostReviewComments,
  usePRStatus,
} from "../hooks/useSessionMutations";
import { usePageTitle } from "../hooks/usePageTitle";
import { useToast } from "../context/ToastContext";
import { SidebarToggle } from "../layouts/shell";
import {
  AssistantMessage,
  ChatMenu,
  ChatMenuItem,
  ChatMenuSection,
  ChatThread,
  Composer,
} from "../components/chat";
import { ReviewResultCard } from "../components/session/ReviewResultCard";
import { SessionTurn } from "../components/session/SessionTurn";
import { SessionStatusText } from "../components/session/SessionStatusDot";
import { buildTurns } from "../lib/turns";
import { formatCost, formatDuration } from "../lib/formatters";
import { repoPath, sessionTitle } from "../lib/sessionText";
import type { SessionStatus } from "../types";

const ACTIVE_STATUSES: SessionStatus[] = [
  "pending",
  "cloning",
  "running",
  "reviewing",
  "creating_pr",
  "cancelling",
];

const smallPrimary =
  "flex items-center gap-1.5 rounded-md bg-accent px-3 py-1.5 text-xs font-semibold text-white transition-colors hover:bg-accent-hover disabled:opacity-50";
const smallSecondary =
  "flex items-center gap-1.5 rounded-md border border-edge bg-surface px-3 py-1.5 text-xs font-medium text-fg-2 transition-colors hover:border-fg-4 hover:text-fg disabled:opacity-50";
const smallDanger =
  "flex items-center gap-1.5 rounded-md border border-danger/30 bg-surface px-3 py-1.5 text-xs font-medium text-danger transition-colors hover:bg-danger/10 disabled:opacity-50";

export default function SessionDetail() {
  const { id } = useParams<{ id: string }>();
  const { data: session, isLoading } = useSession(id, "iterations");
  const stream = useSessionStream(id);
  const cancelSession = useCancelSession();
  const instructSession = useInstructSession();
  const createPR = useCreatePR();
  const pushToPR = usePushToPR();
  const reviewSession = useReviewSession();
  const postReviewComments = usePostReviewComments();
  const { data: prStatus } = usePRStatus(id, !!session?.pr_url);
  const { toast } = useToast();

  const [instruction, setInstruction] = useState("");
  const [pushed, setPushed] = useState(false);
  const [openTurns, setOpenTurns] = useState<Record<number, boolean>>({});

  usePageTitle(session ? sessionTitle(session) : "Session");

  const turns = useMemo(
    () => (session ? buildTurns(session, stream.events) : []),
    [session, stream.events],
  );

  if (isLoading) {
    return (
      <div className="flex h-full items-center justify-center">
        <Loader2 className="size-6 animate-spin text-accent" />
      </div>
    );
  }

  if (!session || !id) {
    return (
      <div className="flex h-full flex-col">
        <div className="flex h-14 items-center px-2">
          <SidebarToggle />
        </div>
        <p className="py-20 text-center text-sm text-fg-4">
          Session not found.
        </p>
      </div>
    );
  }

  const isActive = ACTIVE_STATUSES.includes(session.status);
  const isPlan = session.session_type === "plan";
  const isPrReview = session.session_type === "pr_review";
  const isReview = session.session_type === "review";
  const canCancel =
    session.status === "pending" ||
    session.status === "running" ||
    session.status === "cloning" ||
    session.status === "reviewing";
  const canInstruct =
    session.status === "completed" ||
    session.status === "awaiting_instruction" ||
    session.status === "pr_created";
  const hasChanges =
    !!session.changes_summary &&
    (session.changes_summary.files_modified > 0 ||
      session.changes_summary.files_created > 0 ||
      session.changes_summary.files_deleted > 0);
  const canCreatePR =
    (session.status === "completed" || session.status === "pr_created") &&
    !isPlan &&
    hasChanges;
  const canReview =
    session.status === "completed" && !isPlan && !isPrReview && !isReview;
  const reviewPosted = !!session.review_posted_at;
  const autoPostMode = session.config?.output_mode === "post_comments";
  const canPostComments =
    isPrReview &&
    session.status === "completed" &&
    !!session.review_result &&
    !reviewPosted;
  const canShowChanges = canInstruct;
  const prOpen = !prStatus || prStatus.state === "open";
  const prDone =
    !!prStatus && (prStatus.state === "merged" || prStatus.state === "closed");
  const canPush = !!session.pr_url && hasChanges && !pushed && prOpen;
  const lastTurn = turns.length;

  const totalTokens = session.usage
    ? session.usage.input_tokens + session.usage.output_tokens
    : 0;

  function setTurnOpen(n: number, open: boolean) {
    setOpenTurns((prev) => ({ ...prev, [n]: open }));
  }

  async function run(action: () => Promise<unknown>, failure: string) {
    try {
      await action();
      return true;
    } catch (err) {
      toast("error", err instanceof Error ? err.message : failure);
      return false;
    }
  }

  async function handleInstruct() {
    const prompt = instruction.trim();
    if (!prompt || !id) return;
    const ok = await run(
      () => instructSession.mutateAsync({ id, prompt }),
      "Failed to send instruction",
    );
    if (ok) {
      setInstruction("");
      setPushed(false);
      stream.reconnect();
    }
  }

  async function handleCancel() {
    if (await run(() => cancelSession.mutateAsync(id!), "Failed to cancel")) {
      toast("info", "Session cancellation requested");
    }
  }

  async function handleCreatePR() {
    if (
      await run(() => createPR.mutateAsync({ id: id! }), "PR creation failed")
    ) {
      toast("success", "PR created");
    }
  }

  async function handlePushToPR() {
    if (await run(() => pushToPR.mutateAsync(id!), "Push failed")) {
      setPushed(true);
      toast("success", "Changes pushed to PR");
    }
  }

  async function handlePostComments() {
    toast("info", "Posting review comments...");
    if (
      await run(
        () => postReviewComments.mutateAsync(id!),
        "Failed to post comments",
      )
    ) {
      toast("success", "Review comments posted!");
    }
  }

  async function handleReview() {
    toast("info", "Starting code review...");
    stream.reconnect();
    if (
      await run(() => reviewSession.mutateAsync({ id: id! }), "Review failed")
    ) {
      toast("success", "Code review completed!");
    }
  }

  function showChanges() {
    setTurnOpen(lastTurn, true);
    requestAnimationFrame(() =>
      document
        .getElementById(`turn-${lastTurn}`)
        ?.scrollIntoView({ block: "start", behavior: "smooth" }),
    );
  }

  function copyId() {
    void navigator.clipboard
      ?.writeText(session!.id)
      .then(() => toast("success", "Session ID copied"));
  }

  const placeholder = canInstruct
    ? "Send a follow-up instruction"
    : isActive
      ? "Working… you can reply when this turn finishes"
      : "This session has ended. Run it again to continue.";

  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex min-h-14 items-center gap-2 border-b border-edge px-2 py-2 sm:px-4">
        <SidebarToggle />
        <div className="min-w-0 flex-1 px-1">
          <h1 className="truncate text-sm font-semibold text-fg">
            {sessionTitle(session)}
          </h1>
          <div className="flex min-w-0 items-center gap-x-3 gap-y-0.5 overflow-hidden whitespace-nowrap">
            <SessionStatusText
              status={session.status}
              waitingForQuota={session.waiting_for_quota}
            />
            <span
              className="truncate font-mono text-[11px] text-fg-4"
              title={session.repo_url}
            >
              {repoPath(session.repo_url)}
              {session.branch ? ` · ${session.branch}` : ""}
            </span>
            {session.session_type && session.session_type !== "code" && (
              <span className="hidden font-mono text-[10px] tracking-wider text-fg-4 uppercase sm:inline">
                {session.session_type}
              </span>
            )}
            {stream.error && (
              <button
                onClick={stream.reconnect}
                className="font-mono text-[11px] text-danger underline hover:text-danger/80"
              >
                Reconnect
              </button>
            )}
          </div>
        </div>

        <div className="flex shrink-0 items-center gap-1.5">
          {session.pr_url && (
            <a
              href={session.pr_url}
              target="_blank"
              rel="noreferrer"
              className={`${smallSecondary} hidden sm:flex`}
            >
              <GitPullRequest className="size-3.5" />
              PR{session.pr_number ? ` #${session.pr_number}` : ""}
              {prStatus && (
                <span
                  className={`font-mono text-[10px] uppercase ${
                    prStatus.state === "merged"
                      ? "text-info"
                      : prStatus.state === "closed"
                        ? "text-danger"
                        : "text-ok"
                  }`}
                >
                  {prStatus.state}
                </span>
              )}
            </a>
          )}
          {canCancel && (
            <button
              onClick={() => void handleCancel()}
              disabled={cancelSession.isPending}
              className={smallDanger}
            >
              <CircleStop className="size-3.5" />
              <span className="hidden sm:inline">
                {cancelSession.isPending ? "Canceling…" : "Cancel"}
              </span>
            </button>
          )}
          {canCreatePR && !session.pr_url && (
            <button
              onClick={() => void handleCreatePR()}
              disabled={createPR.isPending}
              className={smallPrimary}
            >
              {createPR.isPending ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <GitPullRequest className="size-3.5" />
              )}
              {createPR.isPending ? "Creating…" : "Create PR"}
            </button>
          )}
          {canPush && (
            <button
              onClick={() => void handlePushToPR()}
              disabled={pushToPR.isPending}
              className={smallPrimary}
            >
              {pushToPR.isPending ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <Upload className="size-3.5" />
              )}
              {pushToPR.isPending ? "Pushing…" : "Push to PR"}
            </button>
          )}
          {canPostComments && !autoPostMode && (
            <button
              onClick={() => void handlePostComments()}
              disabled={postReviewComments.isPending}
              className={smallPrimary}
            >
              {postReviewComments.isPending ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <MessageSquare className="size-3.5" />
              )}
              {postReviewComments.isPending ? "Posting…" : "Post comments"}
            </button>
          )}

          <ChatMenu label="Session actions">
            <ChatMenuSection>
              {canShowChanges && (
                <ChatMenuItem
                  icon={<FileDiff className="size-4" />}
                  onClick={showChanges}
                >
                  Show changes
                </ChatMenuItem>
              )}
              {canReview && (
                <ChatMenuItem
                  icon={
                    reviewSession.isPending ? (
                      <Loader2 className="size-4 animate-spin" />
                    ) : (
                      <SearchCheck className="size-4" />
                    )
                  }
                  onClick={() => void handleReview()}
                  disabled={reviewSession.isPending}
                >
                  {reviewSession.isPending ? "Reviewing…" : "Review changes"}
                </ChatMenuItem>
              )}
              {canPostComments && autoPostMode && (
                <ChatMenuItem
                  icon={<MessageSquare className="size-4" />}
                  onClick={() => void handlePostComments()}
                  disabled={postReviewComments.isPending}
                >
                  Re-post comments
                </ChatMenuItem>
              )}
              {session.pr_url && hasChanges && prDone && (
                <ChatMenuItem
                  icon={<GitPullRequest className="size-4" />}
                  onClick={() => void handleCreatePR()}
                  disabled={createPR.isPending}
                >
                  Create new PR
                </ChatMenuItem>
              )}
              {session.pr_url && (
                <ChatMenuItem
                  icon={<ExternalLink className="size-4" />}
                  href={session.pr_url}
                  external
                >
                  View PR
                </ChatMenuItem>
              )}
              {!isActive && (
                <ChatMenuItem
                  icon={<RotateCcw className="size-4" />}
                  href={`/sessions/new/advanced?from=${session.id}`}
                >
                  Run again
                </ChatMenuItem>
              )}
              {!isActive && (
                <ChatMenuItem
                  icon={<CalendarClock className="size-4" />}
                  href={`/schedules?from=${session.id}`}
                >
                  Schedule
                </ChatMenuItem>
              )}
              <ChatMenuItem icon={<Copy className="size-4" />} onClick={copyId}>
                Copy session ID
              </ChatMenuItem>
            </ChatMenuSection>
            <ChatMenuSection>
              <dl className="grid grid-cols-2 gap-x-3 gap-y-1 px-3 py-1.5 font-mono text-[11px]">
                <dt className="text-fg-4">tokens</dt>
                <dd className="text-right text-fg-2">
                  {totalTokens > 0 ? totalTokens.toLocaleString() : "—"}
                </dd>
                <dt className="text-fg-4">cost</dt>
                <dd className="text-right text-fg-2">
                  {session.usage?.cost_usd
                    ? formatCost(session.usage.cost_usd)
                    : "—"}
                </dd>
                <dt className="text-fg-4">duration</dt>
                <dd className="text-right text-fg-2">
                  {session.usage
                    ? formatDuration(session.usage.duration_seconds)
                    : "—"}
                </dd>
                <dt className="text-fg-4">turns</dt>
                <dd className="text-right text-fg-2">{session.iteration}</dd>
                <dt className="text-fg-4">id</dt>
                <dd className="text-right text-fg-2">
                  {session.id.slice(0, 8)}
                </dd>
              </dl>
            </ChatMenuSection>
          </ChatMenu>
        </div>
      </header>

      <ChatThread followKey={`${stream.events.length}:${session.status}`}>
        {turns.map((turn) => (
          <SessionTurn
            key={turn.number}
            turn={turn}
            sessionId={id}
            isLast={turn.number === lastTurn}
            showChanges={canShowChanges}
            open={openTurns[turn.number] ?? false}
            onOpenChange={(open) => setTurnOpen(turn.number, open)}
            waitingForQuota={session.waiting_for_quota}
          />
        ))}
        {!isActive && session.review_result && (
          <AssistantMessage>
            <ReviewResultCard review={session.review_result} />
          </AssistantMessage>
        )}
        {isPrReview && !!session.review_result && reviewPosted && (
          <p className="flex items-center gap-1.5 text-xs text-fg-4">
            <CircleCheck className="size-3.5 text-ok" />
            Comments posted to PR
          </p>
        )}
      </ChatThread>

      <div className="px-4 pb-4">
        <div className="mx-auto w-full max-w-3xl">
          <Composer
            value={instruction}
            onChange={setInstruction}
            onSubmit={() => void handleInstruct()}
            placeholder={placeholder}
            disabled={!canInstruct}
            pending={instructSession.isPending}
          />
          <p className="mt-1.5 text-center text-[11px] text-fg-4">
            {canInstruct
              ? "Enter to send · Shift+Enter for a new line"
              : isActive
                ? "The agent is working in the session workspace."
                : " "}
          </p>
        </div>
      </div>
    </div>
  );
}

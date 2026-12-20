import { useEffect, useMemo, useState } from "react";
import { Link, Navigate, useNavigate, useSearchParams } from "react-router";
import {
  BookOpen,
  Check,
  ChevronDown,
  Code,
  Cpu,
  Folder,
  GitPullRequest,
  MapIcon,
  Plus,
  SearchCode,
  SlidersHorizontal,
  type LucideIcon,
} from "lucide-react";
import { useCreateSession } from "../hooks/useSessionMutations";
import { useKeys } from "../hooks/useKeys";
import { useRepositories } from "../hooks/useRepositories";
import { useCLIs } from "../hooks/useCLIs";
import { useSessionTypes } from "../hooks/useSessionTypes";
import { useSessions } from "../hooks/useSessions";
import { usePageTitle } from "../hooks/usePageTitle";
import { SidebarToggle } from "../layouts/shell";
import RepoSelector from "../components/RepoSelector";
import { Chip, Composer, Popover } from "../components/chat";
import { SessionCard } from "../components/session/SessionCard";
import { repoName } from "../lib/sessionText";
import type { CreateSessionRequest, Repository, SessionConfig } from "../types";

const TYPES: Record<
  string,
  {
    icon: LucideIcon;
    label: string;
    placeholder: string;
    promptOptional?: boolean;
  }
> = {
  code: {
    icon: Code,
    label: "Code",
    placeholder: "Describe the change you want",
  },
  plan: {
    icon: MapIcon,
    label: "Plan",
    placeholder: "What should be planned?",
  },
  review: {
    icon: SearchCode,
    label: "Repo review",
    placeholder: "Optional focus for the review",
    promptOptional: true,
  },
  knowledge: {
    icon: BookOpen,
    label: "Knowledge",
    placeholder: "Optional focus for the knowledge docs",
    promptOptional: true,
  },
};

const menuItem =
  "flex w-full items-center gap-2.5 rounded-md px-2.5 py-2 text-left text-sm transition-colors hover:bg-surface-alt";

export default function NewChat() {
  usePageTitle("New session");
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const createSession = useCreateSession();

  const { data: allKeys } = useKeys();
  const keys = useMemo(
    () =>
      allKeys?.filter(
        (k) => k.provider === "github" || k.provider === "gitlab",
      ) ?? [],
    [allKeys],
  );
  const { data: clis } = useCLIs();
  const { data: sessionTypes } = useSessionTypes();
  const { data: sessions = [] } = useSessions();

  const [providerKey, setProviderKey] = useState("");
  const [repo, setRepo] = useState<Repository | null>(null);
  const [repoUrl, setRepoUrl] = useState(params.get("repo") ?? "");
  const [urlDraft, setUrlDraft] = useState("");
  const [type, setType] = useState("code");
  const [cli, setCli] = useState("");
  const [model, setModel] = useState("");
  const [prompt, setPrompt] = useState("");
  const [error, setError] = useState("");

  const activeKey = providerKey || keys[0]?.name || "";
  const { data: repos, isLoading: reposLoading } = useRepositories(
    activeKey || undefined,
  );

  const availableClis = useMemo(
    () => clis?.filter((c) => c.available) ?? [],
    [clis],
  );
  const defaultCli =
    availableClis.find((c) => c.is_default)?.name ??
    availableClis[0]?.name ??
    "";
  const activeCli = cli || defaultCli;
  const models = availableClis.find((c) => c.name === activeCli)?.models ?? [];

  const typeNames = useMemo(() => {
    const names = sessionTypes?.map((t) => t.name) ?? Object.keys(TYPES);
    return names.filter((n) => n in TYPES);
  }, [sessionTypes]);

  useEffect(() => {
    if (!repo && repoUrl && repos) {
      const match = repos.find((r) => r.clone_url === repoUrl);
      if (match) setRepo(match);
    }
  }, [repos, repoUrl, repo]);

  const recent = useMemo(() => {
    const list = repoUrl
      ? sessions.filter((s) => s.repo_url === repoUrl)
      : sessions;
    return [...list]
      .sort(
        (a, b) =>
          new Date(b.created_at).getTime() - new Date(a.created_at).getTime(),
      )
      .slice(0, 3);
  }, [sessions, repoUrl]);

  if (params.get("from")) {
    return (
      <Navigate to={`/sessions/new/advanced?${params.toString()}`} replace />
    );
  }

  const typeCfg = TYPES[type] ?? TYPES.code!;
  const TypeIcon = typeCfg.icon;
  const repoLabel = repo?.full_name ?? (repoUrl ? repoName(repoUrl) : "");

  async function submit() {
    setError("");
    if (!repoUrl) {
      setError("Choose a repository first.");
      return;
    }
    const config: SessionConfig = {};
    if (activeCli) config.cli = activeCli;
    if (model) config.ai_model = model;
    if (repo?.default_branch) {
      config.source_branch = repo.default_branch;
      if (type === "code") config.target_branch = repo.default_branch;
    }
    const req: CreateSessionRequest = {
      repo_url: repoUrl,
      prompt: prompt.trim(),
      session_type: type,
      ...(activeKey ? { provider_key: activeKey } : {}),
      ...(Object.keys(config).length > 0 ? { config } : {}),
    };
    try {
      const created = await createSession.mutateAsync(req);
      void navigate(`/sessions/${created.id}`);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create session");
    }
  }

  const footer = (
    <>
      <Popover
        label="Choose repository"
        width="w-[26rem]"
        trigger={() => (
          <Chip
            icon={<Folder className="size-3.5" />}
            active={!repoUrl}
            mono={!!repoUrl}
          >
            {repoLabel || "Choose repository"}
          </Chip>
        )}
      >
        {(close) => (
          <div className="space-y-3 p-1">
            {keys.length > 1 && (
              <div className="flex flex-wrap gap-1">
                {keys.map((k) => (
                  <button
                    key={k.name}
                    type="button"
                    onClick={() => {
                      setProviderKey(k.name);
                      setRepo(null);
                    }}
                    className={`rounded-full border px-2.5 py-1 font-mono text-[11px] transition-colors ${
                      k.name === activeKey
                        ? "border-accent-muted bg-accent-soft text-accent"
                        : "border-edge text-fg-3 hover:text-fg"
                    }`}
                  >
                    {k.name}
                  </button>
                ))}
              </div>
            )}
            {activeKey ? (
              <RepoSelector
                repos={repos ?? []}
                selected={null}
                loading={reposLoading}
                onSelect={(r) => {
                  setRepo(r);
                  setRepoUrl(r.clone_url);
                  close();
                }}
              />
            ) : (
              <p className="px-1 text-xs text-fg-3">
                Add a GitHub or GitLab key in{" "}
                <Link to="/settings" className="text-accent hover:underline">
                  Settings
                </Link>{" "}
                to pick from your repositories, or paste a clone URL.
              </p>
            )}
            <form
              onSubmit={(e) => {
                e.preventDefault();
                if (!urlDraft.trim()) return;
                setRepo(null);
                setRepoUrl(urlDraft.trim());
                setUrlDraft("");
                close();
              }}
              className="flex gap-2"
            >
              <input
                value={urlDraft}
                onChange={(e) => setUrlDraft(e.target.value)}
                placeholder="or paste a clone URL"
                className="min-w-0 flex-1 rounded-md border border-edge bg-input px-3 py-1.5 font-mono text-xs text-fg placeholder-fg-4 focus:border-accent focus:outline-none"
              />
              <button
                type="submit"
                className="rounded-md border border-edge px-3 py-1.5 text-xs font-medium text-fg-2 hover:border-fg-4 hover:text-fg"
              >
                Use
              </button>
            </form>
          </div>
        )}
      </Popover>

      <Popover
        label="Session type"
        width="w-60"
        trigger={() => (
          <Chip icon={<TypeIcon className="size-3.5" />}>{typeCfg.label}</Chip>
        )}
      >
        {(close) => (
          <div>
            {typeNames.map((name) => {
              const cfg = TYPES[name]!;
              const Icon = cfg.icon;
              return (
                <button
                  key={name}
                  type="button"
                  onClick={() => {
                    setType(name);
                    close();
                  }}
                  className={`${menuItem} ${name === type ? "text-fg" : "text-fg-2"}`}
                >
                  <Icon className="size-4" />
                  {cfg.label}
                  {name === type && (
                    <Check className="ml-auto size-4 text-accent" />
                  )}
                </button>
              );
            })}
            <Link
              to="/sessions/new/advanced"
              className={`${menuItem} text-fg-2`}
            >
              <GitPullRequest className="size-4" />
              MR / PR review…
            </Link>
          </div>
        )}
      </Popover>

      {availableClis.length > 0 && (
        <Popover
          label="Agent and model"
          width="w-64"
          trigger={() => (
            <Chip icon={<Cpu className="size-3.5" />} mono>
              {activeCli}
              {model ? ` · ${model}` : ""}
            </Chip>
          )}
        >
          {(close) => (
            <div>
              <p className="eyebrow px-2.5 pt-1 pb-1.5">Agent</p>
              {availableClis.map((c) => (
                <button
                  key={c.name}
                  type="button"
                  onClick={() => {
                    setCli(c.name);
                    setModel("");
                  }}
                  className={`${menuItem} font-mono text-xs ${
                    c.name === activeCli ? "text-fg" : "text-fg-2"
                  }`}
                >
                  {c.name}
                  {c.name === activeCli && (
                    <Check className="ml-auto size-4 text-accent" />
                  )}
                </button>
              ))}
              {models.length > 0 && (
                <>
                  <p className="eyebrow px-2.5 pt-3 pb-1.5">Model</p>
                  {["", ...models].map((m) => (
                    <button
                      key={m || "auto"}
                      type="button"
                      onClick={() => {
                        setModel(m);
                        close();
                      }}
                      className={`${menuItem} font-mono text-xs ${
                        m === model ? "text-fg" : "text-fg-2"
                      }`}
                    >
                      {m || "auto"}
                      {m === model && (
                        <Check className="ml-auto size-4 text-accent" />
                      )}
                    </button>
                  ))}
                </>
              )}
            </div>
          )}
        </Popover>
      )}
    </>
  );

  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 px-2 sm:px-4">
        <SidebarToggle />
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex min-h-full w-full max-w-3xl flex-col justify-center px-4 pb-16">
          <h1 className="mb-6 text-center font-expanded text-2xl font-extrabold tracking-tight text-fg sm:text-3xl">
            What should we work on?
          </h1>
          <Composer
            value={prompt}
            onChange={setPrompt}
            onSubmit={() => void submit()}
            placeholder={typeCfg.placeholder}
            pending={createSession.isPending}
            canSubmit={!!repoUrl}
            allowEmpty={!!typeCfg.promptOptional}
            autoFocus
            minRows={2}
            leading={
              <Popover
                label="More options"
                width="w-60"
                trigger={() => (
                  <span className="flex size-8 items-center justify-center rounded-full text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg">
                    <Plus className="size-4.5" />
                  </span>
                )}
              >
                {() => (
                  <Link
                    to="/sessions/new/advanced"
                    className={`${menuItem} text-fg-2`}
                  >
                    <SlidersHorizontal className="size-4" />
                    All options
                  </Link>
                )}
              </Popover>
            }
            footer={footer}
          />
          <div className="mt-2 flex min-h-5 items-center justify-between gap-3 px-3 text-[11px] text-fg-4">
            <span className={error ? "text-danger" : ""}>
              {error ||
                (repoUrl
                  ? "Enter to start · Shift+Enter for a new line"
                  : "Choose a repository to start")}
            </span>
            <Link
              to="/sessions/new/advanced"
              className="inline-flex items-center gap-1 transition-colors hover:text-fg"
            >
              All options
              <ChevronDown className="size-3 -rotate-90" />
            </Link>
          </div>

          {recent.length > 0 && (
            <div className="mt-10">
              <p className="eyebrow mb-2 px-1">
                {repoUrl ? `Recent in ${repoName(repoUrl)}` : "Recent"}
              </p>
              <div className="flex flex-col gap-2">
                {recent.map((s) => (
                  <SessionCard key={s.id} session={s} />
                ))}
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

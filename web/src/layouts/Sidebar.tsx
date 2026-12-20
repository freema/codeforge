import { useMemo, useState } from "react";
import {
  Link,
  NavLink,
  useLocation,
  useMatch,
  useNavigate,
} from "react-router";
import {
  Anvil,
  Building2,
  CalendarClock,
  ChevronRight,
  Folder,
  FolderOpen,
  Gauge,
  Grid2x2,
  Layers,
  LayoutDashboard,
  LogOut,
  Moon,
  PanelLeft,
  Plus,
  Search,
  Settings,
  ShieldCheck,
  SquarePen,
  SquareTerminal,
  Sun,
  X,
  type LucideIcon,
} from "lucide-react";
import { useAuth } from "../context/AuthContext";
import { useTheme } from "../context/ThemeContext";
import { useHealth } from "../hooks/useHealth";
import { useSessions } from "../hooks/useSessions";
import { SessionCard } from "../components/session/SessionCard";
import { repoName, repoPath } from "../lib/sessionText";
import type { SessionSummary } from "../types";

interface NavItem {
  to: string;
  label: string;
  icon: LucideIcon;
  end?: boolean;
}

const operatorPrimary: NavItem[] = [
  { to: "/", label: "Dashboard", icon: LayoutDashboard, end: true },
  { to: "/sessions", label: "All sessions", icon: SquareTerminal, end: true },
  { to: "/blueprints", label: "Blueprints", icon: Layers },
  { to: "/schedules", label: "Schedules", icon: CalendarClock },
];

const operatorMore: NavItem[] = [
  { to: "/settings", label: "Settings", icon: Settings },
  { to: "/admin", label: "Admin", icon: ShieldCheck },
];

const tenantPrimary: NavItem[] = [
  { to: "/", label: "Dashboard", icon: LayoutDashboard, end: true },
  { to: "/sessions", label: "All sessions", icon: SquareTerminal, end: true },
  { to: "/usage", label: "Usage", icon: Gauge },
];

const PROJECTS_SHOWN = 5;
const RECENT_SHOWN = 20;

interface Project {
  repoUrl: string;
  name: string;
  path: string;
  sessions: SessionSummary[];
}

function byNewest(a: SessionSummary, b: SessionSummary) {
  return new Date(b.created_at).getTime() - new Date(a.created_at).getTime();
}

function navClass(isActive: boolean) {
  return `flex items-center gap-3 rounded-md px-3 py-2 text-sm transition-colors ${
    isActive
      ? "bg-surface-alt font-semibold text-fg"
      : "font-medium text-fg-2 hover:bg-surface-alt hover:text-fg"
  }`;
}

function GroupLabel({ children }: { children: string }) {
  return <p className="eyebrow px-3 pt-5 pb-1.5">{children}</p>;
}

export default function Sidebar({
  onCollapse,
  onNavigate,
}: {
  onCollapse: () => void;
  onNavigate: () => void;
}) {
  const { logout, role, tenantName, tier } = useAuth();
  const { theme, toggle } = useTheme();
  const { data: health } = useHealth();
  const { data: sessions = [] } = useSessions();
  const location = useLocation();
  const navigate = useNavigate();
  const sessionMatch = useMatch("/sessions/:id");
  const activeId = sessionMatch?.params.id;

  const [query, setQuery] = useState("");
  const [searching, setSearching] = useState(false);
  const [showAllProjects, setShowAllProjects] = useState(false);
  const [openProject, setOpenProject] = useState<string | null>(null);
  const [moreOpen, setMoreOpen] = useState(false);

  const primary = role === "tenant" ? tenantPrimary : operatorPrimary;
  const more = role === "tenant" ? [] : operatorMore;
  const moreActive = more.some((m) => location.pathname.startsWith(m.to));

  const q = query.trim().toLowerCase();
  const sorted = useMemo(() => [...sessions].sort(byNewest), [sessions]);
  const matching = useMemo(
    () =>
      q
        ? sorted.filter(
            (s) =>
              s.prompt.toLowerCase().includes(q) ||
              repoPath(s.repo_url).toLowerCase().includes(q),
          )
        : sorted,
    [sorted, q],
  );

  const projects = useMemo(() => {
    const map = new Map<string, Project>();
    for (const s of matching) {
      const p = map.get(s.repo_url);
      if (p) p.sessions.push(s);
      else
        map.set(s.repo_url, {
          repoUrl: s.repo_url,
          name: repoName(s.repo_url),
          path: repoPath(s.repo_url),
          sessions: [s],
        });
    }
    return [...map.values()];
  }, [matching]);

  const shownProjects = showAllProjects
    ? projects
    : projects.slice(0, PROJECTS_SHOWN);
  const recent = matching.slice(0, RECENT_SHOWN);

  function closeSearch() {
    setSearching(false);
    setQuery("");
  }

  return (
    <div className="flex h-full flex-col">
      <div className="flex items-center gap-1 px-3 pt-3 pb-2">
        <Link
          to="/"
          onClick={onNavigate}
          className="flex min-w-0 flex-1 items-center gap-2.5 rounded-md px-1 py-1"
        >
          <span className="flex size-8 shrink-0 items-center justify-center rounded-md border border-accent-muted bg-accent-soft">
            <Anvil className="size-4.5 text-accent" strokeWidth={1.75} />
          </span>
          <span className="flex min-w-0 flex-col">
            <span className="font-expanded text-sm leading-tight font-extrabold tracking-tight text-fg">
              CodeForge
            </span>
            {health?.version && (
              <span className="truncate font-mono text-[10px] text-fg-4">
                {health.version}
              </span>
            )}
          </span>
        </Link>
        <button
          type="button"
          onClick={() => (searching ? closeSearch() : setSearching(true))}
          aria-label="Search sessions"
          title="Search sessions"
          className="rounded-md p-2 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg"
        >
          <Search className="size-4.5" />
        </button>
        <button
          type="button"
          onClick={onCollapse}
          aria-label="Close sidebar"
          title="Close sidebar"
          className="rounded-md p-2 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg"
        >
          <PanelLeft className="size-4.5" />
        </button>
      </div>

      {searching && (
        <div className="relative px-3 pb-2">
          <input
            autoFocus
            name="session-search"
            aria-label="Search sessions"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => e.key === "Escape" && closeSearch()}
            placeholder="Search sessions…"
            className="w-full rounded-md border border-edge bg-input py-1.5 pr-8 pl-3 text-sm text-fg placeholder-fg-4 focus:border-accent focus:outline-none"
          />
          <button
            type="button"
            onClick={closeSearch}
            aria-label="Clear search"
            className="absolute top-1/2 right-4 -translate-y-1/2 rounded p-0.5 text-fg-4 hover:text-fg"
          >
            <X className="size-3.5" />
          </button>
        </div>
      )}

      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-3">
        <nav className="flex flex-col gap-0.5">
          <NavLink
            to="/sessions/new"
            end
            onClick={onNavigate}
            className={({ isActive }) => navClass(isActive)}
          >
            <SquarePen className="size-4.5" />
            New session
          </NavLink>
          {primary.map(({ to, label, icon: Icon, end }) => (
            <NavLink
              key={to}
              to={to}
              end={end}
              onClick={onNavigate}
              className={({ isActive }) => navClass(isActive)}
            >
              <Icon className="size-4.5" />
              {label}
            </NavLink>
          ))}
          {more.length > 0 && (
            <>
              <button
                type="button"
                onClick={() => setMoreOpen((v) => !v)}
                aria-expanded={moreOpen || moreActive}
                className={navClass(false)}
              >
                <Grid2x2 className="size-4.5" />
                More
                <ChevronRight
                  className={`ml-auto size-3.5 text-fg-4 transition-transform ${
                    moreOpen || moreActive ? "rotate-90" : ""
                  }`}
                />
              </button>
              {(moreOpen || moreActive) &&
                more.map(({ to, label, icon: Icon }) => (
                  <NavLink
                    key={to}
                    to={to}
                    onClick={onNavigate}
                    className={({ isActive }) => `${navClass(isActive)} pl-6`}
                  >
                    <Icon className="size-4" />
                    {label}
                  </NavLink>
                ))}
            </>
          )}
        </nav>

        {projects.length > 0 && (
          <>
            <GroupLabel>Projects</GroupLabel>
            <div className="flex flex-col gap-0.5">
              {shownProjects.map((p) => {
                const open = openProject === p.repoUrl;
                const Icon = open ? FolderOpen : Folder;
                return (
                  <div key={p.repoUrl}>
                    <div className="group flex items-center rounded-md transition-colors hover:bg-surface-alt">
                      <button
                        type="button"
                        onClick={() => setOpenProject(open ? null : p.repoUrl)}
                        aria-expanded={open}
                        title={p.path}
                        className="flex min-w-0 flex-1 items-center gap-3 px-3 py-2 text-left text-sm font-medium text-fg-2 group-hover:text-fg"
                      >
                        <Icon className="size-4.5 shrink-0" />
                        <span className="truncate">{p.name}</span>
                        <span className="ml-auto font-mono text-[10px] text-fg-4">
                          {p.sessions.length}
                        </span>
                      </button>
                      <Link
                        to={`/sessions/new?repo=${encodeURIComponent(p.repoUrl)}`}
                        onClick={onNavigate}
                        aria-label={`New session in ${p.name}`}
                        title={`New session in ${p.name}`}
                        className="mr-1 rounded-md p-1.5 text-fg-4 opacity-0 transition-opacity group-hover:opacity-100 hover:text-fg focus:opacity-100"
                      >
                        <Plus className="size-3.5" />
                      </Link>
                    </div>
                    {open && (
                      <div className="mt-0.5 mb-1 ml-5 flex flex-col gap-0.5 border-l border-edge pl-1">
                        {p.sessions.slice(0, 8).map((s) => (
                          <SessionCard
                            key={s.id}
                            session={s}
                            variant="row"
                            active={s.id === activeId}
                            onNavigate={onNavigate}
                          />
                        ))}
                      </div>
                    )}
                  </div>
                );
              })}
              {projects.length > PROJECTS_SHOWN && (
                <button
                  type="button"
                  onClick={() => setShowAllProjects((v) => !v)}
                  className="px-3 py-1.5 text-left text-sm text-fg-3 transition-colors hover:text-fg"
                >
                  {showAllProjects ? "Show less" : "Show more"}
                </button>
              )}
            </div>
          </>
        )}

        <GroupLabel>Recent</GroupLabel>
        {recent.length === 0 ? (
          <p className="px-3 py-1.5 text-sm text-fg-4">
            {q ? "No matching sessions." : "No sessions yet."}
          </p>
        ) : (
          <div className="flex flex-col gap-0.5">
            {recent.map((s) => (
              <SessionCard
                key={s.id}
                session={s}
                variant="row"
                active={s.id === activeId}
                onNavigate={onNavigate}
              />
            ))}
            {matching.length > RECENT_SHOWN && (
              <Link
                to="/sessions"
                onClick={onNavigate}
                className="px-3 py-1.5 text-sm text-fg-3 transition-colors hover:text-fg"
              >
                All sessions
              </Link>
            )}
          </div>
        )}
      </div>

      <div className="flex items-center gap-2 border-t border-edge px-3 py-3">
        <span className="flex size-8 shrink-0 items-center justify-center rounded-full border border-edge bg-surface-alt">
          {role === "tenant" ? (
            <Building2 className="size-4 text-fg-3" />
          ) : (
            <ShieldCheck className="size-4 text-fg-3" />
          )}
        </span>
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="truncate text-sm font-medium text-fg">
            {role === "tenant" ? (tenantName ?? "Tenant") : "Operator"}
          </span>
          {role === "tenant" && tier && (
            <span className="font-mono text-[10px] tracking-wider text-fg-4 uppercase">
              {tier}
            </span>
          )}
        </span>
        <button
          type="button"
          onClick={toggle}
          aria-label={`Switch to ${theme === "dark" ? "light" : "dark"} mode`}
          title={`Switch to ${theme === "dark" ? "light" : "dark"} mode`}
          className="rounded-md p-2 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg"
        >
          {theme === "dark" ? (
            <Sun className="size-4" />
          ) : (
            <Moon className="size-4" />
          )}
        </button>
        <button
          type="button"
          onClick={() => {
            logout();
            void navigate("/login");
          }}
          aria-label="Log out"
          title="Log out"
          className="rounded-md p-2 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg"
        >
          <LogOut className="size-4" />
        </button>
      </div>
    </div>
  );
}

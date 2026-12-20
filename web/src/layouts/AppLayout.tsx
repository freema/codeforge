import { useCallback, useEffect, useState } from "react";
import { Outlet, useLocation, matchPath } from "react-router";
import Sidebar from "./Sidebar";
import { ShellContext, SidebarToggle } from "./shell";

const COLLAPSED_KEY = "codeforge_sidebar_collapsed";
const FULL_BLEED = ["/sessions/new", "/sessions/:id"];

function isDesktop() {
  return window.matchMedia("(min-width: 1024px)").matches;
}

export default function AppLayout() {
  const location = useLocation();
  const [mobileOpen, setMobileOpen] = useState(false);
  const [collapsed, setCollapsed] = useState(() => {
    try {
      return localStorage.getItem(COLLAPSED_KEY) === "1";
    } catch {
      return false;
    }
  });

  useEffect(() => {
    try {
      localStorage.setItem(COLLAPSED_KEY, collapsed ? "1" : "0");
    } catch {
      return;
    }
  }, [collapsed]);

  const openSidebar = useCallback(() => {
    if (isDesktop()) setCollapsed(false);
    else setMobileOpen(true);
  }, []);

  const closeSidebar = useCallback(() => {
    if (isDesktop()) setCollapsed(true);
    else setMobileOpen(false);
  }, []);

  const fullBleed = FULL_BLEED.some((p) =>
    matchPath({ path: p, end: true }, location.pathname),
  );

  return (
    <ShellContext.Provider value={{ collapsed, openSidebar }}>
      <div className="relative flex h-screen w-full overflow-hidden bg-page">
        {mobileOpen && (
          <div
            className="fixed inset-0 z-30 bg-page/70 backdrop-blur-sm lg:hidden"
            onClick={() => setMobileOpen(false)}
          />
        )}

        <aside
          className={`fixed inset-y-0 left-0 z-40 w-72 border-r border-edge bg-surface transition-transform lg:static lg:z-auto lg:w-64 lg:shrink-0 lg:translate-x-0 ${
            mobileOpen ? "translate-x-0" : "-translate-x-full"
          } ${collapsed ? "lg:hidden" : ""}`}
        >
          <Sidebar
            onCollapse={closeSidebar}
            onNavigate={() => setMobileOpen(false)}
          />
        </aside>

        <main className="relative flex h-full min-w-0 flex-1 flex-col">
          {fullBleed ? (
            <Outlet />
          ) : (
            <div className="flex-1 overflow-y-auto">
              <header
                className={`sticky top-0 z-20 flex h-12 items-center gap-2 border-b border-edge bg-surface-glass px-2 backdrop-blur-md ${
                  collapsed ? "" : "lg:hidden"
                }`}
              >
                <SidebarToggle />
                <span className="font-expanded text-sm font-extrabold text-fg">
                  CodeForge
                </span>
              </header>
              <div className="p-6 lg:p-10">
                <Outlet />
              </div>
            </div>
          )}
        </main>
      </div>
    </ShellContext.Provider>
  );
}

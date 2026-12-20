import { createContext, useContext } from "react";
import { PanelLeft } from "lucide-react";

interface ShellValue {
  collapsed: boolean;
  openSidebar: () => void;
}

export const ShellContext = createContext<ShellValue>({
  collapsed: false,
  openSidebar: () => {},
});

export function SidebarToggle() {
  const { collapsed, openSidebar } = useContext(ShellContext);
  return (
    <button
      type="button"
      onClick={openSidebar}
      aria-label="Open sidebar"
      title="Open sidebar"
      className={`shrink-0 rounded-md p-2 text-fg-3 transition-colors hover:bg-surface-alt hover:text-fg ${
        collapsed ? "" : "lg:hidden"
      }`}
    >
      <PanelLeft className="size-5" />
    </button>
  );
}

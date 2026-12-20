import { Routes, Route, Navigate } from "react-router";
import ProtectedRoute from "./components/ProtectedRoute";
import AppLayout from "./layouts/AppLayout";
import Login from "./pages/Login";
import Dashboard from "./pages/Dashboard";
import SessionList from "./pages/SessionList";
import NewSession from "./pages/NewSession";
import NewChat from "./pages/NewChat";
import SessionDetail from "./pages/SessionDetail";
import Blueprints from "./pages/Blueprints";
import BlueprintCreate from "./pages/BlueprintCreate";
import Schedules from "./pages/Schedules";
import Settings from "./pages/Settings";
import Admin from "./pages/Admin";
import Usage from "./pages/Usage";

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<Login />} />

      <Route element={<ProtectedRoute />}>
        <Route element={<AppLayout />}>
          <Route path="/" element={<Dashboard />} />
          <Route path="/sessions" element={<SessionList />} />
          <Route path="/sessions/new" element={<NewChat />} />
          <Route path="/sessions/new/advanced" element={<NewSession />} />
          <Route path="/sessions/:id" element={<SessionDetail />} />
          <Route path="/blueprints" element={<Blueprints />} />
          <Route path="/blueprints/new" element={<BlueprintCreate />} />
          {/* Legacy workflow URLs → blueprints (runs redirect stays first
              so it keeps winning for /workflows/runs/*) */}
          <Route
            path="/workflows/runs/*"
            element={<Navigate to="/sessions" replace />}
          />
          <Route
            path="/workflows"
            element={<Navigate to="/blueprints" replace />}
          />
          <Route
            path="/workflows/new"
            element={<Navigate to="/blueprints/new" replace />}
          />
          <Route
            path="/workflows/*"
            element={<Navigate to="/blueprints" replace />}
          />
          <Route path="/schedules" element={<Schedules />} />
          <Route path="/settings" element={<Settings />} />
          <Route path="/admin" element={<Admin />} />
          <Route path="/usage" element={<Usage />} />
        </Route>
      </Route>
    </Routes>
  );
}

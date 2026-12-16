import { BrowserRouter, Navigate, Route, Routes, useLocation } from "react-router";
import { Renamed } from "./layout/Renamed";
import { AuthProvider, useAuth } from "./auth/AuthContext";
import { StartingBanner } from "./layout/StartingBanner";
import { AuthCallback, SignIn } from "./auth/SignIn";
import { AppShell } from "./layout/AppShell";
import { ToastProvider } from "./ui/Toast";
import { Loading } from "./ui/States";
import { HomePage } from "./pages/HomePage";
import { ConversationPage } from "./pages/conversation/ConversationPage";
import { ApprovalsPage } from "./pages/ApprovalsPage";
import { AppsPage } from "./pages/AppsPage";
import { AppDetailPage } from "./pages/AppDetailPage";
import { SchedulesPage } from "./pages/SchedulesPage";
import { AuditPage } from "./pages/AuditPage";
import { UsagePage } from "./pages/UsagePage";
import { SettingsPage } from "./pages/SettingsPage";
import { AccessPage } from "./pages/AccessPage";
import { NotFoundPage } from "./pages/NotFoundPage";
import { CrewsPage } from "./pages/crews/CrewsPage";
import { CrewDetailPage } from "./pages/crews/CrewDetailPage";
import { CrewSecretsPage } from "./pages/crews/CrewSecretsPage";
import { FactorySetupPage } from "./pages/crews/FactorySetupPage";
import { WorkflowsPage } from "./pages/workflows/WorkflowsPage";
import { WorkflowEditorPage } from "./pages/workflows/WorkflowEditorPage";
import { WorkflowRunsPage } from "./pages/workflows/WorkflowRunsPage";
import { LessonsPage } from "./pages/LessonsPage";
import { LibraryPage } from "./pages/library/LibraryPage";
import { LibraryEntryPage } from "./pages/library/LibraryEntryPage";
import { WorkPage } from "./pages/WorkPage";
import { GoalDependenciesPage } from "./pages/GoalDependenciesPage";
import { BotsPage } from "./pages/BotsPage";
import { BotDetailPage } from "./pages/BotDetailPage";
import { WorkItemsPage } from "./pages/WorkItemsPage";
import { WorkItemDetailPage } from "./pages/WorkItemDetailPage";
import { IntegrationsPage } from "./pages/integrations/IntegrationsPage";
import { IntegrationDetailPage } from "./pages/integrations/IntegrationDetailPage";
import { IntegrationSetupPage } from "./pages/integrations/IntegrationSetupPage";
import { IntegrationSetupCallbackPage } from "./pages/integrations/IntegrationSetupCallbackPage";
import { ConfirmProvider } from "./ui/useConfirm";
import { ErrorBoundary } from "./ui/ErrorBoundary";

function Protected() {
  const { status } = useAuth();
  const location = useLocation();
  if (status === "loading") return <Loading label="Signing you in" />;
  if (status === "signed-out") return <SignIn returnTo={location.pathname + location.search} />;
  return (
    <AppShell>
      <Routes>
        <Route path="/" element={<HomePage />} />
        <Route path="/c/:sessionId" element={<ConversationPage />} />
        <Route path="/approvals" element={<ApprovalsPage />} />
        <Route path="/approvals/:approvalId" element={<ApprovalsPage />} />
        <Route path="/made" element={<AppsPage />} />
        <Route path="/made/:appId" element={<AppDetailPage />} />
        <Route path="/board" element={<WorkPage />} />
        <Route path="/board/goals/:goalId/dependencies" element={<GoalDependenciesPage />} />
        <Route path="/bots" element={<BotsPage />} />
        <Route path="/bots/:botId" element={<BotDetailPage />} />
        <Route path="/inbox" element={<WorkItemsPage />} />
        <Route path="/inbox/:itemId" element={<WorkItemDetailPage />} />
        <Route path="/integrations" element={<IntegrationsPage />} />
        <Route path="/integrations/:integrationId" element={<IntegrationDetailPage />} />
        <Route path="/integrations/setup/gitlab/callback" element={<IntegrationSetupCallbackPage />} />
        <Route path="/integrations/setup/:setupId" element={<IntegrationSetupPage />} />
        <Route path="/schedules" element={<SchedulesPage />} />
        <Route path="/audit" element={<AuditPage />} />
        <Route path="/usage" element={<UsagePage />} />
        <Route path="/settings" element={<SettingsPage />} />
        <Route path="/access" element={<AccessPage />} />
        <Route path="/crews" element={<CrewsPage />} />
        <Route path="/crews/:crewId" element={<CrewDetailPage />} />
        <Route path="/crews/:crewId/secrets" element={<CrewSecretsPage />} />
        <Route path="/crews/:crewId/factory" element={<FactorySetupPage />} />
        <Route path="/crews/:crewId/workflows" element={<WorkflowsPage />} />
        <Route path="/crews/:crewId/workflows/:workflowId" element={<WorkflowEditorPage />} />
        <Route path="/crews/:crewId/workflows/:workflowId/runs" element={<WorkflowRunsPage />} />
        <Route path="/crews/:crewId/workflows/:workflowId/runs/:goalId" element={<WorkflowRunsPage />} />
        <Route path="/lessons" element={<LessonsPage />} />
        <Route path="/library" element={<LibraryPage />} />
        <Route path="/library/:entryId" element={<LibraryEntryPage />} />
        <Route path="/home" element={<Navigate to="/" replace />} />
        {/* Renamed in P2.13 (decisions 6, 18): old links keep working. */}
        <Route path="/apps/*" element={<Renamed from="/apps" to="/made" />} />
        <Route path="/work/*" element={<Renamed from="/work" to="/board" />} />
        <Route path="/work-items/*" element={<Renamed from="/work-items" to="/inbox" />} />
        <Route path="*" element={<NotFoundPage />} />
      </Routes>
    </AppShell>
  );
}

export function App() {
  return (
    <BrowserRouter>
      <ErrorBoundary>
        <ToastProvider>
          <ConfirmProvider>
            <StartingBanner />
            <AuthProvider>
              <Routes>
                <Route path="/auth/callback" element={<AuthCallback />} />
                <Route path="/*" element={<Protected />} />
              </Routes>
            </AuthProvider>
          </ConfirmProvider>
        </ToastProvider>
      </ErrorBoundary>
    </BrowserRouter>
  );
}

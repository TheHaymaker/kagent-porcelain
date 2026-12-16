import { useParams } from "react-router";
import { SetupCardView } from "@/a2ui/SetupCard";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { PageHeader } from "@/ui/PageHeader";

/** One setup run on a page of its own, where a Teams card links: the same Setup card as in chat. */
export function IntegrationSetupPage() {
  const { setupId = "" } = useParams();
  return (
    <div className="page">
      <Breadcrumbs items={[{ label: "Integrations", to: "/integrations" }, { label: "Setup" }]} />
      <PageHeader title="Connect a project" description="The plan the Concierge offered in chat. A maintainer of the crew starts it." />
      <div style={{ maxWidth: 640 }}>
        <SetupCardView setupId={setupId} title="" />
      </div>
    </div>
  );
}

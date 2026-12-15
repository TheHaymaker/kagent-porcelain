import { Link } from "react-router";
import { ChevronDown } from "lucide-react";
import { LibraryEntryKind } from "@/gen/workbench/v1/library_pb";

/**
 * "How the pieces fit": one short definition of each piece a crew works
 * with, reused in the headers of Integrations, the Library, Crews and Bots
 * so every page means the same thing by each word.
 *
 * Installing a connector from the Library adds the server to the crew's
 * configuration but grants no tools (server/internal/library/render.go);
 * a platform engineer grants them on the crew's page (crew.SetGrants).
 */
export function PiecesGuide() {
  return (
    <details className="pieces-guide">
      <summary>
        How the pieces fit <ChevronDown size={14} className="chev" aria-hidden />
      </summary>
      <dl className="pieces-list">
        <div>
          <dt>Integration</dt>
          <dd>Where work comes from. It sends issues, pipelines or alerts to a crew's Inbox.</dd>
        </div>
        <div>
          <dt>Connector</dt>
          <dd>How bots reach another system. It gives bots a set of tools.</dd>
        </div>
        <div>
          <dt>Tool</dt>
          <dd>One action a connector offers. Each crew decides which tools its bots may use.</dd>
        </div>
        <div>
          <dt>Skill</dt>
          <dd>Written know-how an agent loads when a task needs it.</dd>
        </div>
        <div>
          <dt>Lesson</dt>
          <dd>A rule the crew learned from review comments.</dd>
        </div>
      </dl>
      <p className="muted small">
        One system can be both. GitLab as an integration sends its issues to the Inbox; GitLab as a connector lets bots act there. Installing a connector from the{" "}
        <Link to={`/library?kind=${LibraryEntryKind.MCP_SERVER}`}>Library</Link> doesn't give its tools to any bot. A platform engineer adds tools on the crew's page.
      </p>
    </details>
  );
}

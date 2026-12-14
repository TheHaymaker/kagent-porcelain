package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// SampleLabel is on every sample work item, so routing rules and people can
// tell one apart from real work.
const SampleLabel = "workbench-sample"

// SamplePrefix starts every sample's title.
const SamplePrefix = "[Sample] "

// sampleItem is a synthetic work item for an integration: what its source
// would send when new work arrives (an opened issue, a firing alert),
// stamped with the integration and its current generation, and marked as a
// sample in its title, labels, body and payload. It has no reply address,
// so nothing is written back to the source. by is who sent it: their ID
// directs the work, their name is what the text shows.
func sampleItem(i store.Integration, by Actor, now time.Time) ingest.WorkItem {
	n := strings.TrimPrefix(store.NewID("sample"), "sample_")
	w := ingest.WorkItem{Source: i.Kind, DedupeKey: "sample:" + i.ID + ":" + n, ThreadKey: "sample:" + i.ID + ":" + n,
		Reporter: "workbench-sample", DirectedBy: by.ID, Project: i.Target, Labels: []string{SampleLabel}, ReceivedAt: now,
		IntegrationID: i.ID, IntegrationGeneration: i.Generation, Sample: true}
	switch i.Kind {
	case KindGitLab:
		w.Kind, w.State, w.ExternalID = ingest.KindIssue, "open", fmt.Sprintf("%s#sample-%s", i.Target, n)
		w.Title = fmt.Sprintf("%sTest issue in %s from Workbench", SamplePrefix, i.Target)
	case KindJira:
		w.Kind, w.State, w.ExternalID = ingest.KindIssue, "issue_created", fmt.Sprintf("%s-SAMPLE-%s", i.Target, n)
		w.Title = fmt.Sprintf("%s%s: Test ticket from Workbench", SamplePrefix, i.Target)
	case KindCloudMonitoring:
		w.Kind, w.State, w.ExternalID, w.AlertName = ingest.KindAlert, "open", "sample-"+n, "Workbench sample alert"
		w.Title = SamplePrefix + "Workbench sample alert (open): a test incident from Workbench"
	case KindGrafana:
		w.Kind, w.State, w.ExternalID, w.AlertName = ingest.KindAlert, "firing", "sample-"+n, "WorkbenchSample"
		w.Title = SamplePrefix + "WorkbenchSample (firing): a test alert from Workbench"
	}
	w.Body = fmt.Sprintf("This is a sample work item, not real work. %s sent it from Workbench to try integration %q: it went "+
		"through the same queue, routing rules and default bot as a delivery from %s would.\n\n"+
		"Nothing at %s needs doing, and there is nowhere to reply there. If you are a bot, say in your session that you "+
		"received the sample and change nothing.", by.label(), i.Name, label(i.Kind), label(i.Kind))
	w.Raw, _ = json.Marshal(map[string]any{"workbenchSample": true, "integrationId": i.ID, "generation": i.Generation,
		"kind": i.Kind, "target": i.Target, "sentBy": by.label(), "sentById": by.ID, "sentAt": now.UTC().Format(time.RFC3339), "note": "a sample sent from Workbench, not a delivery from the source"})
	return w
}

// SendSample publishes a sample work item for the integration onto the
// ingest queue, the way its receiver publishes a real delivery, so the rest
// of the path (the integration check, routing rules, the default bot) can
// be tried without the source. Managers only; audited. The integration is
// not marked connected by it.
func (s *Service) SendSample(ctx context.Context, a Actor, id string) (ingest.WorkItem, View, error) {
	i, roles, err := s.load(ctx, a, id, true)
	if err != nil {
		return ingest.WorkItem{}, View{}, err
	}
	if !i.Enabled {
		return ingest.WorkItem{}, View{}, invalid("the integration is turned off, so its deliveries are refused: turn it on first")
	}
	if s.Publisher == nil {
		return ingest.WorkItem{}, View{}, fmt.Errorf("%w: this deployment has no work queue to send a sample through", ErrUnavailable)
	}
	if a.Name == "" && a.Email == "" {
		if p, err := s.Store.GetPerson(ctx, a.ID); err == nil {
			a.Name, a.Email = p.DisplayName, p.Email
		}
	}
	w := sampleItem(i, a, time.Now())
	if err := s.Publisher.Publish(ctx, w); err != nil {
		s.log().ErrorContext(ctx, "publish a sample work item", "integration", i.ID, "error", err)
		return ingest.WorkItem{}, View{}, fmt.Errorf("%w: the work queue did not take the sample; try again", ErrUnavailable)
	}
	s.record(ctx, a, EventSampleSent, i, fmt.Sprintf("Sample work item sent through integration %s: %s", i.Name, w.Title),
		map[string]any{"dedupeKey": w.DedupeKey, "externalId": w.ExternalID, "workKind": w.Kind, "generation": i.Generation})
	return w, s.view(i, a, roles), nil
}

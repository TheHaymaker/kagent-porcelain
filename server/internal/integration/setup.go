package integration

import (
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Setup is what to configure at the source.
type Setup struct {
	URL                string
	Secret             string
	SourceSettingsURL  string
	Steps              []string
	AddedAutomatically bool
}

// hookKey is the integration's current address segment.
func hookKey(i store.Integration) string { return ingest.HookKey(i.ID, i.Generation) }

// WebhookURL is the address the source posts to, without any secret.
func (s *Service) WebhookURL(i store.Integration) string {
	return strings.TrimRight(s.PublicURL, "/") + ingest.HookPath(i.Kind, hookKey(i))
}

func (s *Service) secret(i store.Integration) string {
	return ingest.HookSecret(s.IntegrationKey, i.Kind, hookKey(i))
}

// postURL is the address to paste: Cloud Monitoring's carries its token.
func (s *Service) postURL(i store.Integration) string {
	u := s.WebhookURL(i)
	if i.Kind == KindCloudMonitoring {
		u += "?auth_token=" + s.secret(i)
	}
	return u
}

// SourceSettingsURL is where at the source the webhook is configured, when
// Workbench knows.
func SourceSettingsURL(i store.Integration) string {
	switch i.Kind {
	case KindGitLab:
		return strings.TrimRight(i.BaseURL, "/") + "/" + i.Target + "/-/hooks"
	case KindJira:
		return strings.TrimRight(i.BaseURL, "/") + "/plugins/servlet/webhooks"
	}
	return ""
}

func (s *Service) setup(i store.Integration) Setup {
	st := Setup{URL: s.postURL(i), Secret: s.secret(i), SourceSettingsURL: SourceSettingsURL(i),
		AddedAutomatically: i.WebhookMode == store.WebhookAutomatic}
	switch i.Kind {
	case KindGitLab:
		st.Steps = []string{
			fmt.Sprintf("In GitLab, open the project %s, then Settings > Webhooks, and select Add new webhook.", i.Target),
			"URL: paste the address above.",
			"Secret token: paste the secret above.",
			"Trigger: tick Pipeline events, Merge request events and Issues events; leave the rest off.",
			"SSL verification: leave Enable SSL verification ticked.",
			"Select Add webhook, then Test > Pipeline events. The integration turns Connected when the delivery arrives.",
		}
	case KindJira:
		st.Steps = []string{
			"In Jira, as a Jira administrator, open Settings > System > WebHooks (the link above), and select Create a WebHook.",
			"Name: Workbench " + i.Target + ". URL: paste the address above.",
			"Secret: paste the secret above (Jira signs each delivery with it).",
			fmt.Sprintf("Events: under Issue related events, enter the JQL %q and tick Issue created, updated and deleted.", ProjectJQL(i.Target)),
			"Select Create. The integration turns Connected when the next issue in " + i.Target + " changes.",
		}
	case KindCloudMonitoring:
		st.Steps = []string{
			"In the Google Cloud console, open Monitoring > Alerting > Edit notification channels.",
			"Under Webhooks, select Add new, and choose token authentication (not basic authentication).",
			"Endpoint URL: paste the address above; it carries the token as auth_token. Display name: Workbench.",
			"Select Test connection, then Save.",
			"Add the channel to the alert policies whose incidents should become work.",
		}
	case KindGrafana:
		st.Steps = []string{
			"In Grafana, open Alerting > Contact points and select Add contact point.",
			"Integration: Webhook. URL: paste the address above. HTTP method: POST.",
			"Under Optional Webhook settings, HMAC Signature: Secret: paste the secret above (leave the header as X-Grafana-Alerting-Signature, and set the timestamp header to X-Grafana-Alerting-Signature-Timestamp if offered).",
			"Select Test, then Save contact point.",
			"Use the contact point in the notification policies whose alerts should become work.",
		}
	}
	return st
}

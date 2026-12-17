package ingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Paths on the hooks listener. Only these are reachable from outside the
// cluster (ADR 0009); each authenticates every request itself.
const (
	GitLabPath          = "/hooks/ingest/gitlab"
	JiraPath            = "/hooks/ingest/jira"
	CloudMonitoringPath = "/hooks/ingest/cloudmonitoring"
	GrafanaPath         = "/hooks/ingest/grafana"
)

// Receivers authenticate webhook deliveries, normalise them and publish the
// result. A source with no secret configured is not mounted.
type Receivers struct {
	Publisher Publisher
	// GitLabToken is the webhook's secret token (X-Gitlab-Token).
	GitLabToken []byte
	// JiraSecret signs Jira webhooks (X-Hub-Signature: sha256=…).
	JiraSecret []byte
	// CloudMonitoringToken is the notification channel's token: the
	// auth_token query parameter (webhook_tokenauth) or the basic-auth
	// password (webhook_basicauth, with CloudMonitoringUser).
	CloudMonitoringToken []byte
	CloudMonitoringUser  string
	// GrafanaSecret verifies the contact point's HMAC signature;
	// GrafanaToken its Authorization credentials. Either suffices.
	GrafanaSecret []byte
	GrafanaToken  []byte
	// IntegrationKey derives each integration's webhook secret (ADR 0017);
	// without it no integration address is mounted.
	IntegrationKey []byte
	Log            *slog.Logger
	now            func() time.Time
}

// Mount adds the configured receivers to mux. With an integration key, each
// alert and CI source also gets an address per integration (ADR 0017).
func (r *Receivers) Mount(mux *http.ServeMux) {
	if len(r.GitLabToken) > 0 {
		mux.HandleFunc("POST "+GitLabPath, r.receive(SourceGitLab, r.authGitLab, parseGitLab, nil))
	}
	if len(r.JiraSecret) > 0 {
		mux.HandleFunc("POST "+JiraPath, r.receive(SourceJira, r.authJira, parseJira, nil))
	}
	if len(r.CloudMonitoringToken) > 0 {
		mux.HandleFunc("POST "+CloudMonitoringPath, r.receive(SourceCloudMonitoring, r.authCloudMonitoring, parseCloudMonitoring, nil))
	}
	if len(r.GrafanaSecret) > 0 || len(r.GrafanaToken) > 0 {
		mux.HandleFunc("POST "+GrafanaPath, r.receive(SourceGrafana, r.authGrafana, parseGrafana, nil))
	}
	if len(r.IntegrationKey) > 0 {
		parsers := map[string]parser{SourceGitLab: parseGitLab, SourceJira: parseJira, SourceCloudMonitoring: parseCloudMonitoring,
			SourceGrafana: parseGrafana}
		for _, source := range HookSources {
			mux.HandleFunc("POST /hooks/ingest/"+source+"/{key}", r.receiveIntegration(source, parsers[source]))
		}
	}
}

// receiveIntegration serves one integration's address: the path names the
// integration and its generation, from which its secret is derived, and the
// source's own scheme proves the sender knows it. The server checks the
// integration itself when it takes the item off the queue.
func (r *Receivers) receiveIntegration(source string, parse parser) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, gen, ok := ParseHookKey(req.PathValue("key"))
		if !ok {
			http.NotFound(w, req)
			return
		}
		secret := []byte(HookSecret(r.IntegrationKey, source, HookKey(id, gen)))
		var auth func(*http.Request, []byte) error
		switch source {
		case SourceGitLab:
			auth = func(req *http.Request, _ []byte) error { return checkGitLab(req, secret) }
		case SourceJira:
			auth = func(req *http.Request, body []byte) error { return checkJira(req, body, secret) }
		case SourceCloudMonitoring:
			auth = func(req *http.Request, _ []byte) error { return checkCloudMonitoring(req, secret, "") }
		case SourceGrafana:
			auth = func(req *http.Request, body []byte) error { return checkGrafana(req, body, secret, secret, r.clock()) }
		default:
			http.NotFound(w, req)
			return
		}
		r.receive(source, auth, parse, func(it *WorkItem) { it.IntegrationID, it.IntegrationGeneration = id, gen })(w, req)
	}
}

func (r *Receivers) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

func (r *Receivers) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

const maxBody = 1 << 20

// errIgnored marks a delivery that is authentic but not work (a running
// pipeline, a deleted issue). It is answered 200 so the source stops.
var errIgnored = errors.New("ignored")

type parser func(body []byte, now time.Time) ([]WorkItem, error)

func (r *Receivers) receive(source string, auth func(*http.Request, []byte) error, parse parser, stamp func(*WorkItem)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(io.LimitReader(req.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if err := auth(req, body); err != nil {
			r.log().WarnContext(req.Context(), "ingest webhook refused", "source", source, "path", req.URL.Path, "error", err)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		items, err := parse(body, r.clock())
		if errors.Is(err, errIgnored) {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err != nil {
			r.log().WarnContext(req.Context(), "ingest webhook unreadable", "source", source, "error", err)
			http.Error(w, "unreadable payload", http.StatusBadRequest)
			return
		}
		if stamp != nil {
			for i := range items {
				stamp(&items[i])
			}
		}
		if err := r.publish(req.Context(), items, body); err != nil {
			r.log().ErrorContext(req.Context(), "ingest publish", "source", source, "error", err)
			// 5xx makes the source retry; the dedupe key absorbs repeats.
			http.Error(w, "retry", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]int{"items": len(items)})
	}
}

func (r *Receivers) publish(ctx context.Context, items []WorkItem, raw []byte) error {
	for _, it := range items {
		if it.Raw == nil {
			it.Raw = raw
		}
		if err := r.Publisher.Publish(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

func equal(got string, want []byte) bool {
	return len(want) > 0 && subtle.ConstantTimeCompare([]byte(got), want) == 1
}

func sign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func (r *Receivers) authGitLab(req *http.Request, _ []byte) error {
	return checkGitLab(req, r.GitLabToken)
}

func checkGitLab(req *http.Request, token []byte) error {
	if !equal(req.Header.Get("X-Gitlab-Token"), token) {
		return errors.New("bad or missing X-Gitlab-Token")
	}
	return nil
}

func (r *Receivers) authJira(req *http.Request, body []byte) error {
	return checkJira(req, body, r.JiraSecret)
}

func checkJira(req *http.Request, body, secret []byte) error {
	got, ok := strings.CutPrefix(req.Header.Get("X-Hub-Signature"), "sha256=")
	if !ok || len(secret) == 0 || !hmac.Equal([]byte(strings.ToLower(got)), []byte(sign(secret, body))) {
		return errors.New("bad or missing X-Hub-Signature")
	}
	return nil
}

func (r *Receivers) authCloudMonitoring(req *http.Request, _ []byte) error {
	return checkCloudMonitoring(req, r.CloudMonitoringToken, r.CloudMonitoringUser)
}

func checkCloudMonitoring(req *http.Request, token []byte, wantUser string) error {
	if user, pass, ok := req.BasicAuth(); ok {
		if equal(pass, token) && (wantUser == "" || equal(user, []byte(wantUser))) {
			return nil
		}
		return errors.New("bad basic credentials")
	}
	if equal(req.URL.Query().Get("auth_token"), token) {
		return nil
	}
	return errors.New("bad or missing auth_token")
}

// GrafanaSignatureHeader and GrafanaTimestampHeader are what Grafana's
// webhook contact point sends when an HMAC secret is set.
const (
	GrafanaSignatureHeader = "X-Grafana-Alerting-Signature"
	GrafanaTimestampHeader = "X-Grafana-Alerting-Signature-Timestamp"
)

func (r *Receivers) authGrafana(req *http.Request, body []byte) error {
	return checkGrafana(req, body, r.GrafanaSecret, r.GrafanaToken, r.clock())
}

func checkGrafana(req *http.Request, body, secret, token []byte, now time.Time) error {
	if sig := req.Header.Get(GrafanaSignatureHeader); sig != "" && len(secret) > 0 {
		signed := body
		if ts := req.Header.Get(GrafanaTimestampHeader); ts != "" {
			sec, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				return errors.New("bad signature timestamp")
			}
			if d := now.Sub(time.Unix(sec, 0)); d > 5*time.Minute || d < -5*time.Minute {
				return errors.New("signature timestamp too far from now")
			}
			signed = append([]byte(ts+":"), body...)
		}
		if hmac.Equal([]byte(strings.ToLower(sig)), []byte(sign(secret, signed))) {
			return nil
		}
		return errors.New("bad signature")
	}
	if tok, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); ok && equal(tok, token) {
		return nil
	}
	return errors.New("no valid signature or token")
}

// TeamsMessage is a Teams message that mentions a crew, as the messaging
// layer's Bot Framework transport normalises it. The transport has already
// authenticated the activity and resolved the sender's linked identity.
type TeamsMessage struct {
	ConversationID string
	MessageID      string
	// ThreadID is the root message of the thread; empty for a new thread.
	ThreadID   string
	ServiceURL string
	// Crew is the crew the message mentions (its handle).
	Crew    string
	Channel string
	Text    string
	Sender  string
	// PersonID is the Workbench person linked to the sender, if any.
	PersonID string
	Link     string
	Time     time.Time
}

// Teams normalises and publishes a Teams mention.
func (r *Receivers) Teams(ctx context.Context, m TeamsMessage) error {
	if m.ConversationID == "" || m.MessageID == "" {
		return fmt.Errorf("%w: teams message needs a conversation and message ID", ErrInvalid)
	}
	root := m.ThreadID
	if root == "" {
		root = m.MessageID
	}
	at := m.Time
	if at.IsZero() {
		at = r.clock()
	}
	w := WorkItem{Source: SourceTeams, Kind: KindMessage, State: "mentioned", ExternalID: m.MessageID,
		DedupeKey: "teams:" + m.ConversationID + ":" + m.MessageID, ThreadKey: "teams:" + m.ConversationID + ":" + root,
		Title: truncate(firstLine(m.Text), 200), Body: truncate(m.Text, 20000), Reporter: m.Sender, DirectedBy: m.PersonID,
		Project: m.Channel, ReceivedAt: at,
		ReplyTo: map[string]string{"conversation": m.ConversationID, "replyTo": root, "serviceUrl": m.ServiceURL}}
	if m.Crew != "" {
		w.Labels = []string{"@" + m.Crew}
	}
	if m.Link != "" {
		w.Links = []string{m.Link}
	}
	raw, _ := json.Marshal(m)
	w.Raw = raw
	return r.Publisher.Publish(ctx, w)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

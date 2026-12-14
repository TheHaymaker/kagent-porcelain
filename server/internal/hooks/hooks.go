// Package hooks is Workbench's internal HTTP listener: where kagent posts
// push notifications and the model gateway reports usage. It is never
// exposed outside the cluster; clients use the gRPC API on kagent's server.
package hooks

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/jwk"
	"github.com/lestrrat-go/jwx/jwt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// Paths.
const (
	PushPath  = "/hooks/a2a"
	UsagePath = "/hooks/usage"
)

// PushKeys returns kagent's push signing keys.
type PushKeys func(ctx context.Context) (jwk.Set, error)

// WorkObserver moves work-ledger tasks when their sessions change.
// ledger.Conductor implements it.
type WorkObserver interface {
	ObserveSession(ctx context.Context, sessionID, taskID string) error
}

// Handler serves the hooks.
type Handler struct {
	Approvals *approval.Service
	Meter     *usage.Meter
	// Work, when set, also hears every verified push notification.
	Work WorkObserver
	// PushKeys and PushIssuer verify kagent's push JWTs. PushURL is the exact
	// callback URL registered with kagent, which is the JWT audience.
	PushKeys   PushKeys
	PushIssuer string
	PushURL    string
	// UsageSecret verifies the gateway's HMAC signature.
	UsageSecret []byte
	Ready       func(context.Context) error
	// Ingest adds the work ingestion receivers (GitLab, Jira, alerts), which
	// authenticate each delivery themselves; nil when ingestion is off.
	Ingest interface{ Mount(*http.ServeMux) }
	// Bots, when set, names the bot behind a usage report's session if the
	// gateway's key did not (a crew key is per crew, not per bot).
	Bots BotSessions
	Log  *slog.Logger
	now  func() time.Time
}

// BotSessions finds the bot running a session. bot.Service implements it.
type BotSessions interface {
	ForSession(ctx context.Context, sessionID string) (store.Bot, error)
}

// ServeMux returns the routes.
func (h *Handler) ServeMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+PushPath, h.push)
	mux.HandleFunc("POST "+UsagePath, h.usage)
	if h.Ingest != nil {
		h.Ingest.Mount(mux)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if h.Ready != nil {
			if err := h.Ready(r.Context()); err != nil {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func (h *Handler) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

const maxBody = 1 << 20

// push receives a kagent push notification. The JWT proves kagent sent it
// for this task; the body is then only a hint, and the task is read back
// through the API as the source of truth.
func (h *Handler) push(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var u hitl.StatusUpdate
	if err := json.Unmarshal(body, &u); err != nil || u.StatusUpdate == nil || u.StatusUpdate.TaskID == "" || u.StatusUpdate.ContextID == "" {
		http.Error(w, "not a status update", http.StatusBadRequest)
		return
	}
	if err := h.verifyPush(r, u.StatusUpdate.TaskID); err != nil {
		h.log().WarnContext(r.Context(), "push notification refused", "error", err)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	system := identity.Caller{ID: identity.SystemPrincipal, Delegated: true}
	if err := h.Approvals.Sync(r.Context(), system, u.StatusUpdate.ContextID, u.StatusUpdate.TaskID); err != nil {
		h.log().ErrorContext(r.Context(), "process push notification", "task", u.StatusUpdate.TaskID, "error", err)
		// 5xx makes kagent retry, which is what we want for a transient failure.
		http.Error(w, "retry", http.StatusServiceUnavailable)
		return
	}
	if h.Work != nil {
		if err := h.Work.ObserveSession(r.Context(), u.StatusUpdate.ContextID, u.StatusUpdate.TaskID); err != nil {
			h.log().ErrorContext(r.Context(), "update work task", "task", u.StatusUpdate.TaskID, "error", err)
			http.Error(w, "retry", http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) verifyPush(r *http.Request, taskID string) error {
	if h.PushKeys == nil {
		return errors.New("push verification is not configured")
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return errors.New("no bearer token")
	}
	set, err := h.PushKeys(r.Context())
	if err != nil {
		return err
	}
	now := time.Now
	if h.now != nil {
		now = h.now
	}
	tok, err := jwt.ParseString(raw, jwt.WithKeySet(set), jwt.WithValidate(true), jwt.WithIssuer(h.PushIssuer),
		jwt.WithAudience(h.PushURL), jwt.WithClock(jwt.ClockFunc(now)), jwt.WithAcceptableSkew(30*time.Second))
	if err != nil {
		return err
	}
	if tok.Expiration().IsZero() || tok.IssuedAt().IsZero() {
		return errors.New("token lacks exp or iat")
	}
	claimed, _ := tok.PrivateClaims()["taskId"].(string)
	if claimed != taskID {
		return fmt.Errorf("token is for task %q, body names %q", claimed, taskID)
	}
	return nil
}

// UsageReport is what the model gateway posts per model call. The gateway's
// reporter (agents/model-gateway/workbench_usage.py) builds it from LiteLLM's
// logging payload; crewId and botId come from the virtual key's metadata.
type UsageReport struct {
	PersonID     string    `json:"personId"`
	SessionID    string    `json:"sessionId"`
	AppID        string    `json:"appId"`
	Model        string    `json:"model"`
	InputTokens  int64     `json:"inputTokens"`
	OutputTokens int64     `json:"outputTokens"`
	CostMicros   int64     `json:"costMicros"`
	RequestID    string    `json:"requestId"`
	Time         time.Time `json:"time"`
	CrewID       string    `json:"crewId,omitempty"`
	BotID        string    `json:"botId,omitempty"`
	// Surface is where the call came from (web, chat, mcp, wb, webhook),
	// when the reporter knows (P0.12). A bot's call without one is "bot".
	Surface string `json:"surface,omitempty"`
	// KeyAlias is the gateway key's alias, only to name the key in logs
	// when a report cannot be attributed; it never attributes spend.
	KeyAlias string `json:"keyAlias,omitempty"`
}

// knownSurfaces are the surfaces a usage row may name (P0.12).
var knownSurfaces = map[string]bool{"web": true, "chat": true, "mcp": true, "wb": true, "bot": true, "webhook": true}

// UsageSignatureHeader carries notify.Sign(secret, body).
const UsageSignatureHeader = "X-Workbench-Signature"

func (h *Handler) usage(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if len(h.UsageSecret) == 0 || !hmac.Equal([]byte(r.Header.Get(UsageSignatureHeader)), []byte(notify.Sign(h.UsageSecret, body))) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var reports []UsageReport
	if err := json.Unmarshal(body, &reports); err != nil {
		var one UsageReport
		if err := json.Unmarshal(body, &one); err != nil {
			http.Error(w, "bad usage report", http.StatusBadRequest)
			return
		}
		reports = []UsageReport{one}
	}
	// Each report stands alone: one that can never be recorded (a call made
	// with a key that names no person or crew, say) is skipped, not allowed
	// to fail its batch, which the reporter would then drop whole. A storage
	// failure asks for the batch again; request IDs make the retry safe.
	skipped := 0
	for _, u := range reports {
		// A session tells us whose usage it is when the gateway only knows
		// the conversation (Claude Code in a sandbox, say).
		if u.PersonID == "" && u.SessionID != "" {
			if ws, err := h.Approvals.Store.GetWatchedSession(r.Context(), u.SessionID); err == nil {
				u.PersonID = ws.RequesterID
			}
		}
		// A build conversation's usage is its app's.
		if u.AppID == "" && u.SessionID != "" {
			if id, err := h.Approvals.Store.AppForSession(r.Context(), u.SessionID); err == nil {
				u.AppID = id
			}
		}
		u.BotID = h.botFor(r.Context(), u)
		if !knownSurfaces[u.Surface] {
			u.Surface = ""
		}
		if u.Surface == "" && u.BotID != "" {
			u.Surface = "bot"
		}
		err := h.Meter.Record(r.Context(), store.UsageRecord{Time: u.Time, PersonID: u.PersonID, SessionID: u.SessionID, AppID: u.AppID,
			Model: u.Model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CostMicros: u.CostMicros, RequestID: u.RequestID,
			CrewID: u.CrewID, BotID: u.BotID, Surface: u.Surface})
		switch {
		case errors.Is(err, usage.ErrInvalid):
			skipped++
			h.log().WarnContext(r.Context(), "usage report skipped", "request", u.RequestID, "model", u.Model, "key", u.KeyAlias, "error", err)
		case err != nil:
			h.log().ErrorContext(r.Context(), "record usage", "request", u.RequestID, "error", err)
			http.Error(w, "retry", http.StatusServiceUnavailable)
			return
		}
	}
	if skipped == len(reports) && skipped > 0 {
		// Nothing in the batch could be recorded: tell the reporter, which
		// logs the refusal and does not retry.
		http.Error(w, "no usage report could be attributed to a person or a crew", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// botFor attributes a report to the bot whose session made the call, when
// the key's metadata named no bot. The key decides the crew: the session is
// the caller's hint, so it may name a bot only within the key's crew (or
// with no crew key at all), and never moves spend onto a crew's budget.
func (h *Handler) botFor(ctx context.Context, u UsageReport) string {
	if u.BotID != "" || u.SessionID == "" || h.Bots == nil {
		return u.BotID
	}
	b, err := h.Bots.ForSession(ctx, u.SessionID)
	if err != nil || (u.CrewID != "" && b.CrewID != u.CrewID) {
		return ""
	}
	return b.ID
}

// RemoteKeys fetches kagent's push JWKS from its own server.
func RemoteKeys(ctx context.Context, url string) PushKeys {
	ar := jwk.NewAutoRefresh(ctx)
	ar.Configure(url, jwk.WithMinRefreshInterval(time.Minute))
	return func(ctx context.Context) (jwk.Set, error) { return ar.Fetch(ctx, url) }
}

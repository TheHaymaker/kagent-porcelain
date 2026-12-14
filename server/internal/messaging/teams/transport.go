package teams

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
)

// MessagesPath is where the Bot Framework posts activities. It is the
// messaging endpoint registered on the Azure Bot resource.
const MessagesPath = "/bot/teams/messages"

// Dispatcher takes normalised messages. messaging.Driver implements it.
type Dispatcher interface {
	Dispatch(m messaging.InboundMessage)
}

// Transport is the Teams channel: it receives Bot Framework activities over
// HTTP and posts replies through the Bot Connector.
type Transport struct {
	Verifier  *Verifier
	Connector Connector
	Driver    Dispatcher
	// LinkedIssuer maps a Teams user to an identity link; {tenant} is
	// replaced. Empty means DefaultLinkedIssuer.
	LinkedIssuer string
	// Tenants, when set, are the only Entra tenants whose activities are
	// accepted. Others are acknowledged and dropped.
	Tenants []string
	Log     *slog.Logger
}

var _ messaging.Transport = (*Transport)(nil)

func (t *Transport) log() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.Default()
}

// Channel implements messaging.Transport.
func (t *Transport) Channel() string { return ChannelName }

func readRef(raw json.RawMessage) (ReplyRef, error) {
	var r ReplyRef
	if err := json.Unmarshal(raw, &r); err != nil || r.ServiceURL == "" || r.ConversationID == "" {
		return r, errors.New("teams: reply reference is incomplete")
	}
	return r, nil
}

// Post implements messaging.Transport.
func (t *Transport) Post(ctx context.Context, replyRef, payload json.RawMessage) (string, error) {
	r, err := readRef(replyRef)
	if err != nil {
		return "", err
	}
	return t.Connector.Send(ctx, r.ServiceURL, r.ConversationID, payload)
}

// Replace implements messaging.Transport.
func (t *Transport) Replace(ctx context.Context, replyRef json.RawMessage, id string, payload json.RawMessage) error {
	r, err := readRef(replyRef)
	if err != nil {
		return err
	}
	if id == "" {
		_, err := t.Connector.Send(ctx, r.ServiceURL, r.ConversationID, payload)
		return err
	}
	return t.Connector.Update(ctx, r.ServiceURL, r.ConversationID, id, payload)
}

const maxActivity = 256 << 10

// ServeHTTP receives an activity. It answers quickly: the turn runs in the
// background and replies through the Bot Connector, because the Bot
// Framework gives a bot's endpoint only seconds.
func (t *Transport) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxActivity+1))
	if err != nil || len(body) > maxActivity {
		http.Error(w, "bad activity", http.StatusBadRequest)
		return
	}
	var a Activity
	if err := json.Unmarshal(body, &a); err != nil {
		http.Error(w, "bad activity", http.StatusBadRequest)
		return
	}
	if err := t.Verifier.Verify(r.Context(), r.Header.Get("Authorization"), a); err != nil {
		t.log().WarnContext(r.Context(), "bot framework request refused", "error", err)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if len(t.Tenants) > 0 && !slices.Contains(t.Tenants, a.TenantID()) {
		t.log().WarnContext(r.Context(), "activity from a tenant that is not allowed", "tenant", a.TenantID())
		w.WriteHeader(http.StatusOK)
		return
	}
	m, ok := Normalise(a, t.LinkedIssuer)
	if ok {
		t.Driver.Dispatch(m)
	}
	w.WriteHeader(http.StatusOK)
}

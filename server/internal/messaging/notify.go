package messaging

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Notifier delivers Workbench notifications into a person's personal chat
// with the bot on one channel. It is a notify.Deliverer, so people's channel
// preferences apply as for email and push. An approval that needs the person
// arrives as a card they can decide in place.
type Notifier struct {
	Driver *Driver
	// Name is the notification channel (notify.Teams); Transport the
	// messaging channel it goes out on ("teams").
	Name      string
	Transport string
}

// Channel implements notify.Deliverer.
func (n Notifier) Channel() string { return n.Name }

// Deliver implements notify.Deliverer. A person who has never talked to the
// bot cannot be reached (the bot has no conversation with them); that is not
// an error, and the in-app copy remains.
func (n Notifier) Deliver(ctx context.Context, to store.Person, sn store.Notification) error {
	d := n.Driver
	ch, ok := d.channel(n.Transport)
	if !ok {
		return errors.New("messaging: channel " + n.Transport + " is not configured")
	}
	ref, err := d.Store.MessagingContact(ctx, n.Transport, to.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if sn.ApprovalID != "" && sn.Kind == notify.ApprovalNeeded {
		if a, err := d.Store.GetApproval(ctx, sn.ApprovalID); err == nil && a.State == store.ApprovalPending {
			viewer, err := d.callerFor(ctx, n.Transport, to.ID)
			if err == nil && d.Approvals.Viewable(viewer, a, false) {
				d.postApproval(ctx, ch, ref, viewer, a)
				return nil
			}
		}
	}
	title, _ := Redact(sn.Title)
	body, _ := Redact(sn.Body)
	_, err = d.post(ctx, ch, ref, OutboundUpdate{Kind: UpdateNotice, Title: title, Text: body, Link: sn.Link})
	return err
}

// WebhookReceiver accepts notify.Webhook deliveries (a signed JSON post per
// notification) and hands them to a Notifier. It is the "Teams bot
// receiver" the Webhook deliverer was written for, for deployments that
// keep notification fan-out in another Workbench process.
type WebhookReceiver struct {
	Notifier Notifier
	Store    *store.Store
	Secret   []byte
}

// ServeHTTP implements http.Handler.
func (w WebhookReceiver) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(rw, "bad body", http.StatusBadRequest)
		return
	}
	if len(w.Secret) == 0 || !hmac.Equal([]byte(r.Header.Get("X-Workbench-Signature")), []byte(notify.Sign(w.Secret, body))) {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return
	}
	var in struct {
		PersonID       string `json:"personId"`
		Kind           string `json:"kind"`
		Title          string `json:"title"`
		Body           string `json:"body"`
		Link           string `json:"link"`
		SessionID      string `json:"sessionId"`
		ApprovalID     string `json:"approvalId"`
		AppID          string `json:"appId"`
		NotificationID string `json:"notificationId"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.PersonID == "" {
		http.Error(rw, "bad notification", http.StatusBadRequest)
		return
	}
	p, err := w.Store.GetPerson(r.Context(), in.PersonID)
	if err != nil {
		// Unknown person: nothing to deliver, and nothing to retry.
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := w.Notifier.Deliver(ctx, p, store.Notification{ID: in.NotificationID, PersonID: p.ID, Kind: in.Kind, Title: in.Title,
		Body: in.Body, Link: in.Link, SessionID: in.SessionID, ApprovalID: in.ApprovalID, AppID: in.AppID}); err != nil {
		http.Error(rw, "delivery failed", http.StatusBadGateway)
		return
	}
	rw.WriteHeader(http.StatusNoContent)
}

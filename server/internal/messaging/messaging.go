// Package messaging is Workbench's channel-neutral chat layer: the same
// conversation the web app has, carried over a messaging channel such as
// Microsoft Teams (ADR 0015).
//
// It is split the way Kiro splits it, so a second channel adds code at the
// edges only:
//
//   - a Transport per channel receives the channel's events, authenticates
//     them, and normalises them into InboundMessage; it also posts and
//     replaces the channel's own message payloads;
//   - one shared Driver decides who the sender is (deny by default: an
//     unlinked identity gets a link prompt, never a turn), maps the channel
//     conversation to a kagent session, streams the turn over A2A, redacts
//     credentials, turns pauses into approval cards whose decisions go
//     through the approval service, and audits every turn;
//   - a Renderer per channel turns channel-neutral OutboundUpdates (text, A2UI
//     surfaces, approval views) into the channel's payload (Adaptive Cards
//     for Teams).
package messaging

import (
	"context"
	"encoding/json"
)

// Identity is who sent a message, as the channel vouches for them. It is an
// external identity: it reaches a Workbench person only through an identity
// link (ADR 0004).
type Identity struct {
	// Issuer is the linked-identity issuer the subject belongs to, e.g.
	// https://login.microsoftonline.com/<tenant>/v2.0 for Teams.
	Issuer  string
	Subject string
	Name    string
}

// ConversationRef says where a message came from and how to answer it.
type ConversationRef struct {
	// Channel names the transport ("teams").
	Channel string
	// Key is stable for one conversation, or one thread of a channel
	// conversation, and is what sessions are mapped by.
	Key string
	// Personal is true for a one-to-one chat with the bot.
	Personal bool
	// ReplyRef is the transport's own reference for posting into the
	// conversation. Nothing but the transport reads it.
	ReplyRef json.RawMessage
}

// Mention is someone or something named in a message.
type Mention struct {
	ID   string
	Name string
	// Bot is true when the bot itself is mentioned.
	Bot bool
}

// Action kinds a card can submit.
const (
	// ActionDecide decides an approval.
	ActionDecide = "approval.decide"
	// ActionComponent presses an A2UI Button.
	ActionComponent = "component.action"
)

// Action is a card submission. Everything in it came from the channel's
// client, so it is a request, not a fact: the approval it names is fetched
// from the server and the decider's authority checked there (ADR 0003).
type Action struct {
	Kind       string
	ApprovalID string
	Approve    bool
	Reason     string
	// For ActionComponent.
	SurfaceID   string
	ComponentID string
	Event       string
	Context     map[string]any
}

// InboundMessage is a normalised message from any channel.
type InboundMessage struct {
	ID           string
	Conversation ConversationRef
	From         Identity
	// Text is what the person wrote, with mentions of the bot removed.
	Text     string
	Mentions []Mention
	// AddressedToBot is true in a personal chat, or when the bot is mentioned.
	AddressedToBot bool
	// Action is set for a card submission.
	Action *Action
}

// UpdateKind says what an OutboundUpdate carries.
type UpdateKind string

// Update kinds.
const (
	UpdateText     UpdateKind = "text"
	UpdateTyping   UpdateKind = "typing"
	UpdateSurface  UpdateKind = "surface"
	UpdateApproval UpdateKind = "approval"
	// UpdateSignIn tells an unlinked person how to link their account.
	UpdateSignIn UpdateKind = "sign_in"
	// UpdateNotice is a notification or a short status line with a link.
	UpdateNotice UpdateKind = "notice"
)

// OutboundUpdate is something to show in a conversation, in no channel's
// format. Every string in it has been redacted.
type OutboundUpdate struct {
	Kind    UpdateKind
	Title   string
	Text    string
	Link    string
	Surface *Surface
	// Approval is set for UpdateApproval.
	Approval *ApprovalView
	// Approvals holds the server's view of each approval an ApprovalCard
	// component in Surface points at. A card whose approval is missing here
	// is drawn without buttons.
	Approvals map[string]ApprovalView
}

// ApprovalView is an approval as one viewer sees it, from the approval
// service: the buttons a renderer draws depend on MayDecide, never on
// anything an agent or a card said.
type ApprovalView struct {
	ID        string
	Title     string
	Summary   string
	Kind      string
	State     string // pending, approved, rejected, superseded
	Requester string
	DecidedBy string
	Reason    string
	Calls     []string
	// MayDecide is true when this viewer may decide it now.
	MayDecide bool
	// ReasonRequired is true when refusing needs a reason (always-ask kinds).
	ReasonRequired bool
	// WaitingOn names the groups that may decide, for a viewer who may not.
	WaitingOn []string
	// Link opens the approval in the web app.
	Link string
}

// Renderer turns an update into a channel's message payload.
type Renderer interface {
	Render(u OutboundUpdate) (json.RawMessage, error)
}

// Transport delivers rendered payloads into a channel's conversations.
// Receiving is the transport's own business (an HTTP endpoint for Teams); it
// hands what it receives to Driver.Dispatch.
type Transport interface {
	Channel() string
	// Post adds a message and returns the channel's id for it.
	Post(ctx context.Context, replyRef json.RawMessage, payload json.RawMessage) (string, error)
	// Replace redraws a message posted earlier.
	Replace(ctx context.Context, replyRef json.RawMessage, messageID string, payload json.RawMessage) error
}

// Channel pairs a transport with the renderer for its format.
type Channel struct {
	Transport Transport
	Renderer  Renderer
}

// WorkItem is a channel message that names a crew, offered to ingestion.
type WorkItem struct {
	Channel         string
	ConversationKey string
	MessageID       string
	PersonID        string
	Text            string
	Mentions        []Mention
	ReplyRef        json.RawMessage
}

// WorkSink receives messages that may be work for a crew (ingestion decides,
// and builds a ledger entry). It must not block: the turn is not waiting on it.
type WorkSink interface {
	Offer(ctx context.Context, item WorkItem) error
}

// NoWork discards everything. It stands in until ingestion is wired.
type NoWork struct{}

// Offer implements WorkSink.
func (NoWork) Offer(context.Context, WorkItem) error { return nil }

// Package teams is the Microsoft Teams channel for the messaging layer: a
// Bot Framework transport (an HTTP endpoint that verifies the Bot
// Framework's signed requests and normalises activities, and a Bot Connector
// client for replies) and an Adaptive Card renderer for Workbench's A2UI
// catalogue (ADR 0015).
package teams

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
)

// ChannelName is the messaging channel this package provides.
const ChannelName = "teams"

// Activity is the part of a Bot Framework activity Workbench reads.
type Activity struct {
	Type         string            `json:"type"`
	ID           string            `json:"id,omitempty"`
	ServiceURL   string            `json:"serviceUrl,omitempty"`
	ChannelID    string            `json:"channelId,omitempty"`
	From         Account           `json:"from"`
	Recipient    Account           `json:"recipient"`
	Conversation Conversation      `json:"conversation"`
	Text         string            `json:"text,omitempty"`
	Entities     []Entity          `json:"entities,omitempty"`
	Value        json.RawMessage   `json:"value,omitempty"`
	ReplyToID    string            `json:"replyToId,omitempty"`
	ChannelData  *ChannelData      `json:"channelData,omitempty"`
	MembersAdded []Account         `json:"membersAdded,omitempty"`
	Attachments  []json.RawMessage `json:"attachments,omitempty"`
}

// Account is a Bot Framework channel account.
type Account struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	AADObjectID string `json:"aadObjectId,omitempty"`
}

// Conversation is a Bot Framework conversation account.
type Conversation struct {
	ID               string `json:"id"`
	ConversationType string `json:"conversationType,omitempty"` // personal, groupChat, channel
	TenantID         string `json:"tenantId,omitempty"`
	IsGroup          bool   `json:"isGroup,omitempty"`
}

// Entity is an activity entity; Workbench reads mentions.
type Entity struct {
	Type      string   `json:"type"`
	Mentioned *Account `json:"mentioned,omitempty"`
	Text      string   `json:"text,omitempty"`
}

// ChannelData is Teams' channel-specific data.
type ChannelData struct {
	Tenant *struct {
		ID string `json:"id"`
	} `json:"tenant,omitempty"`
}

// TenantID is the Entra tenant the activity came from.
func (a Activity) TenantID() string {
	if a.Conversation.TenantID != "" {
		return a.Conversation.TenantID
	}
	if a.ChannelData != nil && a.ChannelData.Tenant != nil {
		return a.ChannelData.Tenant.ID
	}
	return ""
}

// ReplyRef is what the transport keeps to post into a conversation. For a
// channel thread the conversation id carries ";messageid=", which is how
// replies land in the thread.
type ReplyRef struct {
	ServiceURL     string `json:"serviceUrl"`
	ConversationID string `json:"conversationId"`
	TenantID       string `json:"tenantId,omitempty"`
	BotID          string `json:"botId,omitempty"`
}

// DefaultLinkedIssuer is the Entra issuer whose subjects (object ids) a
// Teams user's aadObjectId matches; {tenant} is replaced per activity. It is
// the issuer a person links from the web app (ADR 0004).
const DefaultLinkedIssuer = "https://login.microsoftonline.com/{tenant}/v2.0"

var atTag = regexp.MustCompile(`(?s)<at[^>]*>(.*?)</at>`)
var htmlTag = regexp.MustCompile(`<[^>]+>`)

// Normalise turns a message activity into the messaging layer's form. It
// reports false for activities that are not a person's message (typing,
// installs, reactions) and so start no turn.
func Normalise(a Activity, linkedIssuer string) (messaging.InboundMessage, bool) {
	if a.Type != "message" || a.Conversation.ID == "" || a.ServiceURL == "" {
		return messaging.InboundMessage{}, false
	}
	tenant := a.TenantID()
	if linkedIssuer == "" {
		linkedIssuer = DefaultLinkedIssuer
	}
	ref, _ := json.Marshal(ReplyRef{ServiceURL: a.ServiceURL, ConversationID: a.Conversation.ID, TenantID: tenant, BotID: a.Recipient.ID})
	m := messaging.InboundMessage{
		ID: a.ID,
		Conversation: messaging.ConversationRef{Channel: ChannelName, Key: tenant + "/" + a.Conversation.ID,
			Personal: a.Conversation.ConversationType == "personal" || (a.Conversation.ConversationType == "" && !a.Conversation.IsGroup),
			ReplyRef: ref},
		From: messaging.Identity{Name: a.From.Name},
	}
	if tenant != "" && a.From.AADObjectID != "" {
		m.From.Issuer = strings.ReplaceAll(linkedIssuer, "{tenant}", tenant)
		m.From.Subject = a.From.AADObjectID
	}
	text := a.Text
	botMentioned := false
	for _, e := range a.Entities {
		if e.Type != "mention" || e.Mentioned == nil {
			continue
		}
		isBot := e.Mentioned.ID == a.Recipient.ID
		botMentioned = botMentioned || isBot
		m.Mentions = append(m.Mentions, messaging.Mention{ID: e.Mentioned.ID, Name: e.Mentioned.Name, Bot: isBot})
		if isBot && e.Text != "" {
			text = strings.ReplaceAll(text, e.Text, "")
		}
	}
	text = atTag.ReplaceAllString(text, "@$1")
	text = htmlTag.ReplaceAllString(text, "")
	m.Text = strings.TrimSpace(strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`).Replace(text))
	m.AddressedToBot = m.Conversation.Personal || botMentioned
	m.Action = readAction(a.Value)
	if m.Action != nil {
		m.AddressedToBot = true
	}
	return m, true
}

// Card submission data. Action.Submit merges the card's inputs (the
// "reason" box) into the action's data.
type submitData struct {
	WB          string         `json:"wb"`
	ApprovalID  string         `json:"approvalId"`
	Verdict     string         `json:"verdict"`
	Reason      string         `json:"reason"`
	SurfaceID   string         `json:"surfaceId"`
	ComponentID string         `json:"componentId"`
	Event       string         `json:"event"`
	Context     map[string]any `json:"context"`
}

func readAction(raw json.RawMessage) *messaging.Action {
	if len(raw) == 0 {
		return nil
	}
	var d submitData
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil
	}
	switch d.WB {
	case messaging.ActionDecide:
		if d.ApprovalID == "" || !slices.Contains([]string{"approve", "refuse"}, d.Verdict) {
			return nil
		}
		return &messaging.Action{Kind: messaging.ActionDecide, ApprovalID: d.ApprovalID, Approve: d.Verdict == "approve",
			Reason: strings.TrimSpace(d.Reason)}
	case messaging.ActionComponent:
		if d.SurfaceID == "" || d.Event == "" {
			return nil
		}
		return &messaging.Action{Kind: messaging.ActionComponent, SurfaceID: d.SurfaceID, ComponentID: d.ComponentID,
			Event: d.Event, Context: d.Context}
	}
	return nil
}

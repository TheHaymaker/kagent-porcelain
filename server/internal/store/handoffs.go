package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// States of a session in a work item's chain.
const (
	ChainStarting      = "starting"
	ChainRunning       = "running"
	ChainSucceeded     = "succeeded"
	ChainFailed        = "failed"
	ChainCouldNotStart = "could_not_start"
)

// Handoff is a bot handing a work item on to another bot, or leaving it for
// a person. It is read from the item's routing decisions (rule
// "handoff:<bot>", or "bot:<bot>" with code bot.undecided) and, for the next
// session, the bot runs on the item's thread.
type Handoff struct {
	WorkItemID         string
	FromBot            string
	FromBotDisplayName string
	FromSessionID      string
	// ToBot is empty when the item was left for a person.
	ToBot            string
	ToBotDisplayName string
	ToSessionID      string
	// ToState is the next session's live state (a Chain* state); empty
	// when the item was left for a person.
	ToState       string
	ToError       string
	LeftForPerson bool
	Note          string
	At            time.Time
}

// ChainSession is one bot session that worked on a work item's thread.
type ChainSession struct {
	BotID          string
	Bot            string
	BotDisplayName string
	// SessionID is empty for a start that never got a session.
	SessionID  string
	State      string
	StartedAt  time.Time
	FinishedAt *time.Time
	Error      string
	// HandedOver is the handoff that gave this session the item.
	HandedOver *Handoff
	// Next is what this session did with the item: handed it on, or left
	// it for a person.
	Next *Handoff
	runs []BotRun
}

// SessionChain is the sessions that worked on a work item's thread, oldest
// first, and the handoffs between them.
type SessionChain struct {
	WorkItemID string
	Sessions   []ChainSession
	Handoffs   []Handoff
}

// Find returns the chain's entry for a session, or nil.
func (c SessionChain) Find(sessionID string) *ChainSession {
	if sessionID == "" {
		return nil
	}
	for i := range c.Sessions {
		if c.Sessions[i].SessionID == sessionID {
			return &c.Sessions[i]
		}
	}
	return nil
}

// leftNote is what leaveForPerson's reason says before the bot's own words.
const leftNote = " left it for a person: "

// WorkItemChain derives the chain of bot sessions that worked on an item:
// work_item keeps only the current session, but every start is a bot run
// keyed by the item's thread, and every handoff a routing decision, and
// neither is ever rewritten (a Replay adds rows). Items in the same thread
// share one chain, as they share their sessions.
func (s *Store) WorkItemChain(ctx context.Context, item WorkItem) (SessionChain, error) {
	chain := SessionChain{WorkItemID: item.ID}
	if item.CrewID == "" {
		return chain, nil
	}
	items := []WorkItem{item}
	if item.ThreadKey != "" {
		rows, err := s.pool.Query(ctx, `SELECT `+workItemColumns+` FROM work_item WHERE thread_key = $1 AND crew_id = $2 AND id <> $3`,
			item.ThreadKey, item.CrewID, item.ID)
		if err != nil {
			return chain, err
		}
		more, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkItem, error) { return scanWorkItem(r) })
		if err != nil {
			return chain, err
		}
		items = append(items, more...)
	}
	// A bot run's reference is the item's thread key, or its dedupe key
	// when it has none (bot.Service.StartWork).
	var refs, ids []string
	for _, it := range items {
		ids = append(ids, it.ID)
		for _, r := range []string{it.ThreadKey, it.DedupeKey, it.ID} {
			if r != "" && !slices.Contains(refs, r) {
				refs = append(refs, r)
			}
		}
	}
	names, err := s.crewBotNames(ctx, item.CrewID)
	if err != nil {
		return chain, err
	}
	runs, err := collectBotRuns(s.pool.Query(ctx, `SELECT `+botRunColumns+` FROM bot_run
		WHERE trigger = 'work_item' AND trigger_ref = ANY($1) AND bot_id IN (SELECT id FROM bot WHERE crew_id = $2)
		ORDER BY started_at, id`, refs, item.CrewID))
	if err != nil {
		return chain, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+routingColumns+` FROM routing_decision
		WHERE work_item_id = ANY($1) AND (rule LIKE 'handoff:%' OR (rule LIKE 'bot:%' AND code = 'bot.undecided'))
		ORDER BY decided_at, id`, ids)
	if err != nil {
		return chain, err
	}
	decisions, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoutingDecision, error) { return scanRouting(r) })
	if err != nil {
		return chain, err
	}

	// One entry per session; a start that never got a session is one of
	// its own.
	var sessions []*ChainSession
	bySession := map[string]*ChainSession{}
	byRun := map[string]*ChainSession{}
	for _, r := range runs {
		cs := bySession[r.SessionID]
		if cs == nil || r.SessionID == "" {
			b := names.byID[r.BotID]
			cs = &ChainSession{BotID: r.BotID, Bot: b.Name, BotDisplayName: b.DisplayName, SessionID: r.SessionID, StartedAt: r.StartedAt}
			sessions = append(sessions, cs)
			if r.SessionID != "" {
				bySession[r.SessionID] = cs
			}
		}
		cs.runs = append(cs.runs, r)
		byRun[r.ID] = cs
	}
	for _, cs := range sessions {
		last := cs.runs[len(cs.runs)-1]
		cs.FinishedAt = last.FinishedAt
		cs.State = runState(last)
		if cs.State == ChainCouldNotStart {
			cs.Error = strings.TrimPrefix(last.Summary, RunStartFailed)
		}
	}

	for _, d := range decisions {
		h := &Handoff{WorkItemID: d.WorkItemID, At: d.DecidedAt, Note: d.Reason}
		left := strings.HasPrefix(d.Rule, "bot:")
		h.FromBot = strings.TrimPrefix(strings.TrimPrefix(d.Rule, "handoff:"), "bot:")
		h.FromBotDisplayName = names.display(h.FromBot)
		if left {
			h.LeftForPerson = true
			if _, note, ok := strings.Cut(d.Reason, leftNote); ok {
				h.Note = note
			}
		}
		from := sessionOf(runs, byRun, h.FromBot, names, func(r BotRun) bool { return r.SessionID != "" && !r.StartedAt.After(d.DecidedAt) }, true)
		if from == nil {
			from = sessionOf(runs, byRun, h.FromBot, names, func(r BotRun) bool { return r.SessionID != "" }, true)
		}
		if from != nil {
			h.FromSessionID = from.SessionID
		}
		var to *ChainSession
		if !left {
			h.ToBot = d.Bot
			h.ToBotDisplayName = names.display(d.Bot)
			to = sessionOf(runs, byRun, d.Bot, names, func(r BotRun) bool { return !r.StartedAt.Before(d.DecidedAt) }, false)
			if to == nil {
				// Not started yet, or refused before a run was recorded.
				to = &ChainSession{BotID: names.idOf(d.Bot), Bot: d.Bot, BotDisplayName: h.ToBotDisplayName, StartedAt: d.DecidedAt,
					State: ChainStarting}
				for _, it := range items {
					if it.ID == d.WorkItemID && it.Bot == d.Bot && it.Status == WorkFailed {
						to.State, to.Error = ChainCouldNotStart, it.LastError
					}
				}
				sessions = append(sessions, to)
			}
			h.ToSessionID, h.ToState, h.ToError = to.SessionID, to.State, to.Error
		}
		chain.Handoffs = append(chain.Handoffs, *h)
		if from != nil {
			from.Next = h
		}
		if to != nil && to.HandedOver == nil {
			to.HandedOver = h
		}
	}
	slices.SortStableFunc(sessions, func(a, b *ChainSession) int { return a.StartedAt.Compare(b.StartedAt) })
	for _, cs := range sessions {
		c := *cs
		c.runs = nil
		if c.HandedOver != nil {
			h := *c.HandedOver
			c.HandedOver = &h
		}
		if c.Next != nil {
			h := *c.Next
			c.Next = &h
		}
		chain.Sessions = append(chain.Sessions, c)
	}
	return chain, nil
}

// sessionOf returns the session of the bot's latest (or, with latest
// false, earliest) run that ok accepts.
func sessionOf(runs []BotRun, byRun map[string]*ChainSession, bot string, names crewBots, ok func(BotRun) bool, latest bool) *ChainSession {
	var found *ChainSession
	for _, r := range runs {
		if names.byID[r.BotID].Name != bot || !ok(r) {
			continue
		}
		found = byRun[r.ID]
		if !latest {
			return found
		}
	}
	return found
}

func runState(r BotRun) string {
	switch {
	case r.SessionID == "" && r.Outcome == RunRunning:
		return ChainStarting
	case r.SessionID == "":
		return ChainCouldNotStart
	case r.Outcome == RunRunning:
		return ChainRunning
	case r.Outcome == RunSucceeded:
		return ChainSucceeded
	}
	return ChainFailed
}

type botName struct{ ID, Name, DisplayName string }

type crewBots struct {
	byID   map[string]botName
	byName map[string]botName
}

func (c crewBots) display(name string) string { return cmp.Or(c.byName[name].DisplayName, name) }
func (c crewBots) idOf(name string) string    { return c.byName[name].ID }

// crewBotNames reads a crew's bots' names, retired ones too: a chain may
// name a bot retired since. A working bot wins a name over a retired one.
func (s *Store) crewBotNames(ctx context.Context, crewID string) (crewBots, error) {
	out := crewBots{byID: map[string]botName{}, byName: map[string]botName{}}
	rows, err := s.pool.Query(ctx, `SELECT id, name, display_name FROM bot WHERE crew_id = $1 ORDER BY (status = 'retired') DESC, created_at`, crewID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var b botName
		if err := rows.Scan(&b.ID, &b.Name, &b.DisplayName); err != nil {
			return out, err
		}
		out.byID[b.ID] = b
		out.byName[b.Name] = b
	}
	return out, rows.Err()
}

// SessionWorkItem returns the work item a bot session worked on, and its
// chain. ErrNotFound when the session was not a bot's run on a work item.
// After a handoff the item's own session_id names the next session, so the
// item is found by the session's bot run: its thread, in its bot's crew.
func (s *Store) SessionWorkItem(ctx context.Context, sessionID string) (WorkItem, SessionChain, error) {
	if sessionID == "" {
		return WorkItem{}, SessionChain{}, ErrNotFound
	}
	if it, err := s.WorkItemForSession(ctx, sessionID); err == nil && it.CrewID != "" {
		chain, err := s.WorkItemChain(ctx, it)
		return it, chain, err
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return WorkItem{}, SessionChain{}, err
	}
	run, err := scanBotRun(s.pool.QueryRow(ctx, `SELECT `+botRunColumns+` FROM bot_run WHERE session_id = $1 AND trigger = 'work_item'
		ORDER BY started_at DESC LIMIT 1`, sessionID))
	if err != nil {
		return WorkItem{}, SessionChain{}, err
	}
	b, err := s.GetBot(ctx, run.BotID)
	if err != nil {
		return WorkItem{}, SessionChain{}, err
	}
	// The item this bot handed on or left, else the thread's latest.
	it, err := scanWorkItem(s.pool.QueryRow(ctx, `SELECT `+workItemColumns+` FROM work_item w
		WHERE crew_id = $1 AND (thread_key = $2 OR dedupe_key = $2 OR id = $2)
		ORDER BY EXISTS (SELECT 1 FROM routing_decision d WHERE d.work_item_id = w.id AND d.rule IN ($3, $4)) DESC, received_at DESC, id DESC
		LIMIT 1`, b.CrewID, run.TriggerRef, "handoff:"+b.Name, "bot:"+b.Name))
	if err != nil {
		return WorkItem{}, SessionChain{}, err
	}
	chain, err := s.WorkItemChain(ctx, it)
	return it, chain, err
}

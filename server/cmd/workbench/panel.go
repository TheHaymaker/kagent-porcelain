package main

import (
	"cmp"
	"context"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// panelPoster posts the Review panel's comment on its merge request,
// signed with the panel's bot, its crew and the person who asked; write-back
// adds Workbench's footer, so the comment wakes no bot.
func panelPoster(db *store.Store, w *writeback.Writer) func(context.Context, store.WorkItem, string, string, string) (string, error) {
	return func(ctx context.Context, item store.WorkItem, bot, requesterID, body string) (string, error) {
		name := ""
		if p, err := db.GetPerson(ctx, requesterID); err == nil {
			name = cmp.Or(p.DisplayName, p.Email)
		}
		msg := writeback.ForWorkItem(item, body, name)
		msg.By.Bot, msg.By.PersonID = bot, requesterID
		if b, err := db.FindBot(ctx, item.CrewID, bot); err == nil {
			msg.By.Bot, msg.By.BotID = cmp.Or(b.DisplayName, b.Name), b.ID
		}
		if c, err := db.GetCrew(ctx, item.CrewID); err == nil {
			msg.By.Crew = c.Slug
		}
		return w.Write(ctx, msg)
	}
}

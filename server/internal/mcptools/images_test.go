package mcptools

import (
	"context"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/images"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type paintMaker struct {
	calls int
	err   error
}

func (p *paintMaker) Make(context.Context, string, string) (images.Image, error) {
	p.calls++
	if p.err != nil {
		return images.Image{}, p.err
	}
	return images.Image{Data: []byte("\x89PNG\r\n\x1a\nimage"), ContentType: "image/png"}, nil
}

func TestDesignMakeImage(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	maker := &paintMaker{}
	rec := &audit.Memory{}
	tools.Audit = rec
	args := map[string]any{"prompt": "A sign-up form with one field per line"}

	// Until images are configured, the tool is served and refuses.
	off := connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx1", CreatorID: "maya"})
	if out, isErr := call(t, off, ToolDesignMakeImage, args); !isErr || !strings.Contains(out["error"].(string), "isn't turned on") {
		t.Fatalf("off: %v", out)
	}

	tools.Images = &images.Service{Store: s, Maker: maker, Model: "gemini-nano-banana-3", PriceMicros: 34000,
		Agents: []string{"kagent/workbench-designer", "kagent/workbench-concierge"}}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}, Approvals: svc, Sessions: oneSession{}}
	tools.Bots = bots
	for _, ws := range []store.WatchedSession{{SessionID: "ctx1", RequesterID: "maya", Agent: "kagent/workbench-concierge"},
		{SessionID: "ctx2", RequesterID: "maya", Agent: "kagent/wb-builder"}} {
		if err := s.WatchSession(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}

	// The Designer, answering inside the Concierge's conversation, makes one.
	cs := connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx1", CreatorID: "maya"})
	out, isErr := call(t, cs, ToolDesignMakeImage, args)
	if isErr || out["mediaType"] != "image/png" || out["costUsd"] != 0.034 || out["imageId"] == "" {
		t.Fatalf("make: %v", out)
	}
	img, err := tools.Images.Get(ctx, "maya", out["imageId"].(string))
	if err != nil || img.SessionID != "ctx1" || img.Agent != "kagent/workbench-concierge" || img.Prompt != args["prompt"] {
		t.Fatalf("stored %+v %v", img, err)
	}
	if len(rec.Events) != 1 || rec.Events[0].Detail["imageId"] != img.ID || rec.Events[0].OnBehalfOfID != "maya" {
		t.Fatalf("audit %+v", rec.Events)
	}

	// Another agent's conversation, or no runtime at all, makes none.
	other := connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx2", CreatorID: "maya"})
	if out, isErr := call(t, other, ToolDesignMakeImage, args); !isErr || !strings.Contains(out["error"].(string), "only Workbench's platform Designer") {
		t.Fatalf("builder: %v", out)
	}
	person := connect(t, tools, identity.Caller{ID: "maya"})
	if _, isErr := call(t, person, ToolDesignMakeImage, args); !isErr {
		t.Fatal("a person called the agent tool")
	}

	// A bot never makes one, even on an allowed agent.
	owner := bot.Person{ID: "alice"}
	b, err := bots.Create(ctx, owner, "crew_pilot", bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot,
		Metadata: bot.Metadata{Name: "painter"}, Spec: bot.Spec{Goal: "Draw things", Agent: "kagent/workbench-designer",
			ToolGrants: []store.ToolGrant{{Server: "workbench-api", Tools: []string{"bot_milestone"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}
	sid, err := bots.StartOrResume(ctx, "painter", "crew_pilot", bot.WorkItemRef{Source: "jira", ExternalID: "OPS-2", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	botCS := connect(t, tools, identity.Caller{ID: "runtime:" + sid, RuntimeSessionID: sid, CreatorID: "alice"})
	if _, isErr := call(t, botCS, ToolDesignMakeImage, args); !isErr {
		t.Fatal("a bot made an image")
	}
	// Nor may a bot be given the tool.
	if !bot.Forbidden(ToolDesignMakeImage) {
		t.Fatal("design_make_image is not forbidden to bots")
	}

	// Once the month's budget is spent, the agent is told to say so.
	// (connect sets the caller for every session, so connect again.)
	cs = connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx1", CreatorID: "maya"})
	maker.err = images.ErrBudgetSpent
	if out, isErr := call(t, cs, ToolDesignMakeImage, args); !isErr || !strings.Contains(out["error"].(string), "budget is spent") {
		t.Fatalf("spent: %v", out)
	}
	if maker.calls != 2 {
		t.Fatalf("gateway asked %d times", maker.calls)
	}
}

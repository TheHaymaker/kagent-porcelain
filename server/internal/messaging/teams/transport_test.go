package teams

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/jwa"
	"github.com/lestrrat-go/jwx/jwk"
	"github.com/lestrrat-go/jwx/jwt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
)

const (
	appID      = "11111111-2222-3333-4444-555555555555"
	serviceURL = "https://smba.trafficmanager.net/emea/"
	tenant     = "tenant-1"
)

// botFramework is a fake Bot Framework signer with its published keys.
type botFramework struct {
	priv jwk.Key
	keys jwk.Set
}

func newBotFramework(t *testing.T, endorsements ...string) botFramework {
	t.Helper()
	raw, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := jwk.New(raw)
	_ = priv.Set(jwk.KeyIDKey, "bf-key-1")
	pub, _ := jwk.New(raw.Public())
	_ = pub.Set(jwk.KeyIDKey, "bf-key-1")
	if len(endorsements) > 0 {
		_ = pub.Set("endorsements", endorsements)
	}
	set := jwk.NewSet()
	set.Add(pub)
	return botFramework{priv: priv, keys: set}
}

type claims struct {
	iss, aud, service string
	exp               time.Time
	alg               jwa.SignatureAlgorithm
}

func (b botFramework) token(t *testing.T, c claims) string {
	t.Helper()
	tok := jwt.New()
	_ = tok.Set(jwt.IssuerKey, c.iss)
	_ = tok.Set(jwt.AudienceKey, c.aud)
	_ = tok.Set(jwt.ExpirationKey, c.exp)
	_ = tok.Set(jwt.IssuedAtKey, time.Now().Add(-time.Minute))
	_ = tok.Set("serviceurl", c.service)
	alg := c.alg
	if alg == "" {
		alg = jwa.RS256
	}
	var key any = b.priv
	if alg == jwa.HS256 {
		key = []byte("a shared secret that is long enough")
	}
	signed, err := jwt.Sign(tok, alg, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func good() claims {
	return claims{iss: DefaultIssuer, aud: appID, service: serviceURL, exp: time.Now().Add(time.Hour)}
}

func activity() Activity {
	return Activity{Type: "message", ID: "act-1", ServiceURL: serviceURL, ChannelID: "msteams",
		From:         Account{ID: "29:user", Name: "Alice", AADObjectID: "oid-alice"},
		Recipient:    Account{ID: "28:" + appID, Name: "Workbench"},
		Conversation: Conversation{ID: "a:personal-chat", ConversationType: "personal", TenantID: tenant},
		Text:         "build me an app"}
}

func TestVerifierChecksTheBotFrameworkRules(t *testing.T) {
	bf := newBotFramework(t, "msteams")
	v := &Verifier{AppID: appID, Keys: StaticKeys{bf.keys}}
	ctx := context.Background()
	if err := v.Verify(ctx, "Bearer "+bf.token(t, good()), activity()); err != nil {
		t.Fatalf("a valid request was refused: %v", err)
	}
	bad := map[string]func() (string, Activity){
		"no token":       func() (string, Activity) { return "", activity() },
		"wrong audience": func() (string, Activity) { c := good(); c.aud = "someone-else"; return bf.token(t, c), activity() },
		"wrong issuer": func() (string, Activity) {
			c := good()
			c.iss = "https://evil.example.com"
			return bf.token(t, c), activity()
		},
		"expired": func() (string, Activity) {
			c := good()
			c.exp = time.Now().Add(-time.Hour)
			return bf.token(t, c), activity()
		},
		"hmac algorithm": func() (string, Activity) { c := good(); c.alg = jwa.HS256; return bf.token(t, c), activity() },
		"replayed to another service url": func() (string, Activity) {
			a := activity()
			a.ServiceURL = "https://attacker.example.com/"
			return bf.token(t, good()), a
		},
		"key not endorsed for channel": func() (string, Activity) {
			a := activity()
			a.ChannelID = "webchat"
			return bf.token(t, good()), a
		},
		"someone else's key": func() (string, Activity) {
			other := newBotFramework(t)
			return other.token(t, good()), activity()
		},
	}
	for name, mk := range bad {
		tok, a := mk()
		header := ""
		if tok != "" {
			header = "Bearer " + tok
		}
		if err := v.Verify(ctx, header, a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOpenIDKeysDiscoversJWKS(t *testing.T) {
	bf := newBotFramework(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openid":
			_ = json.NewEncoder(w).Encode(map[string]string{"jwks_uri": srv.URL + "/keys"})
		case "/keys":
			_ = json.NewEncoder(w).Encode(bf.keys)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	keys := NewOpenIDKeys(ctx, srv.URL+"/openid", srv.Client())
	set, err := keys.Keys(ctx)
	if err != nil || set.Len() != 1 {
		t.Fatalf("%v %v", set, err)
	}
}

type recorder struct {
	mu  sync.Mutex
	got []messaging.InboundMessage
}

func (r *recorder) Dispatch(m messaging.InboundMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, m)
}

func post(t *testing.T, h http.Handler, token string, a Activity) int {
	t.Helper()
	body, _ := json.Marshal(a)
	req := httptest.NewRequest(http.MethodPost, MessagesPath, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestEndpointVerifiesAndNormalises(t *testing.T) {
	bf := newBotFramework(t, "msteams")
	rec := &recorder{}
	tr := &Transport{Verifier: &Verifier{AppID: appID, Keys: StaticKeys{bf.keys}}, Connector: &FakeConnector{}, Driver: rec,
		Tenants: []string{tenant}}
	if code := post(t, tr, "", activity()); code != http.StatusUnauthorized {
		t.Fatalf("unsigned request: %d", code)
	}
	if code := post(t, tr, bf.token(t, good()), activity()); code != http.StatusOK {
		t.Fatalf("signed request: %d", code)
	}
	other := activity()
	other.Conversation.TenantID = "tenant-2"
	if code := post(t, tr, bf.token(t, good()), other); code != http.StatusOK {
		t.Fatalf("other tenant: %d", code)
	}
	if len(rec.got) != 1 {
		t.Fatalf("only the allowed tenant's message is dispatched: %d", len(rec.got))
	}
	m := rec.got[0]
	if m.From.Issuer != "https://login.microsoftonline.com/tenant-1/v2.0" || m.From.Subject != "oid-alice" {
		t.Fatalf("identity %+v", m.From)
	}
	if !m.Conversation.Personal || !m.AddressedToBot || m.Text != "build me an app" || m.Conversation.Key != "tenant-1/a:personal-chat" {
		t.Fatalf("message %+v", m)
	}
}

func TestNormaliseChannelMentionsAndCardSubmit(t *testing.T) {
	a := activity()
	a.Conversation = Conversation{ID: "19:abc@thread.tacv2;messageid=1700", ConversationType: "channel", TenantID: tenant, IsGroup: true}
	a.Text = "<at>Workbench</at> ask <at>Payments Crew</at> to look at INC-42"
	a.Entities = []Entity{
		{Type: "mention", Mentioned: &Account{ID: "28:" + appID, Name: "Workbench"}, Text: "<at>Workbench</at>"},
		{Type: "mention", Mentioned: &Account{ID: "28:crew-payments", Name: "Payments Crew"}, Text: "<at>Payments Crew</at>"},
	}
	m, ok := Normalise(a, "")
	if !ok || m.Conversation.Personal || !m.AddressedToBot {
		t.Fatalf("%+v", m)
	}
	if m.Text != "ask @Payments Crew to look at INC-42" {
		t.Fatalf("text %q", m.Text)
	}
	if len(m.Mentions) != 2 || !m.Mentions[0].Bot || m.Mentions[1].Bot {
		t.Fatalf("mentions %+v", m.Mentions)
	}
	var ref ReplyRef
	_ = json.Unmarshal(m.Conversation.ReplyRef, &ref)
	if ref.ConversationID != a.Conversation.ID || ref.ServiceURL != serviceURL {
		t.Fatalf("replies must go to the thread: %+v", ref)
	}

	// Not addressed to the bot in a channel: no turn, but still normalised
	// (ingestion may want it).
	a.Entities, a.Text = nil, "just chatting"
	if m, _ := Normalise(a, ""); m.AddressedToBot {
		t.Fatal("a channel message without a mention is not for the bot")
	}

	sub := activity()
	sub.Text = ""
	sub.Value = json.RawMessage(`{"wb":"approval.decide","approvalId":"apr_1","verdict":"refuse","reason":" too risky ","approverGroups":["me"]}`)
	m, _ = Normalise(sub, "")
	if m.Action == nil || m.Action.Kind != messaging.ActionDecide || m.Action.Approve || m.Action.Reason != "too risky" || m.Action.ApprovalID != "apr_1" {
		t.Fatalf("action %+v", m.Action)
	}
	sub.Value = json.RawMessage(`{"wb":"approval.decide","approvalId":"apr_1","verdict":"maybe"}`)
	if m, _ := Normalise(sub, ""); m.Action != nil {
		t.Fatal("an unknown verdict is not an action")
	}
	typing := activity()
	typing.Type = "typing"
	if _, ok := Normalise(typing, ""); ok {
		t.Fatal("typing is not a message")
	}
}

func TestTransportPostsThroughTheConnector(t *testing.T) {
	fc := &FakeConnector{}
	tr := &Transport{Connector: fc}
	ref, _ := json.Marshal(ReplyRef{ServiceURL: serviceURL, ConversationID: "a:chat"})
	id, err := tr.Post(context.Background(), ref, json.RawMessage(`{"type":"message","text":"hi"}`))
	if err != nil || id == "" {
		t.Fatal(err)
	}
	if err := tr.Replace(context.Background(), ref, id, json.RawMessage(`{"type":"message","text":"hi!"}`)); err != nil {
		t.Fatal(err)
	}
	got := fc.Activities()
	if len(got) != 2 || !got[1].Update || got[1].ActivityID != id || got[0].ConversationID != "a:chat" {
		t.Fatalf("%+v", got)
	}
	if _, err := tr.Post(context.Background(), json.RawMessage(`{}`), nil); err == nil {
		t.Fatal("an incomplete reference must be refused")
	}
}

func TestRESTConnector(t *testing.T) {
	var gotPath, gotMethod string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.EscapedPath(), r.Method
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"text":"hi"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"id":"1700000000"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := &RESTConnector{Client: srv.Client(), ServiceHosts: []string{u.Hostname()}}
	id, err := c.Send(context.Background(), srv.URL+"/emea/", "19:abc@thread.tacv2;messageid=1", json.RawMessage(`{"text":"hi"}`))
	if err != nil || id != "1700000000" {
		t.Fatalf("%q %v", id, err)
	}
	if gotMethod != http.MethodPost || !strings.HasPrefix(gotPath, "/emea/v3/conversations/19:abc@thread.tacv2%3Bmessageid=1/activities") {
		t.Fatalf("%s %s", gotMethod, gotPath)
	}
	if err := c.Update(context.Background(), srv.URL, "a:chat", "17", json.RawMessage(`{"text":"hi"}`)); err != nil || gotMethod != http.MethodPut {
		t.Fatalf("%v %s", err, gotMethod)
	}
	// The bot's token never goes to a host outside the allow-list, nor over http.
	strict := &RESTConnector{Client: srv.Client()}
	if _, err := strict.Send(context.Background(), srv.URL, "a:chat", nil); err == nil {
		t.Fatal("a service host outside the defaults must be refused")
	}
	if _, err := c.Send(context.Background(), "http://"+u.Host, "a:chat", nil); err == nil {
		t.Fatal("plain http must be refused")
	}
	if _, err := (&RESTConnector{}).endpoint("https://evil.botframework.com.attacker.net/", "c", ""); err == nil {
		t.Fatal("a lookalike host must be refused")
	}
	if _, err := (&RESTConnector{}).endpoint("https://smba.trafficmanager.net/amer/", "c", ""); err != nil {
		t.Fatal(err)
	}
}

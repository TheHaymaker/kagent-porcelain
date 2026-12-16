package setupbrowser

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// InputEvent is one mouse, wheel, key or text event from the person's
// panel. Coordinates are CSS pixels of the viewport the frame shows.
// Input is never logged or kept.
type InputEvent struct {
	Kind      string  `json:"kind"`           // mouse, wheel, key or text
	Type      string  `json:"type,omitempty"` // mouse: down, up, move; key: down, up
	X         float64 `json:"x,omitempty"`
	Y         float64 `json:"y,omitempty"`
	Button    string  `json:"button,omitempty"` // left, middle, right
	Clicks    int     `json:"clicks,omitempty"`
	DeltaX    float64 `json:"dx,omitempty"`
	DeltaY    float64 `json:"dy,omitempty"`
	Key       string  `json:"key,omitempty"`
	Code      string  `json:"code,omitempty"`
	KeyCode   int     `json:"key_code,omitempty"`
	Text      string  `json:"text,omitempty"`
	Modifiers int     `json:"modifiers,omitempty"` // Alt=1, Ctrl=2, Meta=4, Shift=8
}

// MaxInputText bounds one text event (a paste).
const MaxInputText = 4096

// Validate checks the event against the viewport.
func (e InputEvent) Validate(width, height int) error {
	if e.Modifiers < 0 || e.Modifiers > 15 {
		return errors.New("modifiers out of range")
	}
	inView := func() error {
		if e.X < 0 || e.Y < 0 || e.X > float64(width) || e.Y > float64(height) {
			return errors.New("the point is outside the page")
		}
		return nil
	}
	switch e.Kind {
	case "mouse":
		switch e.Type {
		case "down", "up", "move":
		default:
			return fmt.Errorf("unknown mouse event %q", e.Type)
		}
		switch e.Button {
		case "", "left", "middle", "right":
		default:
			return fmt.Errorf("unknown button %q", e.Button)
		}
		if e.Clicks < 0 || e.Clicks > 3 {
			return errors.New("clicks out of range")
		}
		return inView()
	case "wheel":
		if e.DeltaX < -5000 || e.DeltaX > 5000 || e.DeltaY < -5000 || e.DeltaY > 5000 {
			return errors.New("scroll out of range")
		}
		return inView()
	case "key":
		if e.Type != "down" && e.Type != "up" {
			return fmt.Errorf("unknown key event %q", e.Type)
		}
		if len(e.Key) > 32 || len(e.Code) > 32 || utf8.RuneCountInString(e.Text) > 4 || e.KeyCode < 0 || e.KeyCode > 255 {
			return errors.New("key out of range")
		}
		return nil
	case "text":
		if e.Text == "" || len(e.Text) > MaxInputText || !utf8.ValidString(e.Text) {
			return errors.New("text must be 1 to 4096 bytes of UTF-8")
		}
		return nil
	}
	return fmt.Errorf("unknown input kind %q", e.Kind)
}

// Input passes one event from the person to the page. It fails with
// ErrNotYourTurn unless the person has control.
func (b *Browser) Input(ctx context.Context, e InputEvent) error {
	if err := e.Validate(b.cfg.Width, b.cfg.Height); err != nil {
		return err
	}
	if b.State().Driver != DriverPerson {
		return ErrNotYourTurn
	}
	select {
	case <-b.done:
		return ErrClosed
	default:
	}
	b.touch()
	bctx, cancel := b.stepCtx(ctx)
	defer cancel()
	switch e.Kind {
	case "mouse":
		t := map[string]input.DispatchMouseEventType{"down": input.DispatchMouseEventTypeMousePressed,
			"up": input.DispatchMouseEventTypeMouseReleased, "move": input.DispatchMouseEventTypeMouseMoved}[e.Type]
		btn := input.MouseButton(e.Button)
		if btn == "" {
			btn = input.MouseButtonNone
		}
		p := input.DispatchMouseEventParams{Type: t, X: e.X, Y: e.Y, Button: btn, ClickCount: int64(e.Clicks), Modifiers: int64(e.Modifiers)}
		if e.Type != "move" && btn != input.MouseButtonNone {
			p.Buttons = map[input.MouseButton]int64{input.MouseButtonLeft: 1, input.MouseButtonRight: 2, input.MouseButtonMiddle: 4}[btn]
			if e.Type == "up" {
				p.Buttons = 0
			}
		}
		_, err := chromedp.Call(bctx, input.DispatchMouseEvent, p)
		return err
	case "wheel":
		_, err := chromedp.Call(bctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMouseWheel, X: e.X, Y: e.Y, DeltaX: e.DeltaX, DeltaY: e.DeltaY, Modifiers: int64(e.Modifiers)})
		return err
	case "key":
		p := input.DispatchKeyEventParams{Key: e.Key, Code: e.Code, WindowsVirtualKeyCode: int64(e.KeyCode),
			NativeVirtualKeyCode: int64(e.KeyCode), Modifiers: int64(e.Modifiers)}
		switch {
		case e.Type == "up":
			p.Type = input.DispatchKeyEventTypeKeyUp
		case e.Text != "" && e.Modifiers&(2|4) == 0: // printable, no Ctrl or Meta
			p.Type, p.Text, p.UnmodifiedText = input.DispatchKeyEventTypeKeyDown, e.Text, e.Text
		default:
			p.Type = input.DispatchKeyEventTypeRawKeyDown
		}
		_, err := chromedp.Call(bctx, input.DispatchKeyEvent, p)
		return err
	case "text":
		_, err := chromedp.Call(bctx, input.InsertText, input.InsertTextParams{Text: e.Text})
		return err
	}
	return nil
}

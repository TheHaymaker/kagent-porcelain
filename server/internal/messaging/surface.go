package messaging

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Surface is the current state of one A2UI surface, built up from the
// messages an agent sent: its components by id and its data model. Every
// channel renderer draws from this, so none of them re-implements A2UI.
type Surface struct {
	ID         string
	Components map[string]map[string]any
	// Order lists component ids as they first arrived.
	Order   []string
	Data    map[string]any
	Deleted bool
}

// NewSurface returns an empty surface.
func NewSurface(id string) *Surface {
	return &Surface{ID: id, Components: map[string]map[string]any{}, Data: map[string]any{}}
}

// SurfaceIDOf returns the surface a message addresses.
func SurfaceIDOf(msg map[string]any) string {
	for _, k := range []string{"createSurface", "updateComponents", "updateDataModel", "deleteSurface"} {
		if body, ok := msg[k].(map[string]any); ok {
			id, _ := body["surfaceId"].(string)
			return id
		}
	}
	return ""
}

// Apply folds one A2UI message into the surface.
func (s *Surface) Apply(msg map[string]any) {
	if body, ok := msg["createSurface"].(map[string]any); ok {
		s.addComponents(body["components"])
	}
	if body, ok := msg["updateComponents"].(map[string]any); ok {
		s.addComponents(body["components"])
	}
	if body, ok := msg["updateDataModel"].(map[string]any); ok {
		path, _ := body["path"].(string)
		s.setData(path, body["value"])
	}
	if _, ok := msg["deleteSurface"]; ok {
		s.Deleted = true
	}
}

func (s *Surface) addComponents(raw any) {
	list, _ := raw.([]any)
	for _, item := range list {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := c["id"].(string)
		if id == "" {
			continue
		}
		if _, seen := s.Components[id]; !seen {
			s.Order = append(s.Order, id)
		}
		s.Components[id] = c
	}
}

// setData writes value at a JSON pointer; "" or "/" replaces the model.
func (s *Surface) setData(path string, value any) {
	tokens := pointerTokens(path)
	if len(tokens) == 0 {
		if m, ok := value.(map[string]any); ok {
			s.Data = m
		}
		return
	}
	cur := s.Data
	for _, t := range tokens[:len(tokens)-1] {
		next, ok := cur[t].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[t] = next
		}
		cur = next
	}
	cur[tokens[len(tokens)-1]] = value
}

func pointerTokens(path string) []string {
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		return nil
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
	}
	return parts
}

// Lookup reads a JSON pointer from the data model.
func (s *Surface) Lookup(path string) (any, bool) {
	var cur any = s.Data
	for _, t := range pointerTokens(path) {
		switch x := cur.(type) {
		case map[string]any:
			v, ok := x[t]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(t)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			cur = x[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// Value resolves a property that may be a literal or a {"path": ...} binding.
func (s *Surface) Value(v any) any {
	if m, ok := v.(map[string]any); ok && len(m) == 1 {
		if p, ok := m["path"].(string); ok {
			out, _ := s.Lookup(p)
			return out
		}
	}
	return v
}

// String resolves a property to text.
func (s *Surface) String(v any) string {
	switch x := s.Value(v).(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

// Number resolves a property to a number.
func (s *Surface) Number(v any) (float64, bool) {
	switch x := s.Value(v).(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

// Root returns the component to draw from: "root" if there is one, else the
// first component no other component contains.
func (s *Surface) Root() string {
	if _, ok := s.Components["root"]; ok {
		return "root"
	}
	children := map[string]bool{}
	for _, c := range s.Components {
		for _, id := range ChildIDs(c) {
			children[id] = true
		}
	}
	for _, id := range s.Order {
		if !children[id] {
			return id
		}
	}
	return ""
}

// ChildIDs lists the components a component contains.
func ChildIDs(c map[string]any) []string {
	var out []string
	if list, ok := c["children"].([]any); ok {
		for _, v := range list {
			if id, ok := v.(string); ok {
				out = append(out, id)
			}
		}
	}
	if id, ok := c["child"].(string); ok {
		out = append(out, id)
	}
	return out
}

// ApprovalIDs lists the approvals the surface's ApprovalCards point at.
func (s *Surface) ApprovalIDs() []string {
	var out []string
	for _, id := range s.Order {
		c := s.Components[id]
		if c["component"] == "ApprovalCard" {
			if a, ok := c["approvalId"].(string); ok && a != "" && !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// Redacted returns a copy with credentials removed from every string.
func (s *Surface) Redacted() (*Surface, int) {
	out := &Surface{ID: s.ID, Order: slices.Clone(s.Order), Components: map[string]map[string]any{}, Deleted: s.Deleted}
	total := 0
	for id, c := range s.Components {
		r, n := RedactValue(c)
		out.Components[id] = r.(map[string]any)
		total += n
	}
	d, n := RedactValue(s.Data)
	out.Data, _ = d.(map[string]any)
	if out.Data == nil {
		out.Data = map[string]any{}
	}
	return out, total + n
}

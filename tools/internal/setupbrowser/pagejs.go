package setupbrowser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// jsonRaw carries a page script's result to its Go type.
type jsonRaw struct{ v any }

func (j jsonRaw) decode(out any) error {
	b, err := json.Marshal(j.v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func remarshal(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return errors.New("bad recipe params")
	}
	return nil
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// Kinds of element findJS looks for.
const (
	fieldByLabel   = "field"    // input, textarea or select, by its label
	controlByText  = "control"  // button or link, by its text
	checkboxByVal  = "checkbox" // checkbox, by its value or its label
	checkboxByText = "checklabel"
)

// findJS marks the element a person would mean with data-wb-t and says
// what it is. Exact names win over partial ones; hidden fields and
// controls are skipped, but not checkboxes, which pages often hide behind
// their label.
const findJS = `(function(kind, want, tag) {
  const norm = s => (s || '').replace(/\s+/g, ' ').trim().toLowerCase();
  const visible = el => { const r = el.getBoundingClientRect(); const st = getComputedStyle(el);
    return r.width > 0 && r.height > 0 && st.visibility !== 'hidden' && st.display !== 'none'; };
  const labels = el => {
    const parts = [el.getAttribute('aria-label'), el.getAttribute('placeholder'), el.getAttribute('name')];
    if (el.labels) for (const l of el.labels) parts.unshift(l.innerText);
    const by = el.getAttribute('aria-labelledby');
    if (by) for (const id of by.split(/\s+/)) { const n = document.getElementById(id); if (n) parts.unshift(n.innerText); }
    const wrap = el.closest('label'); if (wrap) parts.unshift(wrap.innerText);
    return parts.map(norm).filter(Boolean);
  };
  want = norm(want);
  let q, names, needVisible = true;
  switch (kind) {
  case 'field': q = 'input:not([type=hidden]):not([type=checkbox]):not([type=radio]), textarea, select'; names = labels; break;
  case 'control': q = 'a, button, [role=button], input[type=submit], input[type=button]';
    names = el => [norm(el.innerText || el.value || el.getAttribute('aria-label'))]; break;
  case 'checkbox': q = 'input[type=checkbox]'; needVisible = false; names = el => [norm(el.value)].concat(labels(el).map(s => s.split(' ')[0])); break;
  case 'checklabel': q = 'input[type=checkbox]'; needVisible = false; names = labels; break;
  default: return {found: false};
  }
  let el = null, partial = null;
  for (const c of document.querySelectorAll(q)) {
    if (needVisible && !visible(c)) continue;
    const ns = names(c);
    if (ns.includes(want)) { el = c; break; }
    if (!partial && ns.some(n => n.startsWith(want))) partial = c;
  }
  el = el || partial;
  if (!el) return {found: false};
  el.setAttribute('data-wb-t', tag);
  el.scrollIntoView({block: 'center'});
  return {found: true, tag: el.tagName.toLowerCase(), checked: !!el.checked};
})`

type found struct {
	Found   bool   `json:"found"`
	Tag     string `json:"tag"`
	Checked bool   `json:"checked"`
}

var tagSeq atomic.Int64

// find marks an element and returns a CSS selector for it, polling briefly
// because pages render forms just after load.
func (r *Runner) find(ctx context.Context, kind, want string) (found, string, error) {
	tag := fmt.Sprintf("t%d", tagSeq.Add(1))
	expr := fmt.Sprintf("%s(%s, %s, %s)", findJS, jsString(kind), jsString(want), jsString(tag))
	var f found
	for i := 0; i < 20; i++ {
		if err := r.P.AgentTurn(ctx); err != nil {
			return f, "", err
		}
		if err := r.P.eval(ctx, expr, &f); err == nil && f.Found {
			return f, `[data-wb-t="` + tag + `"]`, nil
		}
		if err := sleep(ctx, 250*time.Millisecond); err != nil {
			return f, "", err
		}
	}
	return f, "", fmt.Errorf("could not find %q on the page", want)
}

func (r *Runner) has(ctx context.Context, kind, want string) bool {
	tag := fmt.Sprintf("t%d", tagSeq.Add(1))
	var f found
	err := r.P.eval(ctx, fmt.Sprintf("%s(%s, %s, %s)", findJS, jsString(kind), jsString(want), jsString(tag)), &f)
	return err == nil && f.Found
}

func (r *Runner) clickText(ctx context.Context, text string) error {
	_, css, err := r.find(ctx, controlByText, text)
	if err != nil {
		return err
	}
	return r.P.Click(ctx, css)
}

// fillLabel types value into the field with that label, with real keys.
func (r *Runner) fillLabel(ctx context.Context, label, value string) error {
	f, css, err := r.find(ctx, fieldByLabel, label)
	if err != nil {
		return err
	}
	if f.Tag == "select" {
		return r.selectOption(ctx, css, value)
	}
	if err := r.clear(ctx, css); err != nil {
		return err
	}
	r.P.touch()
	return r.P.Type(ctx, css, value)
}

// fillSecret is fillLabel for a secret: the field is masked before a key
// is typed, and it must be masked or no key is typed.
func (r *Runner) fillSecret(ctx context.Context, label, value string) error {
	_, css, err := r.find(ctx, fieldByLabel, label)
	if err != nil {
		return err
	}
	var masked bool
	if err := r.P.eval(ctx, fmt.Sprintf(`(function(css){ const el = document.querySelector(css); el.setAttribute('data-wb-mask', '');
  const st = getComputedStyle(el); return st.webkitTextSecurity === 'disc' || (st.filter || '').includes('blur'); })(%s)`, jsString(css)), &masked); err != nil {
		return err
	}
	if !masked {
		return errors.New("the field could not be masked")
	}
	if err := r.clear(ctx, css); err != nil {
		return err
	}
	return r.P.Type(ctx, css, value)
}

func (r *Runner) clear(ctx context.Context, css string) error {
	var ok bool
	return r.P.eval(ctx, fmt.Sprintf(`(function(css){ const el = document.querySelector(css); el.focus();
  el.value = ''; el.dispatchEvent(new Event('input', {bubbles: true})); return true; })(%s)`, jsString(css)), &ok)
}

func (r *Runner) selectOption(ctx context.Context, css, value string) error {
	var ok bool
	if err := r.P.eval(ctx, fmt.Sprintf(`(function(css, v){ const el = document.querySelector(css); const want = v.trim().toLowerCase();
  for (const o of el.options) if (o.value.toLowerCase() === want || o.text.trim().toLowerCase() === want) {
    el.value = o.value; el.dispatchEvent(new Event('input', {bubbles: true})); el.dispatchEvent(new Event('change', {bubbles: true})); return true; }
  return false; })(%s, %s)`, jsString(css), jsString(value)), &ok); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no option %q", value)
	}
	return nil
}

// chooseRole picks the token's role: a select, or a list box behind a
// button.
func (r *Runner) chooseRole(ctx context.Context, role string) error {
	for _, label := range []string{"Select a role", "Role"} {
		if r.has(ctx, fieldByLabel, label) {
			return r.fillLabel(ctx, label, role)
		}
	}
	var ok bool
	err := r.P.eval(ctx, fmt.Sprintf(`(async function(role){
  const norm = s => (s || '').replace(/\s+/g, ' ').trim().toLowerCase();
  const roles = ['guest', 'planner', 'reporter', 'developer', 'maintainer', 'owner'];
  const btn = Array.from(document.querySelectorAll('button[aria-haspopup], [role=combobox]')).find(b => roles.includes(norm(b.innerText)));
  if (!btn) return false;
  btn.click();
  for (let i = 0; i < 20; i++) {
    const opt = Array.from(document.querySelectorAll('[role=option]')).find(o => norm(o.innerText) === norm(role));
    if (opt) { opt.click(); return true; }
    await new Promise(res => setTimeout(res, 100));
  }
  return false;
})(%s)`, jsString(role)), &ok)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no role list")
	}
	return nil
}

// tick ticks the checkbox with that value (a scope such as api).
func (r *Runner) tick(ctx context.Context, value string) error {
	return r.tickKind(ctx, checkboxByVal, value)
}

// tickLabel ticks the checkbox with that label.
func (r *Runner) tickLabel(ctx context.Context, label string) error {
	return r.tickKind(ctx, checkboxByText, label)
}

func (r *Runner) tickKind(ctx context.Context, kind, want string) error {
	f, css, err := r.find(ctx, kind, want)
	if err != nil {
		return err
	}
	if f.Checked {
		return nil
	}
	var ok bool
	return r.P.eval(ctx, fmt.Sprintf(`(function(css){ const el = document.querySelector(css); el.click(); return el.checked; })(%s)`, jsString(css)), &ok)
}

// tokenFindScript returns the one new token on the page, or "" when there
// is none or more than one. It reads fields and shown text, never scripts.
func tokenFindScript(patterns []string) string {
	b, _ := json.Marshal(patterns)
	return fmt.Sprintf(`(function(ps){
  const pats = ps.map(p => new RegExp(p));
  const seen = new Set();
  const look = s => { if (!s) return; for (const p of pats) { const m = p.exec(s); if (m) seen.add(m[0]); } };
  for (const el of document.querySelectorAll('input, textarea')) look(el.value);
  for (const el of document.querySelectorAll('[data-clipboard-text]')) look(el.getAttribute('data-clipboard-text'));
  // Text in scripts, styles and templates is never shown, and pages carry
  // their own code there: only text a person could read counts.
  const unseen = {SCRIPT: 1, STYLE: 1, NOSCRIPT: 1, TEMPLATE: 1};
  const w = document.createTreeWalker(document.body || document.documentElement, NodeFilter.SHOW_TEXT);
  for (let t = w.nextNode(); t; t = w.nextNode()) if (!(t.parentElement && unseen[t.parentElement.tagName])) look(t.nodeValue);
  return seen.size === 1 ? Array.from(seen)[0] : '';
})(%s)`, b)
}

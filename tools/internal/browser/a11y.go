package browser

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// axeSource is axe-core, vendored in axe/ (see axe/README.md).
//
//go:embed axe/axe.min.js
var axeSource string

// AxeVersion is the vendored axe-core release; axeSHA256 is its file's
// sha256, checked by a test so an update is deliberate.
const (
	AxeVersion = "4.14.1"
	axeSHA256  = "29348999450cdf2849a8e70b7912fc2da85a849da39c0d0d5394f51d4a9ed95c"
)

// Limits on what an accessibility check returns.
const (
	MaxA11yViolations = 40
	maxA11yExamples   = 3
)

// a11yTags are the rule sets a check runs: WCAG 2.2 level A and AA (the
// web app's own CI scan uses the same), plus axe's best practices on ask.
var a11yTags = []string{"wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"}

// A11yViolation is one rule the page breaks.
type A11yViolation struct {
	Rule     string        `json:"rule" jsonschema:"axe rule id, e.g. image-alt"`
	Impact   string        `json:"impact" jsonschema:"critical, serious, moderate or minor"`
	Help     string        `json:"help" jsonschema:"what the rule asks for, in a sentence"`
	HelpURL  string        `json:"help_url,omitempty"`
	Count    int           `json:"count" jsonschema:"how many elements break it"`
	Examples []A11yExample `json:"examples" jsonschema:"the first few of those elements"`
}

// A11yExample is one element that breaks a rule.
type A11yExample struct {
	Target  string `json:"target" jsonschema:"CSS selector of the element"`
	HTML    string `json:"html" jsonschema:"the start of its HTML"`
	Summary string `json:"summary,omitempty" jsonschema:"what to fix on it"`
}

// A11yResult is the result of CheckAccessibility.
type A11yResult struct {
	PageState
	Engine      string          `json:"engine" jsonschema:"the checker and its version"`
	Rules       []string        `json:"rules" jsonschema:"the rule sets checked"`
	Violations  []A11yViolation `json:"violations" jsonschema:"rules the page breaks, most serious first"`
	Truncated   bool            `json:"truncated,omitempty" jsonschema:"more rules were broken than are listed"`
	Elements    int             `json:"elements" jsonschema:"elements that break a rule, over all rules"`
	Passed      int             `json:"passed" jsonschema:"rules the page passes"`
	NeedsReview int             `json:"needs_review" jsonschema:"rules the checker could not decide; look at those parts yourself"`
	Note        string          `json:"note,omitempty"`
}

type axeOut struct {
	Missing    bool            `json:"missing"`
	Violations []A11yViolation `json:"violations"`
	Passed     int             `json:"passed"`
	Incomplete int             `json:"incomplete"`
	Frames     int             `json:"frames"`
}

// axeRunJS runs axe over the page, or one element, and returns a summary
// small enough to hand to a model. It runs in an isolated world: it sees the
// page's DOM and styles but none of its scripts.
const axeRunJS = `(async function(sel, tags, best, maxEx) {
  const ctx = sel ? document.querySelector(sel) : document;
  if (!ctx) return {missing: true};
  const values = best ? tags.concat(['best-practice']) : tags;
  const r = await axe.run(ctx, {runOnly: {type: 'tag', values}, resultTypes: ['violations'], iframes: false, elementRef: false});
  const rank = {critical: 0, serious: 1, moderate: 2, minor: 3};
  const vs = r.violations.map(v => ({
    rule: v.id, impact: v.impact || 'minor', help: v.help, help_url: v.helpUrl || '', count: v.nodes.length,
    examples: v.nodes.slice(0, maxEx).map(n => ({
      target: (n.target || []).map(String).join(' ').slice(0, 300),
      html: (n.html || '').slice(0, 300),
      summary: (n.failureSummary || '').replace(/\s+/g, ' ').trim().slice(0, 400)}))}));
  vs.sort((a, b) => (rank[a.impact] ?? 4) - (rank[b.impact] ?? 4) || b.count - a.count);
  return {violations: vs, passed: r.passes.length, incomplete: r.incomplete.length, frames: document.querySelectorAll('iframe, frame').length};
})`

// CheckAccessibility runs axe-core over the page (or the element selector
// names) for WCAG 2.2 A and AA, and best practices when asked.
func (s *Session) CheckAccessibility(selector string, bestPractices bool) (A11yResult, error) {
	expr := fmt.Sprintf("%s(%s, %s, %t, %d)", axeRunJS, jsString(selector), jsArray(a11yTags), bestPractices, maxA11yExamples)
	out, err := run(s, s.m.cfg.ActionTimeout, axeAction(expr))
	if err != nil {
		if strings.Contains(err.Error(), "SyntaxError") || strings.Contains(err.Error(), "is not a valid selector") {
			return A11yResult{}, fmt.Errorf("selector %q is not valid CSS", clip(selector, 80))
		}
		return A11yResult{}, fmt.Errorf("checking accessibility: %w", err)
	}
	if out.Missing {
		return A11yResult{}, fmt.Errorf("could not find selector %s on the page", clip(selector, 80))
	}
	rules := append([]string(nil), a11yTags...)
	if bestPractices {
		rules = append(rules, "best-practice")
	}
	res := A11yResult{
		PageState:   s.state(),
		Engine:      "axe-core " + AxeVersion,
		Rules:       rules,
		Violations:  out.Violations,
		Passed:      out.Passed,
		NeedsReview: out.Incomplete,
	}
	if res.Violations == nil {
		res.Violations = []A11yViolation{}
	}
	for _, v := range res.Violations {
		res.Elements += v.Count
	}
	if len(res.Violations) > MaxA11yViolations {
		res.Violations, res.Truncated = res.Violations[:MaxA11yViolations], true
	}
	if out.Frames > 0 {
		res.Note = "The page has frames; what is inside them was not checked."
	}
	return res, nil
}

// axeAction loads axe into a fresh isolated world of the top frame and runs
// expr there. A fresh world per check: the one before may belong to a page
// that has since navigated away.
func axeAction(expr string) chromedp.Action[axeOut] {
	return func(ctx context.Context, t *chromedp.Target) (axeOut, error) {
		tree, err := cdp.Call(ctx, t, page.GetFrameTree, cdp.Empty{})
		if err != nil {
			return axeOut{}, err
		}
		if tree.FrameTree == nil || tree.FrameTree.Frame == nil {
			return axeOut{}, errors.New("no page is open")
		}
		w, err := cdp.Call(ctx, t, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
			FrameID:   tree.FrameTree.Frame.ID,
			WorldName: "workbench-axe",
		})
		if err != nil {
			return axeOut{}, err
		}
		in := func(p *runtime.EvaluateParams) { p.ContextID = w.ExecutionContextID }
		// "void 0" after the source: its own last value is the axe object,
		// which cannot be returned by value.
		if _, err := chromedp.Evaluate[chromedp.Void](axeSource+"\n;void 0", in)(ctx, t); err != nil {
			return axeOut{}, fmt.Errorf("loading axe-core: %w", err)
		}
		return chromedp.Evaluate[axeOut](expr, in, chromedp.EvalAwaitPromise)(ctx, t)
	}
}

// jsArray quotes ss as a JavaScript array of strings.
func jsArray(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = jsString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

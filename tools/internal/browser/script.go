package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Script is a list of steps run in one session, for places where an agent
// cannot hold an MCP session open: in a SandboxTemplate, the Verifier writes
// a script with write_sandbox_file, runs `browser-mcp -run script.json -out
// /outputs` and reads the results with read_sandbox_outputs. The same engine
// and origin rules as the MCP tools apply.
type Script struct {
	Steps []Step `json:"steps"`
}

// Step is one action. Action is one of open, click, fill, wait_for,
// read_text, screenshot, set_screen_size, check_accessibility.
type Step struct {
	Action   string `json:"action"`
	URL      string `json:"url,omitempty"`
	Text     string `json:"text,omitempty"`
	Label    string `json:"label,omitempty"`
	Selector string `json:"selector,omitempty"`
	Value    string `json:"value,omitempty"`
	Name     string `json:"name,omitempty"` // screenshot file name (without .png)
	FullPage bool   `json:"full_page,omitempty"`
	Timeout  int    `json:"timeout_seconds,omitempty"`
	// set_screen_size: a preset (phone, tablet, desktop) or width and height.
	Preset string `json:"preset,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Mobile bool   `json:"mobile,omitempty"`
	// check_accessibility: also run axe's best practices.
	BestPractices bool `json:"best_practices,omitempty"`
}

// StepResult is the outcome of one step.
type StepResult struct {
	Index      int      `json:"index"`
	Action     string   `json:"action"`
	OK         bool     `json:"ok"`
	Error      string   `json:"error,omitempty"`
	URL        string   `json:"url,omitempty"`
	Text       string   `json:"text,omitempty"`
	Found      *bool    `json:"found,omitempty"`
	Screenshot string   `json:"screenshot,omitempty"` // file name in the output directory
	Ref        string   `json:"ref,omitempty"`
	Blocked    []string `json:"blocked,omitempty"`
	// ScreenSize is a set_screen_size step's result.
	ScreenSize *ViewportResult `json:"screen_size,omitempty"`
	// Accessibility is a check_accessibility step's result. Problems it
	// finds are findings, not a failed step.
	Accessibility *A11yResult `json:"accessibility,omitempty"`
}

// MaxScriptSteps bounds a script.
const MaxScriptSteps = 100

var shotName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// RunScript runs the script and writes results.json and screenshots to out.
// It stops at the first failing step: later steps usually depend on it.
func (m *Manager) RunScript(sc Script, out string) ([]StepResult, error) {
	if len(sc.Steps) == 0 || len(sc.Steps) > MaxScriptSteps {
		return nil, fmt.Errorf("a script needs 1 to %d steps", MaxScriptSteps)
	}
	if sc.Steps[0].Action != "open" {
		return nil, errors.New("the first step must be open")
	}
	if err := os.MkdirAll(out, 0o750); err != nil {
		return nil, err
	}
	var s *Session
	defer func() {
		if s != nil {
			m.CloseSession(s.ID)
		}
	}()
	var results []StepResult
	for i, st := range sc.Steps {
		r := StepResult{Index: i, Action: st.Action}
		err := func() error {
			if st.Action != "open" && s == nil {
				return errors.New("no page is open")
			}
			switch st.Action {
			case "open":
				u, err := m.checkURL(st.URL)
				if err != nil {
					return err
				}
				if s == nil {
					if s, err = m.New(u); err != nil {
						return err
					}
				}
				res, err := s.Open(u)
				r.URL, r.Blocked = res.URL, res.Blocked
				return err
			case "click":
				res, err := s.Click(Target{Selector: st.Selector, Text: st.Text})
				r.URL, r.Text, r.Blocked = res.URL, res.Clicked, res.Blocked
				return err
			case "fill":
				res, err := s.Fill(Target{Selector: st.Selector, Text: st.Label}, st.Value)
				r.URL, r.Blocked = res.URL, res.Blocked
				return err
			case "wait_for":
				res, err := s.WaitFor(Target{Selector: st.Selector, Text: st.Text}, time.Duration(min(max(st.Timeout, 1), 30))*time.Second)
				r.URL, r.Found, r.Blocked = res.URL, &res.Found, res.Blocked
				if err == nil && !res.Found {
					return errors.New("did not appear in time")
				}
				return err
			case "read_text":
				res, err := s.Text(st.Selector)
				r.URL, r.Text, r.Blocked = res.URL, res.Text, res.Blocked
				return err
			case "screenshot":
				name := st.Name
				if name == "" {
					name = fmt.Sprintf("step-%02d", i)
				}
				if !shotName.MatchString(name) {
					return fmt.Errorf("screenshot name %q must be letters, digits, '-' or '_'", name)
				}
				res, err := s.Shot(st.FullPage)
				if err != nil {
					return err
				}
				r.URL, r.Ref, r.Blocked, r.Screenshot = res.URL, res.Ref, res.Blocked, name+".png"
				return os.WriteFile(filepath.Join(out, r.Screenshot), res.png, 0o640)
			case "set_screen_size":
				v, err := ScreenSizeIn{Preset: st.Preset, Width: st.Width, Height: st.Height, Mobile: st.Mobile}.viewport(m)
				if err != nil {
					return err
				}
				res, err := s.SetViewport(v)
				if err != nil {
					return err
				}
				r.URL, r.Blocked, r.ScreenSize = res.URL, res.Blocked, &res
				return nil
			case "check_accessibility":
				res, err := s.CheckAccessibility(st.Selector, st.BestPractices)
				if err != nil {
					return err
				}
				r.URL, r.Blocked, r.Accessibility = res.URL, res.Blocked, &res
				return nil
			default:
				return fmt.Errorf("unknown action %q", st.Action)
			}
		}()
		r.OK = err == nil
		if err != nil {
			r.Error = err.Error()
		}
		results = append(results, r)
		if err != nil {
			break
		}
	}
	b, _ := json.MarshalIndent(map[string]any{"steps": results}, "", "  ")
	return results, os.WriteFile(filepath.Join(out, "results.json"), b, 0o640)
}

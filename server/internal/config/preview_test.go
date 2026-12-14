package config

import (
	"strings"
	"testing"
)

func TestPreviewConfig(t *testing.T) {
	base := func() *Config {
		c := &Config{PublicURL: "https://workbench.example.com"}
		c.Hooks.BindAddress = ":8090"
		return c
	}
	check := func(c *Config) string {
		var errs []string
		c.validatePreview(func(f string, a ...any) { errs = append(errs, f) })
		return strings.Join(errs, "; ")
	}
	c := base()
	c.Preview = &Preview{Origin: "https://{app}.preview.example.com"}
	if e := check(c); e != "" {
		t.Fatal(e)
	}
	if c.Preview.BindAddress != ":8092" || len(c.Preview.FrameAncestors) != 1 || c.Preview.FrameAncestors[0] != "https://workbench.example.com" {
		t.Fatalf("defaults: %+v", c.Preview)
	}
	for name, p := range map[string]*Preview{
		"Workbench's own origin":        {Origin: "https://workbench.example.com"},
		"a pattern Workbench fits":      {Origin: "https://{app}.example.com"},
		"not an origin":                 {Origin: "https://preview.example.com/apps"},
		"the hooks listener":            {Origin: "https://preview.example.com", BindAddress: ":8090"},
		"an unknown token source":       {Origin: "https://preview.example.com", IDToken: "viewer"},
		"an ID token with no audience":  {Origin: "https://preview.example.com", IDToken: "metadata"},
		"a signed JWT with an audience": {Origin: "https://preview.example.com", IDToken: "jwt", Audience: "x.apps.googleusercontent.com"},
	} {
		c := base()
		c.Preview = p
		if check(c) == "" {
			t.Errorf("%s must be refused", name)
		}
	}
}

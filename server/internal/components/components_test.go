package components

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedCatalogMatchesRepository(t *testing.T) {
	repo, err := os.ReadFile("../../../catalogue/catalog.json")
	if err != nil {
		t.Skip("repository catalogue not found")
	}
	if !bytes.Equal(repo, Catalog) {
		t.Fatal("server/internal/components/catalog.json is out of date; copy catalogue/catalog.json over it")
	}
}

func TestExamplesValidate(t *testing.T) {
	v, err := NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("../../../catalogue/examples/*.jsonl")
	if len(files) == 0 {
		t.Skip("no examples")
	}
	for _, f := range files {
		data, _ := os.ReadFile(f)
		var msgs []map[string]any
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			msgs = append(msgs, m)
		}
		if _, err := v.Validate(msgs); err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}

func parse(t *testing.T, s string) []map[string]any {
	t.Helper()
	var m []map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRejects(t *testing.T) {
	v, _ := NewValidator()
	cat := `"https://workbench.dev/catalogs/workbench/v1/catalog.json"`
	cases := map[string]string{
		"unknown component":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"Iframe","src":"x"}]}}]`,
		"unknown property":    `[{"updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"Text","text":"x","html":"<b>"}]}}]`,
		"bad enum":            `[{"updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"Text","text":"x","variant":"blink"}]}}]`,
		"http link":           `[{"updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"Link","label":"x","url":"javascript:alert(1)"}]}}]`,
		"missing required":    `[{"updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"ApprovalCard"}]}}]`,
		"wrong catalogue":     `[{"createSurface":{"surfaceId":"s","catalogId":"https://evil/catalog.json"}}]`,
		"two surfaces":        `[{"createSurface":{"surfaceId":"a","catalogId":` + cat + `}},{"deleteSurface":{"surfaceId":"b"}}]`,
		"two kinds":           `[{"createSurface":{"surfaceId":"a","catalogId":` + cat + `},"deleteSurface":{"surfaceId":"a"}}]`,
		"wrong version":       `[{"version":"v0.8","deleteSurface":{"surfaceId":"a"}}]`,
		"duplicate ids":       `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Divider"},{"id":"a","component":"Divider"}]}}]`,
		"bad binding":         `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Text","text":{"path":"no-slash"}}]}}]`,
		"bad step state":      `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Progress","steps":[{"label":"x","state":"exploded"}]}]}}]`,
		"empty":               `[]`,
		"goal without id":     `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"GoalCard","title":"x"}]}}]`,
		"goal start button":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"GoalCard","goalId":"g","start":true}]}}]`,
		"preview without id":  `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"PreviewCard","title":"x"}]}}]`,
		"preview agent url":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"PreviewCard","appId":"a","url":"https://evil.example"}]}}]`,
		"preview staging":     `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"PreviewCard","appId":"a","environment":"staging"}]}}]`,
		"tryit without steps": `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"TryItCard","appId":"a"}]}}]`,
		"tryit agent url":     `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"TryItCard","appId":"a","steps":[],"url":"https://evil.example"}]}}]`,
		"tryit 9 steps":       `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"TryItCard","appId":"a","steps":["1","2","3","4","5","6","7","8","9"]}]}}]`,
		"tryit agent checks":  `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"TryItCard","appId":"a","steps":[],"checksPassed":true}]}}]`,
		"board without id":    `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"BoardCard","title":"x"}]}}]`,
		"board agent lanes":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"BoardCard","goalId":"g","lanes":[]}]}}]`,
		"setup without id":    `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"SetupCard","title":"x"}]}}]`,
		"setup agent token":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"SetupCard","setupId":"set_1","token":"glpat-x"}]}}]`,
		"chart kind":          `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Chart","kind":"pie","labels":["x"],"series":[{"name":"n","values":[1]}]}]}}]`,
		"chart text value":    `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Chart","kind":"bar","labels":["x"],"series":[{"name":"n","values":["1"]}]}]}}]`,
		"chart 7 series":      `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Chart","kind":"line","labels":[],"series":[{"name":"1","values":[]},{"name":"2","values":[]},{"name":"3","values":[]},{"name":"4","values":[]},{"name":"5","values":[]},{"name":"6","values":[]},{"name":"7","values":[]}]}]}}]`,
		"series extra prop":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Chart","kind":"bar","labels":["x"],"series":[{"name":"n","values":[1],"color":"red"}]}]}}]`,
		"table rows string":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Table","columns":[{"key":"k","label":"K"}],"rows":"lots"}]}}]`,
		"table column html":   `[{"updateComponents":{"surfaceId":"s","components":[{"id":"a","component":"Table","columns":[{"key":"k","label":"K","html":"<b>"}],"rows":[]}]}}]`,
	}
	for name, c := range cases {
		if _, err := v.Validate(parse(t, c)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAcceptsBindingAndStampsVersion(t *testing.T) {
	v, _ := NewValidator()
	b, err := v.Validate(parse(t, `[{"updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"Text","text":{"path":"/greeting"},"weight":1}]}},{"updateDataModel":{"surfaceId":"s","path":"/greeting","value":"hi"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if b.SurfaceID != "s" || b.Messages[0]["version"] != Version {
		t.Fatalf("%+v", b)
	}
}

func TestAcceptsTableAndChartWithBindings(t *testing.T) {
	v, _ := NewValidator()
	_, err := v.Validate(parse(t, `[{"updateComponents":{"surfaceId":"s","components":[
		{"id":"root","component":"Column","children":["t","c"]},
		{"id":"t","component":"Table","columns":[{"key":"k","label":"K","format":"cents"}],"rows":[]},
		{"id":"c","component":"Chart","kind":"line","labels":{"path":"/days"},"series":[{"name":"Spend","values":{"path":"/spend"}}],"format":"cents"}]}}]`))
	if err != nil {
		t.Fatal(err)
	}
}

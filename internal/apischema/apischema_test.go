package apischema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

type sampleBase struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

type SampleChild struct {
	Name string `json:"name"`
}

type SampleItem struct {
	sampleBase
	Title    string                   `json:"title"`
	Note     string                   `json:"note,omitempty"`
	Count    int64                    `json:"count"`
	Ratio    *float64                 `json:"ratio,omitempty"`
	Done     bool                     `json:"done"`
	Tags     []string                 `json:"tags"`
	Child    *SampleChild             `json:"child"`
	Children []*SampleChild           `json:"children,omitempty"`
	ByKey    map[string]SampleChild   `json:"by_key"`
	Extra    any                      `json:"extra,omitempty"`
	Raw      json.RawMessage          `json:"raw,omitempty"`
	Ended    *time.Time               `json:"ended,omitempty"`
	Hidden   string                   `json:"-"`
	internal string                   //nolint:unused
	Nested   map[string][]SampleChild `json:"nested,omitempty"`
}

type SampleRequest struct {
	Title string `json:"title"`
}

type SampleResponse struct {
	Item *SampleItem `json:"item"`
}

func sampleRoutes() []Route {
	return []Route{
		{Method: "GET", Path: "/api/v1/items/{id}", Summary: "Get an item", Response: reflect.TypeFor[SampleResponse]()},
		{Method: "POST", Path: "/api/v1/items", Summary: "Create an item", Status: 201,
			Request: reflect.TypeFor[SampleRequest](), Response: reflect.TypeFor[SampleResponse](),
			Query: []Param{{Name: "dry_run", Description: "Validate only"}}},
		{Method: "GET", Path: "/api/v1/events", Summary: "Stream events", Stream: true, Response: reflect.TypeFor[SampleChild]()},
		{Method: "GET", Path: "/api/v1/files/{id}", Summary: "Download a file", Binary: true},
	}
}

func TestBuildCollectsNamedTypesAsComponents(t *testing.T) {
	doc, err := Build("Test API", "1", sampleRoutes())
	if err != nil {
		t.Fatal(err)
	}
	item := doc.Components["SampleItem"]
	if item == nil {
		t.Fatalf("components = %v", keys(doc.Components))
	}
	props := map[string]Field{}
	for _, f := range item.Fields {
		props[f.Name] = f
	}
	for _, name := range []string{"id", "created_at", "title", "count", "done", "tags", "child", "by_key"} {
		if !props[name].Required {
			t.Errorf("%s should be required", name)
		}
	}
	for _, name := range []string{"note", "ratio", "children", "extra", "raw", "ended", "nested"} {
		if f, ok := props[name]; !ok || f.Required {
			t.Errorf("%s should be optional (present %v)", name, ok)
		}
	}
	if _, ok := props["Hidden"]; ok {
		t.Error("json:\"-\" fields must be skipped")
	}
	if props["child"].Type.Ref != "SampleChild" || props["children"].Type.Items.Ref != "SampleChild" {
		t.Errorf("child refs = %+v / %+v", props["child"].Type, props["children"].Type)
	}
	if doc.Components["sampleBase"] != nil {
		t.Error("embedded structs are flattened, not components")
	}
}

func TestOpenAPIOutput(t *testing.T) {
	doc, err := Build("Test API", "1", sampleRoutes())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := doc.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi = %v", spec["openapi"])
	}
	s := string(raw)
	for _, want := range []string{
		`"/api/v1/items/{id}"`,
		`"name": "id"`,
		`"in": "path"`,
		`"name": "dry_run"`,
		`"201"`,
		`"$ref": "#/components/schemas/SampleResponse"`,
		`"text/event-stream"`,
		`"application/octet-stream"`,
		`"format": "binary"`,
		`"format": "date-time"`,
		`"additionalProperties"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("spec missing %s", want)
		}
	}
	again, _ := doc.OpenAPI()
	if string(again) != s {
		t.Error("output must be deterministic")
	}
}

func TestTypeScriptOutput(t *testing.T) {
	doc, err := Build("Test API", "1", sampleRoutes())
	if err != nil {
		t.Fatal(err)
	}
	ts := doc.TypeScript()
	for _, want := range []string{
		"export interface SampleItem {",
		"  id: string\n",
		"  created_at: string\n",
		"  note?: string\n",
		"  count: number\n",
		"  ratio?: number\n",
		"  done: boolean\n",
		"  tags: string[]\n",
		"  child: SampleChild\n",
		"  children?: SampleChild[]\n",
		"  by_key: Record<string, SampleChild>\n",
		"  extra?: unknown\n",
		"  nested?: Record<string, SampleChild[]>\n",
		"export interface SampleResponse {",
	} {
		if !strings.Contains(ts, want) {
			t.Errorf("TypeScript missing %q:\n%s", want, ts)
		}
	}
	if !strings.HasPrefix(ts, "// Code generated") {
		t.Error("generated file needs a header")
	}
}

func TestNameCollisionsAreReported(t *testing.T) {
	type SampleChild struct {
		Other string `json:"other"`
	}
	_, err := Build("T", "1", []Route{
		{Method: "GET", Path: "/a", Response: reflect.TypeFor[SampleChild]()},
		{Method: "GET", Path: "/b", Response: reflect.TypeFor[SampleResponse]()},
	})
	if err == nil || !strings.Contains(err.Error(), "SampleChild") {
		t.Fatalf("err = %v", err)
	}
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

type SampleNullable struct {
	Share   *float64     `json:"share"`
	Skipped *float64     `json:"skipped,omitempty"`
	At      *time.Time   `json:"at"`
	Child   *SampleChild `json:"child"`
}

// A scalar pointer without omitempty encodes nil as null, so the field is
// nullable. Struct pointers are treated as always present, which is what
// the API's success responses guarantee.
func TestScalarPointersWithoutOmitemptyAreNullable(t *testing.T) {
	doc, err := Build("T", "1", []Route{{Method: "GET", Path: "/n", Response: reflect.TypeFor[SampleNullable]()}})
	if err != nil {
		t.Fatal(err)
	}
	ts := doc.TypeScript()
	for _, want := range []string{"  share: number | null\n", "  skipped?: number\n", "  at: string | null\n", "  child: SampleChild\n"} {
		if !strings.Contains(ts, want) {
			t.Errorf("TypeScript missing %q:\n%s", want, ts)
		}
	}
	raw, err := doc.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	props := spec.Components.Schemas["SampleNullable"].Properties
	if got := props["share"]["type"]; !reflect.DeepEqual(got, []any{"number", "null"}) {
		t.Errorf("share type = %v", got)
	}
	if got := props["skipped"]["type"]; got != "number" {
		t.Errorf("skipped type = %v", got)
	}
}

type sampleBytes struct {
	Blob   []byte  `json:"blob"`
	Digest [4]byte `json:"digest"`
}

func TestByteSlicesAreBase64ButByteArraysAreIntegers(t *testing.T) {
	// Matches encoding/json: only []byte is base64-encoded.
	doc, err := Build("Test API", "1", []Route{{Method: "GET", Path: "/b", Summary: "Bytes", Response: reflect.TypeFor[sampleBytes]()}})
	if err != nil {
		t.Fatal(err)
	}
	props := map[string]Type{}
	for _, f := range doc.Components["sampleBytes"].Fields {
		props[f.Name] = f.Type
	}
	if props["blob"].Kind != KindString {
		t.Errorf("blob = %+v, want base64 string", props["blob"])
	}
	if d := props["digest"]; d.Kind != KindArray || d.Items == nil || d.Items.Kind != KindInteger {
		t.Errorf("digest = %+v, want integer[]", d)
	}
}

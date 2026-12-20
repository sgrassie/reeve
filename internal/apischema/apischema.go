// Package apischema describes an HTTP/JSON API from its Go types. Build walks
// the request and response types of a route table into a model that is
// written out as an OpenAPI 3.1 document or as TypeScript declarations, so
// both always match the Go structs.
package apischema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Param is a query parameter.
type Param struct {
	Name        string
	Description string
	Required    bool
}

// Route describes one endpoint.
type Route struct {
	Method  string
	Path    string // with {name} path parameters
	Summary string
	Query   []Param
	// Request is the JSON body type, or nil.
	Request reflect.Type
	// Response is the JSON response type (or the SSE event type when
	// Stream is set), or nil for no body.
	Response reflect.Type
	// Status is the success status; zero means 200.
	Status int
	// Stream marks a text/event-stream response.
	Stream bool
	// Binary marks a raw file response of any content type.
	Binary bool
}

// Kind is the shape of a type.
type Kind int

const (
	KindAny Kind = iota
	KindString
	KindInteger
	KindNumber
	KindBoolean
	KindArray
	KindMap
	KindRef
)

// Type is a field or body type.
type Type struct {
	Kind   Kind
	Format string // "date-time" for times
	Items  *Type  // array element or map value
	Ref    string // component name for KindRef
	// Nullable marks a value that may be JSON null.
	Nullable bool
}

// Field is one JSON property of a component.
type Field struct {
	Name     string
	Type     Type
	Required bool
}

// Component is a named object type.
type Component struct {
	Name   string
	Fields []Field
	goType reflect.Type
}

// Doc is the model of an API.
type Doc struct {
	Title      string
	Version    string
	Routes     []Route
	Components map[string]*Component
}

var (
	timeType = reflect.TypeFor[time.Time]()
	rawType  = reflect.TypeFor[json.RawMessage]()
)

// Build walks the routes' types. Every named struct becomes a component;
// two distinct types with the same name are an error.
func Build(title, version string, routes []Route) (*Doc, error) {
	d := &Doc{Title: title, Version: version, Routes: routes, Components: map[string]*Component{}}
	for _, r := range routes {
		for _, t := range []reflect.Type{r.Request, r.Response} {
			if t == nil {
				continue
			}
			if _, err := d.typeOf(t); err != nil {
				return nil, fmt.Errorf("%s %s: %w", r.Method, r.Path, err)
			}
		}
	}
	return d, nil
}

func (d *Doc) typeOf(t reflect.Type) (Type, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == timeType:
		return Type{Kind: KindString, Format: "date-time"}, nil
	case t == rawType:
		return Type{Kind: KindAny}, nil
	}
	switch t.Kind() {
	case reflect.String:
		return Type{Kind: KindString}, nil
	case reflect.Bool:
		return Type{Kind: KindBoolean}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return Type{Kind: KindInteger}, nil
	case reflect.Float32, reflect.Float64:
		return Type{Kind: KindNumber}, nil
	case reflect.Interface:
		return Type{Kind: KindAny}, nil
	case reflect.Slice, reflect.Array:
		// encoding/json base64-encodes []byte, but writes [N]byte as numbers.
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return Type{Kind: KindString}, nil // base64
		}
		items, err := d.typeOf(t.Elem())
		if err != nil {
			return Type{}, err
		}
		return Type{Kind: KindArray, Items: &items}, nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return Type{}, fmt.Errorf("map key of %s must be a string", t)
		}
		items, err := d.typeOf(t.Elem())
		if err != nil {
			return Type{}, err
		}
		return Type{Kind: KindMap, Items: &items}, nil
	case reflect.Struct:
		return d.component(t)
	}
	return Type{}, fmt.Errorf("unsupported type %s", t)
}

func (d *Doc) component(t reflect.Type) (Type, error) {
	name := t.Name()
	if name == "" {
		return Type{}, fmt.Errorf("anonymous struct %s needs a named type", t)
	}
	if existing, ok := d.Components[name]; ok {
		if existing.goType != t {
			return Type{}, fmt.Errorf("two types are named %s: %s and %s", name, existing.goType, t)
		}
		return Type{Kind: KindRef, Ref: name}, nil
	}
	c := &Component{Name: name, goType: t}
	d.Components[name] = c // before the fields, so recursive types terminate
	fields, err := d.fields(t)
	if err != nil {
		return Type{}, err
	}
	c.Fields = fields
	return Type{Kind: KindRef, Ref: name}, nil
}

func (d *Doc) fields(t reflect.Type) ([]Field, error) {
	var out []Field
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if sf.Anonymous && name == "" {
			et := sf.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				embedded, err := d.fields(et)
				if err != nil {
					return nil, err
				}
				out = append(out, embedded...)
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		ft, err := d.typeOf(sf.Type)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t.Name(), sf.Name, err)
		}
		optional := strings.Contains(","+opts+",", ",omitempty,") || strings.Contains(","+opts+",", ",omitzero,")
		// A nil scalar pointer encodes as null unless it is omitted. Struct
		// pointers are treated as always present.
		ft.Nullable = !optional && sf.Type.Kind() == reflect.Pointer && ft.Kind != KindRef
		out = append(out, Field{Name: name, Type: ft, Required: !optional})
	}
	return out, nil
}

func (d *Doc) componentNames() []string {
	names := make([]string, 0, len(d.Components))
	for n := range d.Components {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

var pathParam = regexp.MustCompile(`\{([^}]+)\}`)

// pathParams lists the {name} parameters of a path, in order.
func pathParams(path string) []string {
	var out []string
	for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
		out = append(out, strings.TrimSuffix(m[1], "..."))
	}
	return out
}

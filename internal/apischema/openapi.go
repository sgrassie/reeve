package apischema

import (
	"encoding/json"
	"strconv"
	"strings"
)

func (t Type) jsonSchema() map[string]any {
	if t.Nullable {
		inner := t
		inner.Nullable = false
		s := inner.jsonSchema()
		if typ, ok := s["type"].(string); ok {
			s["type"] = []string{typ, "null"}
		}
		return s
	}
	switch t.Kind {
	case KindString:
		s := map[string]any{"type": "string"}
		if t.Format != "" {
			s["format"] = t.Format
		}
		return s
	case KindInteger:
		return map[string]any{"type": "integer"}
	case KindNumber:
		return map[string]any{"type": "number"}
	case KindBoolean:
		return map[string]any{"type": "boolean"}
	case KindArray:
		return map[string]any{"type": "array", "items": t.Items.jsonSchema()}
	case KindMap:
		return map[string]any{"type": "object", "additionalProperties": t.Items.jsonSchema()}
	case KindRef:
		return map[string]any{"$ref": "#/components/schemas/" + t.Ref}
	}
	return map[string]any{}
}

// OpenAPI renders the document as OpenAPI 3.1 JSON. Map keys are sorted by
// encoding/json, so the output is deterministic.
func (d *Doc) OpenAPI() ([]byte, error) {
	schemas := map[string]any{}
	for _, name := range d.componentNames() {
		c := d.Components[name]
		props := map[string]any{}
		required := []string{}
		for _, f := range c.Fields {
			props[f.Name] = f.Type.jsonSchema()
			if f.Required {
				required = append(required, f.Name)
			}
		}
		s := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		schemas[name] = s
	}

	paths := map[string]map[string]any{}
	for _, r := range d.Routes {
		op := map[string]any{
			"operationId": operationID(r),
			"summary":     r.Summary,
		}
		var params []any
		for _, p := range pathParams(r.Path) {
			params = append(params, map[string]any{"name": p, "in": "path", "required": true, "schema": map[string]any{"type": "string"}})
		}
		for _, q := range r.Query {
			p := map[string]any{"name": q.Name, "in": "query", "required": q.Required, "schema": map[string]any{"type": "string"}}
			if q.Description != "" {
				p["description"] = q.Description
			}
			params = append(params, p)
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if r.Request != nil {
			t, _ := d.typeOf(r.Request)
			op["requestBody"] = map[string]any{
				"required": true,
				"content":  map[string]any{"application/json": map[string]any{"schema": t.jsonSchema()}},
			}
		}
		status := r.Status
		if status == 0 {
			status = 200
		}
		resp := map[string]any{"description": "Success"}
		if r.Binary {
			resp["description"] = "The file's bytes, with its own Content-Type"
			resp["content"] = map[string]any{"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}}}
		} else if r.Response != nil {
			t, _ := d.typeOf(r.Response)
			media := "application/json"
			if r.Stream {
				media = "text/event-stream"
				resp["description"] = "Server-sent events; each data line is one JSON-encoded value"
			}
			resp["content"] = map[string]any{media: map[string]any{"schema": t.jsonSchema()}}
		}
		op["responses"] = map[string]any{
			strconv.Itoa(status): resp,
			"default":            map[string]any{"description": "Error", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}},
		}
		if paths[r.Path] == nil {
			paths[r.Path] = map[string]any{}
		}
		paths[r.Path][strings.ToLower(r.Method)] = op
	}
	schemas["Error"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"error": map[string]any{"type": "string"}},
		"required":   []string{"error"},
	}

	spec := map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": d.Title, "version": d.Version},
		"paths":   paths,
		"components": map[string]any{
			"schemas":         schemas,
			"securitySchemes": map[string]any{"bearer": map[string]any{"type": "http", "scheme": "bearer"}},
		},
		"security": []any{map[string]any{"bearer": []any{}}},
	}
	out, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// operationID is a stable identifier such as getApiV1RunsId.
func operationID(r Route) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(r.Method))
	for _, part := range strings.FieldsFunc(r.Path, func(c rune) bool { return c == '/' || c == '{' || c == '}' || c == '_' || c == '-' || c == '.' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

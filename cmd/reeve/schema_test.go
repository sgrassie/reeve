package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestSchemaCommandPrintsOpenAPI(t *testing.T) {
	var out bytes.Buffer
	if err := cmdSchema(&out, nil); err != nil {
		t.Fatal(err)
	}
	var spec struct {
		OpenAPI string `json:"openapi"`
	}
	if err := json.Unmarshal(out.Bytes(), &spec); err != nil || spec.OpenAPI != "3.1.0" {
		t.Fatalf("spec = %q, err %v", spec.OpenAPI, err)
	}
}

func TestSchemaCommandPrintsTypeScript(t *testing.T) {
	var out bytes.Buffer
	if err := cmdSchema(&out, []string{"--ts"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "export interface HealthResponse {") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestSchemaCommandRejectsUnknownFlags(t *testing.T) {
	if err := cmdSchema(&bytes.Buffer{}, []string{"--yaml"}); err == nil {
		t.Fatal("expected an error")
	}
}

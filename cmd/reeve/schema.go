package main

import (
	"fmt"
	"io"

	"github.com/stuart/reeve/internal/api"
)

// cmdSchema prints the daemon API's OpenAPI document, or its TypeScript
// types with --ts. It needs no daemon: the schema comes from the Go types.
func cmdSchema(w io.Writer, args []string) error {
	ts := false
	for _, a := range args {
		switch a {
		case "--ts", "-ts":
			ts = true
		default:
			return fmt.Errorf("usage: reeve schema [--ts]")
		}
	}
	doc, err := api.Schema()
	if err != nil {
		return err
	}
	if ts {
		_, err = io.WriteString(w, doc.TypeScript())
		return err
	}
	b, err := doc.OpenAPI()
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

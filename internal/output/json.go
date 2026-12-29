// Package output writes command results in Porthook's documented formats.
package output

import (
	"encoding/json"
	"io"
)

// SchemaVersion changes when a JSON field is removed or changes meaning.
const SchemaVersion = 1

type envelope struct {
	SchemaVersion int      `json:"schema_version"`
	Kind          string   `json:"kind"`
	Data          any      `json:"data"`
	Warnings      []string `json:"warnings"`
}

type errorEnvelope struct {
	SchemaVersion int       `json:"schema_version"`
	Error         errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// JSON writes a successful result. Kind names the command, such as
// "ports.scan".
func JSON(w io.Writer, kind string, data any, warnings ...string) error {
	if warnings == nil {
		warnings = []string{} // encode as [] rather than null
	}
	return write(w, envelope{SchemaVersion, kind, data, warnings})
}

// JSONError writes a failure.
func JSONError(w io.Writer, code, message string) error {
	return write(w, errorEnvelope{SchemaVersion, errorBody{code, message}})
}

func write(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

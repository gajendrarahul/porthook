// Package output writes command results in Porthook's documented formats.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf16"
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
	return write(w, envelope{SchemaVersion, kind, data, warnings}, "  ")
}

// JSONLine writes a result on a single line, for streams of results.
func JSONLine(w io.Writer, kind string, data any, warnings ...string) error {
	if warnings == nil {
		warnings = []string{}
	}
	return write(w, envelope{SchemaVersion, kind, data, warnings}, "")
}

// JSONError writes a failure.
func JSONError(w io.Writer, code, message string) error {
	return write(w, errorEnvelope{SchemaVersion, errorBody{code, message}}, "  ")
}

func write(w io.Writer, v any, indent string) error {
	var encoded, safe bytes.Buffer
	enc := json.NewEncoder(&encoded)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return err
	}
	// The encoder leaves some invisible characters as they are. Outside ASCII
	// they can only be inside strings, so escaping them keeps the same value.
	for _, r := range encoded.String() {
		if r < 0x80 || !unsafe(r) {
			safe.WriteRune(r)
			continue
		}
		for _, unit := range utf16.AppendRune(nil, r) {
			fmt.Fprintf(&safe, `\u%04x`, unit)
		}
	}
	_, err := w.Write(safe.Bytes())
	return err
}

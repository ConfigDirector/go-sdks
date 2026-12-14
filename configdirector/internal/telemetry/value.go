package telemetry

import (
	"fmt"
	"reflect"
	"strconv"
	"unicode/utf16"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/evaluation"
	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
)

const maxInlineValueLength = 500

// Value is one side of an evaluation, the in-code default value or the value that came back, in
// the form telemetry reports it: the value spelled out, or the id of a value that is a JSON
// document or too long to spell out. Build one with ValueOf.
type Value struct {
	text     string
	valueID  string
	document bool
}

// ValueOf renders value for a report. A JSON document (asJSON) is rendered as compact JSON, any
// other value as the text the SDK read it from. serverValueID is the id the SDK server sent with
// a served value, if any, and stands in for a value that travels by id.
func ValueOf(value any, asJSON bool, serverValueID string) Value {
	if asJSON && serverValueID != "" {
		return Value{valueID: serverValueID}
	}

	rendered := Value{text: renderedText(value, asJSON), document: asJSON}
	if serverValueID != "" && rendered.travelsByID() {
		return Value{valueID: serverValueID}
	}
	return rendered
}

func (value Value) travelsByID() bool {
	return value.document || isTooLongToReportAsText(value.text)
}

func (value Value) wire() wireValue {
	switch {
	case value.valueID != "":
		return wireValue{ValueID: value.valueID}
	case value.travelsByID():
		return wireValue{ValueID: ValueIDFor(value.text)}
	default:
		return wireValue{Value: &value.text}
	}
}

type wireValue struct {
	Value   *string `json:"value,omitempty"`
	ValueID string  `json:"valueId,omitempty"`
}

func renderedText(value any, asJSON bool) string {
	if asJSON {
		return documentText(value)
	}
	return scalarText(value)
}

func scalarText(value any) string {
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.String:
		return reflected.String()
	case reflect.Bool:
		return strconv.FormatBool(reflected.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(reflected.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(reflected.Uint(), 10)
	case reflect.Float32:
		return strconv.FormatFloat(reflected.Float(), 'f', -1, 32)
	case reflect.Float64:
		return evaluation.NumberText(reflected.Float())
	default:
		return fmt.Sprint(value)
	}
}

func documentText(value any) string {
	compact, err := transport.JSONWithoutHTMLEscaping(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(compact)
}

func isTooLongToReportAsText(text string) bool {
	return len(text) > maxInlineValueLength && hasMoreUTF16CodeUnitsThan(maxInlineValueLength, text)
}

func hasMoreUTF16CodeUnitsThan(maximum int, text string) bool {
	codeUnitsCounted := 0
	for _, character := range text {
		codeUnitsCounted += utf16.RuneLen(character)
		if codeUnitsCounted > maximum {
			return true
		}
	}
	return false
}

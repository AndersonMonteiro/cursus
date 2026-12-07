package spec

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gowebpki/jcs"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

//go:embed schema.json
var schemaJSON []byte

// Fault is one place where a document leaves the format. Path is an RFC 6901
// JSON Pointer into the document, and the empty string is the document itself.
type Fault struct {
	Path    string
	Message string
}

// DecodeError lists every fault found in a document of the format it names.
type DecodeError struct {
	Format string
	Faults []Fault
}

func (e *DecodeError) Error() string {
	return "document does not conform to " + e.Format + ": " + joinFaults(e.Faults)
}

func joinFaults(faults []Fault) string {
	parts := make([]string, len(faults))
	for i, f := range faults {
		path := f.Path
		if path == "" {
			path = "(document)"
		}
		parts[i] = path + ": " + f.Message
	}
	return strings.Join(parts, "; ")
}

// MaxDepth is the number of arrays and objects that may be open around a
// value of a document, counted from its root.
const MaxDepth = 64

type compiled = func() (*jsonschema.Schema, error)

// resource names the embedded schema for the compiler; nothing is loaded
// from it.
func compile(resource string, schema []byte) compiled {
	return sync.OnceValues(func() (*jsonschema.Schema, error) {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
		if err != nil {
			return nil, err
		}
		c := jsonschema.NewCompiler()
		// Set explicitly because the library states that its default may change.
		c.DefaultDraft(jsonschema.Draft2020)
		if err := c.AddResource(resource, doc); err != nil {
			return nil, err
		}
		return c.Compile(resource)
	})
}

var compiledSchema = compile("schema.json", schemaJSON)

// Decode returns the spec that data holds, or a *DecodeError with every fault
// when data is not a document of the format.
func Decode(data []byte) (*Spec, error) {
	return decode[Spec](Format, compiledSchema, data)
}

func decode[T any](format string, compiledSchema compiled, data []byte) (*T, error) {
	refused := func(faults ...Fault) (*T, error) {
		return nil, &DecodeError{Format: format, Faults: faults}
	}

	schema, err := compiledSchema()
	if err != nil {
		return nil, fmt.Errorf("compile the schema of %s: %w", format, err)
	}

	// encoding/json replaces an invalid byte sequence with U+FFFD instead of
	// refusing it, which would return a document that differs from what was
	// sent.
	if !utf8.Valid(data) {
		return refused(Fault{Message: "not a JSON document: invalid UTF-8"})
	}

	// Before every check below: the cost of several of them grows with the
	// square of the depth (ADR-0003).
	if tooDeep(data) {
		return refused(Fault{Message: fmt.Sprintf("nested deeper than %d levels of arrays and objects", MaxDepth)})
	}

	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return refused(Fault{Message: "not a JSON document: " + err.Error()})
	}

	// Postgres refuses U+0000 in jsonb, so a document that passed every other
	// check would still fail at the store.
	if nuls := nulFaults(doc, nil); len(nuls) > 0 {
		return refused(sortedFaults(nuls)...)
	}

	// The schema library and encoding/json both keep the last of two equal
	// keys, so a repeated key has to be refused before either reads the value.
	duplicates, err := duplicateKeys(data)
	if err != nil {
		return nil, fmt.Errorf("scan the document for duplicate keys: %w", err)
	}
	if len(duplicates) > 0 {
		return refused(duplicates...)
	}

	// Refused here so that a document decode returns always has a hash.
	if _, err := jcs.Transform(data); err != nil {
		return refused(Fault{Message: "no canonical form under RFC 8785: " + err.Error()})
	}

	if err := schema.Validate(doc); err != nil {
		var verr *jsonschema.ValidationError
		if !errors.As(err, &verr) {
			return nil, fmt.Errorf("validate the document: %w", err)
		}
		return refused(faults(verr)...)
	}

	// Fails when the schema gains a field that the types lack, instead of
	// dropping it.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var v T
	if err := dec.Decode(&v); err != nil {
		return refused(typeFault(err))
	}
	return &v, nil
}

type located struct {
	location []string
	message  string
}

func faults(root *jsonschema.ValidationError) []Fault {
	var found []located
	add := func(message string, location []string, more ...string) {
		found = append(found, located{slices.Concat(location, more), message})
	}
	// Per call: the package documents no guarantee for concurrent use.
	printer := message.NewPrinter(language.English)

	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		// The library reports a missing or an unknown property at its parent;
		// the fault points at the property, which is the place to edit.
		switch k := e.ErrorKind.(type) {
		case *kind.Required:
			for _, name := range k.Missing {
				add("required field is missing", e.InstanceLocation, name)
			}
		case *kind.AdditionalProperties:
			for _, name := range k.Properties {
				add("unknown field", e.InstanceLocation, name)
			}
		case *kind.Maximum:
			add("must be at most "+k.Want.RatString(), e.InstanceLocation)
		case *kind.Minimum:
			add("must be at least "+k.Want.RatString(), e.InstanceLocation)
		default:
			add(k.LocalizedString(printer), e.InstanceLocation)
		}
	}
	walk(root)
	return sortedFaults(found)
}

func sortedFaults(found []located) []Fault {
	slices.SortFunc(found, func(a, b located) int {
		if c := slices.CompareFunc(a.location, b.location, compareTokens); c != 0 {
			return c
		}
		return strings.Compare(a.message, b.message)
	})

	out := make([]Fault, len(found))
	for i, f := range found {
		out[i] = Fault{Path: pointer(f.location), Message: f.message}
	}
	return slices.Compact(out)
}

// Array indexes compare by value, so item 2 comes before item 10.
func compareTokens(a, b string) int {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	if errA == nil && errB == nil && x != y {
		if x < y {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func pointer(location []string) string {
	var sb strings.Builder
	for _, tok := range location {
		sb.WriteByte('/')
		sb.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(tok))
	}
	return sb.String()
}

// tooDeep reports whether the first value of data opens more than MaxDepth
// arrays and objects at once. Data that is not JSON is left to the parse.
func tooDeep(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth > MaxDepth {
				return true
			}
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return false
		}
	}
}

// duplicateKeys reports every key that one object holds more than once. data
// is already known to be one JSON value.
func duplicateKeys(data []byte) ([]Fault, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var found []located

	var scan func(location []string) error
	scan = func(location []string) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				tok, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := tok.(string)
				if !ok {
					return fmt.Errorf("object key is %T", tok)
				}
				at := slices.Concat(location, []string{key})
				if seen[key] {
					found = append(found, located{at, "duplicate field"})
				}
				seen[key] = true
				if err := scan(at); err != nil {
					return err
				}
			}
			_, err = dec.Token()
		case json.Delim('['):
			for i := 0; dec.More(); i++ {
				if err := scan(slices.Concat(location, []string{strconv.Itoa(i)})); err != nil {
					return err
				}
			}
			_, err = dec.Token()
		}
		return err
	}
	if err := scan(nil); err != nil {
		return nil, err
	}
	return sortedFaults(found), nil
}

// typeFault covers an integer written as 150.0 or 1e2, which JSON Schema
// accepts as an integer and Go does not decode into one.
func typeFault(err error) Fault {
	var terr *json.UnmarshalTypeError
	if errors.As(err, &terr) && terr.Field != "" {
		// encoding/json reports the field as names joined by dots.
		return Fault{
			Path:    pointer(strings.Split(terr.Field, ".")),
			Message: fmt.Sprintf("%s does not fit the field", terr.Value),
		}
	}
	return Fault{Message: err.Error()}
}

// SchemaJSON returns the published JSON Schema of the format, as embedded.
// The slice is a copy, so a caller cannot alter what Decode validates against.
func SchemaJSON() []byte {
	return bytes.Clone(schemaJSON)
}

// nulFaults reports every string of doc, key or value, that holds U+0000.
func nulFaults(doc any, location []string) []located {
	var found []located
	switch v := doc.(type) {
	case string:
		if strings.ContainsRune(v, 0) {
			found = append(found, located{slices.Clone(location), "holds U+0000"})
		}
	case map[string]any:
		for key, value := range v {
			if strings.ContainsRune(key, 0) {
				found = append(found, located{slices.Clone(location), "key " + strconv.Quote(key) + " holds U+0000"})
			}
			found = append(found, nulFaults(value, append(location, key))...)
		}
	case []any:
		for i, value := range v {
			found = append(found, nulFaults(value, append(location, strconv.Itoa(i)))...)
		}
	}
	return found
}

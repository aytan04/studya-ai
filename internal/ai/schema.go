package ai

import "fmt"

// Schema describes the JSON that GenerateJSON asks the model for.
//
// It is our own small type, not the SDK's genai.Schema: a service builds it
// without importing the SDK, and gemini.go turns it into the SDK's type
// (toGenaiSchema). So when the SDK changes its type, only that function
// changes. It has only what the app needs: when a feature needs more (the
// smallest value of a number, say), add a field here and in toGenaiSchema.
type Schema struct {
	Type        Type
	Description string   // tells the model what the value means; may be empty
	Fields      []Field  // TypeObject: its fields, in the order the model writes them
	Items       *Schema  // TypeArray: what each element is
	Enum        []string // TypeString: the only values allowed; empty allows any
}

// Field is one field of an object. Every field is required, unless Optional
// says the model may leave it out.
type Field struct {
	Name     string
	Schema   *Schema
	Optional bool
}

// Type is the type of a JSON value.
type Type string

const (
	TypeObject  Type = "object"
	TypeArray   Type = "array"
	TypeString  Type = "string"
	TypeInteger Type = "integer"
	TypeNumber  Type = "number"
	TypeBoolean Type = "boolean"
)

// Check finds the mistakes in a schema before anything is sent, so a bug in
// a service's schema is a clear error here, not a 400 from the API.
// GenerateJSON runs it first, and so does aitest's FakeGenerator: a
// service's tests check its schema too.
func (s *Schema) Check() error {
	return s.checkAt("the answer")
}

// checkAt checks s, which describes the value that where names in the
// error messages.
func (s *Schema) checkAt(where string) error {
	if s == nil {
		return fmt.Errorf("ai: schema: %s has no schema", where)
	}
	switch {
	case len(s.Fields) > 0 && s.Type != TypeObject:
		return fmt.Errorf("ai: schema: %s has fields, but only an object may have them", where)
	case s.Items != nil && s.Type != TypeArray:
		return fmt.Errorf("ai: schema: %s has items, but only an array may have them", where)
	case len(s.Enum) > 0 && s.Type != TypeString:
		return fmt.Errorf("ai: schema: %s has an enum, but only a string may have one", where)
	}
	switch s.Type {
	case TypeObject:
		if len(s.Fields) == 0 {
			return fmt.Errorf("ai: schema: %s is an object without fields", where)
		}
		seen := make(map[string]bool, len(s.Fields))
		for _, f := range s.Fields {
			if f.Name == "" {
				return fmt.Errorf("ai: schema: %s has a field without a name", where)
			}
			if seen[f.Name] {
				return fmt.Errorf("ai: schema: %s has the field %q twice", where, f.Name)
			}
			seen[f.Name] = true
			if err := f.Schema.checkAt(fmt.Sprintf("the field %q", f.Name)); err != nil {
				return err
			}
		}
	case TypeArray:
		return s.Items.checkAt("each element of " + where)
	case TypeString, TypeInteger, TypeNumber, TypeBoolean:
	default:
		return fmt.Errorf("ai: schema: %s has the unknown type %q", where, s.Type)
	}
	return nil
}

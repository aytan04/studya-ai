package ai

import (
	"encoding/json"
	"testing"

	"google.golang.org/genai"
)

func TestSchemaCheck(t *testing.T) {
	str := &Schema{Type: TypeString}
	tests := []struct {
		name    string
		schema  *Schema
		wantErr string // "" for no error
	}{
		{"a string", str, ""},
		{"an object", &Schema{Type: TypeObject, Fields: []Field{{Name: "question", Schema: str}}}, ""},
		{"an array of objects", &Schema{Type: TypeArray, Items: &Schema{Type: TypeObject, Fields: []Field{
			{Name: "question", Schema: str},
			{Name: "points", Schema: &Schema{Type: TypeInteger}},
			{Name: "hint", Schema: str, Optional: true},
		}}}, ""},
		{"an enum", &Schema{Type: TypeString, Enum: []string{"easy", "hard"}}, ""},
		{"no schema", nil, "ai: schema: the answer has no schema"},
		{"no type", &Schema{}, `ai: schema: the answer has the unknown type ""`},
		{"an unknown type", &Schema{Type: "date"}, `ai: schema: the answer has the unknown type "date"`},
		{"an object without fields", &Schema{Type: TypeObject}, "ai: schema: the answer is an object without fields"},
		{"a field without a name", &Schema{Type: TypeObject, Fields: []Field{{Schema: str}}}, "ai: schema: the answer has a field without a name"},
		{"a field twice", &Schema{Type: TypeObject, Fields: []Field{{Name: "q", Schema: str}, {Name: "q", Schema: str}}}, `ai: schema: the answer has the field "q" twice`},
		{"a field without a schema", &Schema{Type: TypeObject, Fields: []Field{{Name: "q"}}}, `ai: schema: the field "q" has no schema`},
		{"an array without items", &Schema{Type: TypeArray}, "ai: schema: each element of the answer has no schema"},
		{"fields on a string", &Schema{Type: TypeString, Fields: []Field{{Name: "q", Schema: str}}}, "ai: schema: the answer has fields, but only an object may have them"},
		{"items on an object", &Schema{Type: TypeObject, Items: str, Fields: []Field{{Name: "q", Schema: str}}}, "ai: schema: the answer has items, but only an array may have them"},
		{"an enum on an integer", &Schema{Type: TypeInteger, Enum: []string{"1"}}, "ai: schema: the answer has an enum, but only a string may have one"},
		{"a mistake deep inside", &Schema{Type: TypeArray, Items: &Schema{Type: TypeObject, Fields: []Field{
			{Name: "options", Schema: &Schema{Type: TypeArray, Items: &Schema{Type: "text"}}},
		}}}, `ai: schema: each element of the field "options" has the unknown type "text"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			if err := tt.schema.check(); err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("check() = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

func TestToGenaiSchema(t *testing.T) {
	str := &Schema{Type: TypeString}
	s := &Schema{Type: TypeArray, Description: "the questions", Items: &Schema{Type: TypeObject, Fields: []Field{
		{Name: "question", Schema: str},
		{Name: "options", Schema: &Schema{Type: TypeArray, Items: str}},
		{Name: "level", Schema: &Schema{Type: TypeString, Enum: []string{"easy", "hard"}}},
		{Name: "hint", Schema: str, Optional: true},
		{Name: "points", Schema: &Schema{Type: TypeInteger, Description: "from 1 to 5"}},
	}}}
	gstr := &genai.Schema{Type: genai.TypeString}
	want := &genai.Schema{Type: genai.TypeArray, Description: "the questions", Items: &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"question": gstr,
			"options":  {Type: genai.TypeArray, Items: gstr},
			"level":    {Type: genai.TypeString, Enum: []string{"easy", "hard"}},
			"hint":     gstr,
			"points":   {Type: genai.TypeInteger, Description: "from 1 to 5"},
		},
		// The order the fields were written in, not sorted by name.
		PropertyOrdering: []string{"question", "options", "level", "hint", "points"},
		Required:         []string{"question", "options", "level", "points"},
	}}
	// As JSON, so a difference is easy to read.
	got, _ := json.Marshal(toGenaiSchema(s))
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Errorf("toGenaiSchema =\n%s\nwant\n%s", got, wantJSON)
	}
}

func TestGenaiTypesHasEveryType(t *testing.T) {
	want := map[Type]genai.Type{
		TypeObject: genai.TypeObject, TypeArray: genai.TypeArray, TypeString: genai.TypeString,
		TypeInteger: genai.TypeInteger, TypeNumber: genai.TypeNumber, TypeBoolean: genai.TypeBoolean,
	}
	if len(genaiTypes) != len(want) {
		t.Errorf("genaiTypes has %d types, want %d", len(genaiTypes), len(want))
	}
	for typ, w := range want {
		if got := toGenaiSchema(&Schema{Type: typ}).Type; got != w {
			t.Errorf("type %q becomes %q, want %q", typ, got, w)
		}
	}
}

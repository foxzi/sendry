package mcp

import "github.com/google/jsonschema-go/jsonschema"

// enumSchema is the input schema of T with the given text fields limited to
// their allowed values. The client sees the list, and the SDK refuses any
// other value: a filter by a status that does not exist would otherwise answer
// with an empty list, which reads as "there is nothing".
func enumSchema[T any](fields map[string][]string) *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err) // a mistake in the type, found by any test
	}
	for name, values := range fields {
		p := s.Properties[name]
		if p == nil {
			panic("no input field " + name)
		}
		for _, v := range values {
			p.Enum = append(p.Enum, v)
		}
	}
	return s
}
